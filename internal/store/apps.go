package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
)

// SeedFromConfig 将配置文件中的地址分组、收款地址与平台同步写入数据库（幂等 upsert）。
func (s *Store) SeedFromConfig(ctx context.Context, cfg *config.Config) error {
	now := time.Now().Unix()

	// 确保默认共享地址池分组始终存在
	if err := s.UpsertWalletGroup(ctx, model.WalletGroup{
		GroupID:     "default",
		Name:        "默认共享地址池",
		Strategy:    model.StrategyIdleFirst,
		Description: "默认多平台共享收款池",
		CreatedAt:   now,
	}); err != nil {
		return err
	}

	for _, g := range cfg.WalletGroups {
		if strings.TrimSpace(g.GroupID) == "" {
			continue
		}
		strategy := strings.TrimSpace(g.Strategy)
		if strategy == "" {
			strategy = model.StrategyIdleFirst
		}
		if err := s.UpsertWalletGroup(ctx, model.WalletGroup{
			GroupID:     strings.TrimSpace(g.GroupID),
			Name:        strings.TrimSpace(g.Name),
			Strategy:    strategy,
			Description: strings.TrimSpace(g.Description),
			CreatedAt:   now,
		}); err != nil {
			return err
		}
	}

	for _, a := range cfg.Addresses {
		chainName := strings.ToLower(strings.TrimSpace(a.Chain))
		chCfg, ok := cfg.Chains[chainName]
		if !ok {
			return fmt.Errorf("地址配置引用了未知链: %s", a.Chain)
		}
		normAddr, canonHex, err := addrutil.NormalizeAddress(chCfg.Type, a.Address)
		if err != nil {
			return fmt.Errorf("收款地址格式非法 (%s/%s): %w", chainName, a.Address, err)
		}
		groupID := strings.TrimSpace(a.GroupID)
		if groupID == "" {
			groupID = "default"
		}
		var dailyLimit int64
		if strings.TrimSpace(a.DailyLimitUSD) != "" {
			dailyLimit, err = model.ParseAmountMicro(a.DailyLimitUSD)
			if err != nil {
				return fmt.Errorf("地址每日限额配置非法 (%s): %w", a.Address, err)
			}
		}
		enabled := true
		if a.Enabled != nil {
			enabled = *a.Enabled
		}
		weight := a.Weight
		if weight <= 0 {
			weight = 1
		}
		if _, err := s.UpsertWalletAddress(ctx, model.WalletAddress{
			GroupID:         groupID,
			Chain:           chainName,
			Address:         normAddr,
			CanonicalHex:    canonHex,
			Label:           strings.TrimSpace(a.Label),
			Weight:          weight,
			DailyLimitMicro: dailyLimit,
			MaxConcurrent:   a.MaxConcurrent,
			Enabled:         enabled,
			CreatedAt:       now,
		}); err != nil {
			return err
		}
	}

	for _, appCfg := range cfg.Apps {
		if strings.TrimSpace(appCfg.AppID) == "" {
			continue
		}
		groupID := strings.TrimSpace(appCfg.WalletGroupID)
		if groupID == "" {
			groupID = "default"
		}
		matchMode := strings.ToLower(strings.TrimSpace(appCfg.MatchMode))
		if matchMode == "" {
			matchMode = model.MatchModeExact
		}
		var tolMicro int64
		if strings.TrimSpace(appCfg.ToleranceUSD) != "" {
			var err error
			tolMicro, err = model.ParseAmountMicro(appCfg.ToleranceUSD)
			if err != nil {
				return fmt.Errorf("平台 %s tolerance_usd 配置非法: %w", appCfg.AppID, err)
			}
		}
		stepMicro := int64(10_000) // 默认 0.01 USDT
		if matchMode == model.MatchModeTolerance && tolMicro > 0 {
			stepMicro = tolMicro * 2 // 容差模式下默认步长为 2*tolerance，确保左闭右开区间零重叠
		}
		if strings.TrimSpace(appCfg.AmountStepUSD) != "" {
			var err error
			stepMicro, err = model.ParseAmountMicro(appCfg.AmountStepUSD)
			if err != nil {
				return fmt.Errorf("平台 %s amount_step_usd 配置非法: %w", appCfg.AppID, err)
			}
		}
		enabled := true
		if appCfg.Enabled != nil {
			enabled = *appCfg.Enabled
		}
		theme := strings.TrimSpace(appCfg.Theme)
		if theme == "" {
			theme = cfg.Checkout.DefaultTheme
		}
		accent := strings.TrimSpace(appCfg.AccentHex)
		if accent == "" {
			accent = cfg.Checkout.DefaultAccent
		}
		brand := strings.TrimSpace(appCfg.BrandName)
		if brand == "" {
			brand = appCfg.Name
		}
		if err := s.UpsertApp(ctx, model.App{
			AppID:           strings.TrimSpace(appCfg.AppID),
			Name:            strings.TrimSpace(appCfg.Name),
			APISecret:       strings.TrimSpace(appCfg.APISecret),
			BEpusdtToken:    strings.TrimSpace(appCfg.BEpusdtToken),
			WalletGroupID:   groupID,
			DefaultNotify:   strings.TrimSpace(appCfg.DefaultNotify),
			DefaultRedirect: strings.TrimSpace(appCfg.DefaultRedirect),
			TGChatID:        strings.TrimSpace(appCfg.TGChatID),
			MatchMode:       matchMode,
			ToleranceMicro:  tolMicro,
			AmountStepMicro: stepMicro,
			BrandName:       brand,
			LogoURL:         strings.TrimSpace(appCfg.LogoURL),
			Theme:           theme,
			AccentHex:       accent,
			Enabled:         enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		}); err != nil {
			return err
		}
	}

	return nil
}

// UpsertWalletGroup 创建或更新地址分组。
func (s *Store) UpsertWalletGroup(ctx context.Context, g model.WalletGroup) error {
	if g.CreatedAt == 0 {
		g.CreatedAt = time.Now().Unix()
	}
	if g.Strategy == "" {
		g.Strategy = model.StrategyIdleFirst
	}
	if g.Name == "" {
		g.Name = g.GroupID
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO wallet_groups (group_id, name, strategy, description, created_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(group_id) DO UPDATE SET
				name = excluded.name,
				strategy = excluded.strategy,
				description = excluded.description
		`, g.GroupID, g.Name, g.Strategy, g.Description, g.CreatedAt)
		return err
	})
}

// GetWalletGroup 查询指定地址分组。
func (s *Store) GetWalletGroup(ctx context.Context, groupID string) (*model.WalletGroup, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT group_id, name, strategy, description, created_at
		FROM wallet_groups WHERE group_id = ?
	`, groupID)
	var g model.WalletGroup
	if err := row.Scan(&g.GroupID, &g.Name, &g.Strategy, &g.Description, &g.CreatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &g, nil
}

// UpsertApp 创建或更新接入平台。
func (s *Store) UpsertApp(ctx context.Context, app model.App) error {
	now := time.Now().Unix()
	if app.CreatedAt == 0 {
		app.CreatedAt = now
	}
	app.UpdatedAt = now
	if app.WalletGroupID == "" {
		app.WalletGroupID = "default"
	}
	if app.MatchMode == "" {
		app.MatchMode = model.MatchModeExact
	}
	if app.AmountStepMicro <= 0 {
		app.AmountStepMicro = 10_000
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO apps (
				app_id, name, api_secret, bepusdt_token, wallet_group_id,
				default_notify_url, default_redirect_url, tg_chat_id,
				match_mode, tolerance_micro, amount_step_micro,
				brand_name, logo_url, theme, accent_hex, enabled, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(app_id) DO UPDATE SET
				name = excluded.name,
				api_secret = CASE WHEN excluded.api_secret != '' THEN excluded.api_secret ELSE apps.api_secret END,
				bepusdt_token = CASE WHEN excluded.bepusdt_token != '' THEN excluded.bepusdt_token ELSE apps.bepusdt_token END,
				wallet_group_id = excluded.wallet_group_id,
				default_notify_url = excluded.default_notify_url,
				default_redirect_url = excluded.default_redirect_url,
				tg_chat_id = excluded.tg_chat_id,
				match_mode = excluded.match_mode,
				tolerance_micro = excluded.tolerance_micro,
				amount_step_micro = excluded.amount_step_micro,
				brand_name = excluded.brand_name,
				logo_url = excluded.logo_url,
				theme = excluded.theme,
				accent_hex = excluded.accent_hex,
				enabled = excluded.enabled,
				updated_at = excluded.updated_at
		`,
			app.AppID, app.Name, app.APISecret, app.BEpusdtToken, app.WalletGroupID,
			app.DefaultNotify, app.DefaultRedirect, app.TGChatID,
			app.MatchMode, app.ToleranceMicro, app.AmountStepMicro,
			app.BrandName, app.LogoURL, app.Theme, app.AccentHex, boolToInt(app.Enabled), app.CreatedAt, app.UpdatedAt,
		)
		return err
	})
}

// GetApp 按 app_id 查询平台。
func (s *Store) GetApp(ctx context.Context, appID string) (*model.App, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT app_id, name, api_secret, bepusdt_token, wallet_group_id,
		       default_notify_url, default_redirect_url, tg_chat_id,
		       match_mode, tolerance_micro, amount_step_micro,
		       brand_name, logo_url, theme, accent_hex, enabled, created_at, updated_at
		FROM apps WHERE app_id = ?
	`, appID)
	return scanApp(row)
}

// ListApps 列出所有已注册平台。
func (s *Store) ListApps(ctx context.Context) ([]model.App, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT app_id, name, api_secret, bepusdt_token, wallet_group_id,
		       default_notify_url, default_redirect_url, tg_chat_id,
		       match_mode, tolerance_micro, amount_step_micro,
		       brand_name, logo_url, theme, accent_hex, enabled, created_at, updated_at
		FROM apps ORDER BY created_at ASC, app_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.App
	for rows.Next() {
		app, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *app)
	}
	return out, rows.Err()
}

// FindBEpusdtApps 返回所有启用了 BEpusdt Token 的活跃平台（用于兼容路由按签名匹配对应平台）。
func (s *Store) FindBEpusdtApps(ctx context.Context) ([]model.App, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT app_id, name, api_secret, bepusdt_token, wallet_group_id,
		       default_notify_url, default_redirect_url, tg_chat_id,
		       match_mode, tolerance_micro, amount_step_micro,
		       brand_name, logo_url, theme, accent_hex, enabled, created_at, updated_at
		FROM apps WHERE enabled = 1 AND bepusdt_token != '' ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.App
	for rows.Next() {
		app, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *app)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanApp(r rowScanner) (*model.App, error) {
	var a model.App
	var enabled int
	err := r.Scan(
		&a.AppID, &a.Name, &a.APISecret, &a.BEpusdtToken, &a.WalletGroupID,
		&a.DefaultNotify, &a.DefaultRedirect, &a.TGChatID,
		&a.MatchMode, &a.ToleranceMicro, &a.AmountStepMicro,
		&a.BrandName, &a.LogoURL, &a.Theme, &a.AccentHex, &enabled, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	a.Enabled = enabled != 0
	return &a, nil
}

// UpsertWalletAddress 新增或更新收款地址池成员。
func (s *Store) UpsertWalletAddress(ctx context.Context, w model.WalletAddress) (int64, error) {
	if w.CreatedAt == 0 {
		w.CreatedAt = time.Now().Unix()
	}
	if w.GroupID == "" {
		w.GroupID = "default"
	}
	if w.Weight <= 0 {
		w.Weight = 1
	}
	w.Chain = strings.ToLower(strings.TrimSpace(w.Chain))
	w.CanonicalHex = strings.ToLower(strings.TrimSpace(w.CanonicalHex))

	var id int64
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO wallet_addresses (
				group_id, chain, address, canonical_hex, label, weight,
				daily_limit_micro, max_concurrent, enabled, last_assigned_at, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(group_id, chain, canonical_hex) DO UPDATE SET
				address = excluded.address,
				label = CASE WHEN excluded.label != '' THEN excluded.label ELSE wallet_addresses.label END,
				weight = excluded.weight,
				daily_limit_micro = excluded.daily_limit_micro,
				max_concurrent = excluded.max_concurrent,
				enabled = excluded.enabled
		`,
			w.GroupID, w.Chain, w.Address, w.CanonicalHex, w.Label, w.Weight,
			w.DailyLimitMicro, w.MaxConcurrent, boolToInt(w.Enabled), w.LastAssignedAt, w.CreatedAt,
		)
		if err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `
			SELECT id FROM wallet_addresses WHERE group_id = ? AND chain = ? AND canonical_hex = ?
		`, w.GroupID, w.Chain, w.CanonicalHex).Scan(&id)
	})
	return id, err
}

// SetWalletAddressEnabled 平滑启停指定收款地址（停用后不再分配新单，旧单仍可正常核销）。
func (s *Store) SetWalletAddressEnabled(ctx context.Context, id int64, enabled bool) error {
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE wallet_addresses SET enabled = ? WHERE id = ?`, boolToInt(enabled), id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return fmt.Errorf("未找到地址 ID=%d", id)
		}
		return nil
	})
}

// ListWalletAddresses 按条件列出收款地址池。
func (s *Store) ListWalletAddresses(ctx context.Context, groupID, chain string) ([]model.WalletAddress, error) {
	query := `
		SELECT id, group_id, chain, address, canonical_hex, label, weight,
		       daily_limit_micro, max_concurrent, enabled, last_assigned_at, created_at
		FROM wallet_addresses WHERE 1=1
	`
	var args []any
	if strings.TrimSpace(groupID) != "" {
		query += " AND group_id = ?"
		args = append(args, strings.TrimSpace(groupID))
	}
	if strings.TrimSpace(chain) != "" {
		query += " AND chain = ?"
		args = append(args, strings.ToLower(strings.TrimSpace(chain)))
	}
	query += " ORDER BY group_id ASC, chain ASC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.WalletAddress
	for rows.Next() {
		var w model.WalletAddress
		var enabled int
		if err := rows.Scan(
			&w.ID, &w.GroupID, &w.Chain, &w.Address, &w.CanonicalHex, &w.Label, &w.Weight,
			&w.DailyLimitMicro, &w.MaxConcurrent, &enabled, &w.LastAssignedAt, &w.CreatedAt,
		); err != nil {
			return nil, err
		}
		w.Enabled = enabled != 0
		out = append(out, w)
	}
	return out, rows.Err()
}
