package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mojimusi/UWatch/internal/model"
)

// ErrNoAvailableAddress 表示目标地址池在该链上无可用收款地址（未配置、均已停用或均超日限额/并发上限）。
var ErrNoAvailableAddress = errors.New("目标地址池暂无可用收款地址")

// ErrAmountSlotExhausted 表示候选地址金额槽位在最大步长内全部被占用。
var ErrAmountSlotExhausted = errors.New("当前收款地址金额槽位已满，请稍后重试或扩容地址池")

// CreateOrderParams 下单并自动分配地址槽位的输入参数。
type CreateOrderParams struct {
	AppID           string
	MerchantOrderID string
	Chain           string
	Token           string
	Fiat            string
	FiatAmountMicro int64
	BaseAmountMicro int64
	NotifyURL       string
	RedirectURL     string
	WebhookProtocol string
	RequiredConfs   int64
	TTLSeconds      int64
	GraceSeconds    int64
	WalletGroupID   string // 可选覆盖 App 默认地址分组
}

// AllocateAndCreateOrder 在单事务内完成：幂等检查 -> 多地址池筛选与排序 -> 防撞单金额槽位锁定 -> 创建订单。
func (s *Store) AllocateAndCreateOrder(ctx context.Context, p CreateOrderParams) (*model.Order, bool, error) {
	if strings.TrimSpace(p.AppID) == "" {
		return nil, false, fmt.Errorf("app_id 不能为空")
	}
	if strings.TrimSpace(p.MerchantOrderID) == "" {
		return nil, false, fmt.Errorf("merchant_order_id 不能为空")
	}
	if p.BaseAmountMicro <= 0 {
		return nil, false, fmt.Errorf("订单金额必须大于 0")
	}

	chainName := strings.ToLower(strings.TrimSpace(p.Chain))
	tokenSym := strings.ToUpper(strings.TrimSpace(p.Token))
	now := time.Now().Unix()

	var result *model.Order
	var existed bool

	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		// 1. 幂等检查：同平台同商户单号直接返回既有订单
		existing, err := getOrderByMerchantTx(ctx, tx, p.AppID, p.MerchantOrderID)
		if err != nil {
			return err
		}
		if existing != nil {
			result = existing
			existed = true
			return nil
		}

		// 2. 先将已超时的 pending 订单标记为 expired，立即释放其地址金额槽位
		if _, err := tx.ExecContext(ctx, `
			UPDATE orders SET status = ?, updated_at = ?
			WHERE status = ? AND expires_at <= ?
		`, model.OrderStatusExpired, now, model.OrderStatusPending, now); err != nil {
			return err
		}

		// 3. 读取平台配置与地址池分组策略
		app, err := getAppTx(ctx, tx, p.AppID)
		if err != nil {
			return err
		}
		if app == nil || !app.Enabled {
			return fmt.Errorf("平台不存在或已停用: %s", p.AppID)
		}

		groupID := strings.TrimSpace(p.WalletGroupID)
		if groupID == "" {
			groupID = app.WalletGroupID
		}
		strategy := model.StrategyIdleFirst
		var dbStrategy string
		if err := tx.QueryRowContext(ctx, `SELECT strategy FROM wallet_groups WHERE group_id = ?`, groupID).Scan(&dbStrategy); err == nil && dbStrategy != "" {
			strategy = dbStrategy
		}

		// 4. 拉取该分组在该链上所有启用的收款地址
		addrs, err := listEnabledAddrsTx(ctx, tx, groupID, chainName)
		if err != nil {
			return err
		}
		if len(addrs) == 0 {
			return fmt.Errorf("%w (group=%s chain=%s)", ErrNoAvailableAddress, groupID, chainName)
		}

		// 5. 统计各候选地址当前的在途订单槽位与当日收款额度
		dayStart := startOfTodayUnix(now)
		type addrCandidate struct {
			wallet      model.WalletAddress
			activeSlots []activeSlot
			activeCount int
			dayUsed     int64
		}

		var candidates []addrCandidate
		for _, w := range addrs {
			slots, err := listActiveSlotsForAddrTx(ctx, tx, chainName, tokenSym, w.CanonicalHex)
			if err != nil {
				return err
			}
			// 并发上限检查
			if w.MaxConcurrent > 0 && len(slots) >= w.MaxConcurrent {
				continue
			}
			// 每日收款限额检查（当日已付 + 在途期望金额）
			var dayUsed int64
			if w.DailyLimitMicro > 0 {
				if err := tx.QueryRowContext(ctx, `
					SELECT COALESCE(SUM(
						CASE
							WHEN status = 'paid' AND paid_at >= ? THEN paid_amount_micro
							WHEN status IN ('pending', 'confirming') THEN expected_amount_micro
							ELSE 0
						END
					), 0)
					FROM orders
					WHERE chain = ? AND canonical_hex = ?
				`, dayStart, chainName, w.CanonicalHex).Scan(&dayUsed); err != nil {
					return err
				}
				if dayUsed+p.BaseAmountMicro > w.DailyLimitMicro {
					continue
				}
			}
			candidates = append(candidates, addrCandidate{
				wallet:      w,
				activeSlots: slots,
				activeCount: len(slots),
				dayUsed:     dayUsed,
			})
		}

		if len(candidates) == 0 {
			return fmt.Errorf("%w (所有地址均已达每日限额或并发上限)", ErrNoAvailableAddress)
		}

		// 6. 按分组策略排序候选地址
		sort.SliceStable(candidates, func(i, j int) bool {
			a, b := candidates[i], candidates[j]
			switch strategy {
			case model.StrategyRoundRobin:
				if a.wallet.LastAssignedAt != b.wallet.LastAssignedAt {
					return a.wallet.LastAssignedAt < b.wallet.LastAssignedAt
				}
				if a.activeCount != b.activeCount {
					return a.activeCount < b.activeCount
				}
				return a.wallet.ID < b.wallet.ID
			case model.StrategyWeighted:
				wa := a.wallet.Weight
				if wa <= 0 {
					wa = 1
				}
				wb := b.wallet.Weight
				if wb <= 0 {
					wb = 1
				}
				// (activeA+1)/wA < (activeB+1)/wB => (activeA+1)*wB < (activeB+1)*wA
				lhs := (a.activeCount + 1) * wb
				rhs := (b.activeCount + 1) * wa
				if lhs != rhs {
					return lhs < rhs
				}
				if a.wallet.LastAssignedAt != b.wallet.LastAssignedAt {
					return a.wallet.LastAssignedAt < b.wallet.LastAssignedAt
				}
				return a.wallet.ID < b.wallet.ID
			default: // idle_first
				aIdle := a.activeCount == 0
				bIdle := b.activeCount == 0
				if aIdle != bIdle {
					return aIdle
				}
				if a.activeCount != b.activeCount {
					return a.activeCount < b.activeCount
				}
				if a.wallet.LastAssignedAt != b.wallet.LastAssignedAt {
					return a.wallet.LastAssignedAt < b.wallet.LastAssignedAt
				}
				return a.wallet.ID < b.wallet.ID
			}
		})

		// 7. 尝试选择无冲突（零重叠）的 (address, expected_amount_micro)
		// 先尝试所有地址的“零偏移（原价）”，如果某地址刚好金额不冲突直接零尾数分配；
		// 全部原价都冲突时，再按步长递增挑选最小偏移。
		tol := int64(0)
		if app.MatchMode == model.MatchModeTolerance && app.ToleranceMicro > 0 {
			tol = app.ToleranceMicro
		}
		step := app.AmountStepMicro
		if step <= 0 {
			step = 10_000
		}
		if tol > 0 && step < tol*2 {
			step = tol * 2
		}

		var chosenAddr *model.WalletAddress
		var chosenAmount int64

		// 第一轮：优先零偏移（不加随机尾数，用户体验最好）
		for idx := range candidates {
			c := &candidates[idx]
			if !hasAmountConflict(p.BaseAmountMicro, tol, c.activeSlots) {
				chosenAddr = &c.wallet
				chosenAmount = p.BaseAmountMicro
				break
			}
		}

		// 第二轮：递增步长寻找首个无冲突槽位（最多尝试 200 步）
		if chosenAddr == nil {
		searchLoop:
			for k := int64(1); k <= 200; k++ {
				candAmt := p.BaseAmountMicro + k*step
				for idx := range candidates {
					c := &candidates[idx]
					if c.wallet.DailyLimitMicro > 0 && c.dayUsed+candAmt > c.wallet.DailyLimitMicro {
						continue
					}
					if !hasAmountConflict(candAmt, tol, c.activeSlots) {
						chosenAddr = &c.wallet
						chosenAmount = candAmt
						break searchLoop
					}
				}
			}
		}

		if chosenAddr == nil {
			return ErrAmountSlotExhausted
		}

		notifyURL := strings.TrimSpace(p.NotifyURL)
		if notifyURL == "" {
			notifyURL = app.DefaultNotify
		}
		redirectURL := strings.TrimSpace(p.RedirectURL)
		if redirectURL == "" {
			redirectURL = app.DefaultRedirect
		}
		protocol := strings.TrimSpace(p.WebhookProtocol)
		if protocol == "" {
			protocol = model.WebhookProtocolV1
		}
		ttl := p.TTLSeconds
		if ttl <= 0 {
			ttl = 900
		}
		grace := p.GraceSeconds
		if grace < 0 {
			grace = 0
		}
		reqConfs := p.RequiredConfs
		if reqConfs <= 0 {
			reqConfs = 1
		}

		fiat := strings.ToUpper(strings.TrimSpace(p.Fiat))
		if fiat == "" {
			fiat = "USD"
		}
		fiatAmt := p.FiatAmountMicro
		if fiatAmt <= 0 {
			fiatAmt = p.BaseAmountMicro
		}

		ord := &model.Order{
			OrderID:             generateID("ord_"),
			AppID:               app.AppID,
			MerchantOrderID:     strings.TrimSpace(p.MerchantOrderID),
			Chain:               chainName,
			Token:               tokenSym,
			ReceiveAddress:      chosenAddr.Address,
			CanonicalHex:        chosenAddr.CanonicalHex,
			Fiat:                fiat,
			FiatAmountMicro:     fiatAmt,
			BaseAmountMicro:     p.BaseAmountMicro,
			ExpectedAmountMicro: chosenAmount,
			Status:              model.OrderStatusPending,
			StatusToken:         generateID("st_"),
			NotifyURL:           notifyURL,
			RedirectURL:         redirectURL,
			WebhookProtocol:     protocol,
			RequiredConfs:       reqConfs,
			ExpiresAt:           now + ttl,
			GraceUntil:          now + ttl + grace,
			CreatedAt:           now,
			UpdatedAt:           now,
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO orders (
				order_id, app_id, merchant_order_id, chain, token,
				receive_address, canonical_hex, fiat, fiat_amount_micro, base_amount_micro, expected_amount_micro,
				paid_amount_micro, status, status_token, notify_url, redirect_url,
				webhook_protocol, tx_hash, log_index, confirmations, required_confirmations,
				expires_at, grace_until, paid_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, '', 0, 0, ?, ?, ?, 0, ?, ?)
		`,
			ord.OrderID, ord.AppID, ord.MerchantOrderID, ord.Chain, ord.Token,
			ord.ReceiveAddress, ord.CanonicalHex, ord.Fiat, ord.FiatAmountMicro, ord.BaseAmountMicro, ord.ExpectedAmountMicro,
			ord.Status, ord.StatusToken, ord.NotifyURL, ord.RedirectURL,
			ord.WebhookProtocol, ord.RequiredConfs,
			ord.ExpiresAt, ord.GraceUntil, ord.CreatedAt, ord.UpdatedAt,
		); err != nil {
			return fmt.Errorf("写入订单失败: %w", err)
		}

		// 更新该地址的最近分配时间（单调递增以保证同秒高并发下 LRU 严格轮转）
		if _, err := tx.ExecContext(ctx, `
			UPDATE wallet_addresses
			SET last_assigned_at = CASE WHEN last_assigned_at >= ? THEN last_assigned_at + 1 ELSE ? END
			WHERE id = ?
		`, now, now, chosenAddr.ID); err != nil {
			return err
		}

		result = ord
		return nil
	})

	return result, existed, err
}

type activeSlot struct {
	expectedMicro  int64
	toleranceMicro int64
}

func hasAmountConflict(candidate, candTol int64, slots []activeSlot) bool {
	for _, s := range slots {
		if candidate == s.expectedMicro {
			return true
		}
		// 任意一方启用容差区间时，要求两笔订单区间 [amt - tol, amt + tol) 不得重叠
		minDist := candTol + s.toleranceMicro
		if minDist > 0 {
			diff := candidate - s.expectedMicro
			if diff < 0 {
				diff = -diff
			}
			if diff < minDist {
				return true
			}
		}
	}
	return false
}

// ExpireOverdueOrders 将所有超过 expires_at 的 pending 订单标记为 expired，返回影响条数。
func (s *Store) ExpireOverdueOrders(ctx context.Context, now int64) (int64, error) {
	if now <= 0 {
		now = time.Now().Unix()
	}
	var count int64
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE orders SET status = ?, updated_at = ?
			WHERE status = ? AND expires_at <= ?
		`, model.OrderStatusExpired, now, model.OrderStatusPending, now)
		if err != nil {
			return err
		}
		count, _ = res.RowsAffected()
		return nil
	})
	return count, err
}

// ListWatchableOrders 返回指定链上所有需要被 Watcher 监听的订单（pending / confirming / 处于宽限期内的 expired）。
func (s *Store) ListWatchableOrders(ctx context.Context, chain string, now int64) ([]model.Order, error) {
	if now <= 0 {
		now = time.Now().Unix()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT order_id, app_id, merchant_order_id, chain, token,
		       receive_address, canonical_hex, fiat, fiat_amount_micro, base_amount_micro, expected_amount_micro,
		       paid_amount_micro, status, status_token, notify_url, redirect_url,
		       webhook_protocol, tx_hash, log_index, confirmations, required_confirmations,
		       expires_at, grace_until, paid_at, created_at, updated_at
		FROM orders
		WHERE chain = ?
		  AND (
			status IN ('pending', 'confirming')
			OR (status = 'expired' AND grace_until > ?)
		  )
		ORDER BY created_at ASC
	`, strings.ToLower(strings.TrimSpace(chain)), now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOrders(rows)
}

// GetOrder 按 order_id 查询订单。
func (s *Store) GetOrder(ctx context.Context, orderID string) (*model.Order, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT order_id, app_id, merchant_order_id, chain, token,
		       receive_address, canonical_hex, fiat, fiat_amount_micro, base_amount_micro, expected_amount_micro,
		       paid_amount_micro, status, status_token, notify_url, redirect_url,
		       webhook_protocol, tx_hash, log_index, confirmations, required_confirmations,
		       expires_at, grace_until, paid_at, created_at, updated_at
		FROM orders WHERE order_id = ?
	`, orderID)
	return scanOrder(row)
}

// GetOrderByMerchant 按 (app_id, merchant_order_id) 查询订单。
func (s *Store) GetOrderByMerchant(ctx context.Context, appID, merchantOrderID string) (*model.Order, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT order_id, app_id, merchant_order_id, chain, token,
		       receive_address, canonical_hex, fiat, fiat_amount_micro, base_amount_micro, expected_amount_micro,
		       paid_amount_micro, status, status_token, notify_url, redirect_url,
		       webhook_protocol, tx_hash, log_index, confirmations, required_confirmations,
		       expires_at, grace_until, paid_at, created_at, updated_at
		FROM orders WHERE app_id = ? AND merchant_order_id = ?
	`, appID, merchantOrderID)
	return scanOrder(row)
}

// ListRecentOrders 列出最近 N 条订单（可选按 app_id / status 过滤）。
func (s *Store) ListRecentOrders(ctx context.Context, appID, status string, limit int) ([]model.Order, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	query := `
		SELECT order_id, app_id, merchant_order_id, chain, token,
		       receive_address, canonical_hex, fiat, fiat_amount_micro, base_amount_micro, expected_amount_micro,
		       paid_amount_micro, status, status_token, notify_url, redirect_url,
		       webhook_protocol, tx_hash, log_index, confirmations, required_confirmations,
		       expires_at, grace_until, paid_at, created_at, updated_at
		FROM orders WHERE 1=1
	`
	var args []any
	if strings.TrimSpace(appID) != "" {
		query += " AND app_id = ?"
		args = append(args, strings.TrimSpace(appID))
	}
	if strings.TrimSpace(status) != "" {
		query += " AND status = ?"
		args = append(args, strings.TrimSpace(status))
	}
	query += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOrders(rows)
}

// UpdateOrderStatus 更新订单状态及链上凭证字段（支持 CAS 防止重复核销）。
func (s *Store) UpdateOrderStatus(
	ctx context.Context,
	orderID string,
	allowedFrom []string,
	newStatus string,
	paidMicro int64,
	txHash string,
	logIndex int64,
	confirmations int64,
) (*model.Order, bool, error) {
	now := time.Now().Unix()
	var updated *model.Order
	var changed bool

	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := getOrderTx(ctx, tx, orderID)
		if err != nil {
			return err
		}
		if cur == nil {
			return fmt.Errorf("订单不存在: %s", orderID)
		}
		allowed := false
		for _, st := range allowedFrom {
			if cur.Status == st {
				allowed = true
				break
			}
		}
		if !allowed {
			updated = cur
			return nil
		}

		paidAt := cur.PaidAt
		if newStatus == model.OrderStatusPaid && paidAt == 0 {
			paidAt = now
		}
		finalPaid := cur.PaidAmountMicro
		if paidMicro > 0 {
			finalPaid = paidMicro
		}
		finalHash := cur.TxHash
		if txHash != "" {
			finalHash = txHash
		}
		finalLogIdx := cur.LogIndex
		if txHash != "" {
			finalLogIdx = logIndex
		}
		finalConfs := cur.Confirmations
		if confirmations > finalConfs {
			finalConfs = confirmations
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE orders
			SET status = ?, paid_amount_micro = ?, tx_hash = ?, log_index = ?,
			    confirmations = ?, paid_at = ?, updated_at = ?
			WHERE order_id = ?
		`, newStatus, finalPaid, finalHash, finalLogIdx, finalConfs, paidAt, now, orderID); err != nil {
			return err
		}

		cur.Status = newStatus
		cur.PaidAmountMicro = finalPaid
		cur.TxHash = finalHash
		cur.LogIndex = finalLogIdx
		cur.Confirmations = finalConfs
		cur.PaidAt = paidAt
		cur.UpdatedAt = now
		updated = cur
		changed = true
		return nil
	})
	return updated, changed, err
}

// CountActiveOrders 返回当前全系统 pending/confirming 订单总数（用于健康指标）。
func (s *Store) CountActiveOrders(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders WHERE status IN ('pending', 'confirming')`).Scan(&n)
	return n, err
}

func getAppTx(ctx context.Context, tx *sql.Tx, appID string) (*model.App, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT app_id, name, api_secret, bepusdt_token, wallet_group_id,
		       default_notify_url, default_redirect_url, tg_chat_id,
		       match_mode, tolerance_micro, amount_step_micro,
		       brand_name, logo_url, theme, accent_hex, enabled, created_at, updated_at
		FROM apps WHERE app_id = ?
	`, appID)
	return scanApp(row)
}

func listEnabledAddrsTx(ctx context.Context, tx *sql.Tx, groupID, chain string) ([]model.WalletAddress, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, group_id, chain, address, canonical_hex, label, weight,
		       daily_limit_micro, max_concurrent, enabled, last_assigned_at, created_at
		FROM wallet_addresses
		WHERE group_id = ? AND chain = ? AND enabled = 1
		ORDER BY id ASC
	`, groupID, chain)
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

func listActiveSlotsForAddrTx(ctx context.Context, tx *sql.Tx, chain, token, canonicalHex string) ([]activeSlot, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT o.expected_amount_micro,
		       CASE WHEN a.match_mode = 'tolerance' THEN a.tolerance_micro ELSE 0 END
		FROM orders o
		LEFT JOIN apps a ON a.app_id = o.app_id
		WHERE o.chain = ? AND o.token = ? AND o.canonical_hex = ?
		  AND o.status IN ('pending', 'confirming')
	`, chain, token, canonicalHex)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeSlot
	for rows.Next() {
		var sl activeSlot
		if err := rows.Scan(&sl.expectedMicro, &sl.toleranceMicro); err != nil {
			return nil, err
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

func getOrderTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.Order, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT order_id, app_id, merchant_order_id, chain, token,
		       receive_address, canonical_hex, fiat, fiat_amount_micro, base_amount_micro, expected_amount_micro,
		       paid_amount_micro, status, status_token, notify_url, redirect_url,
		       webhook_protocol, tx_hash, log_index, confirmations, required_confirmations,
		       expires_at, grace_until, paid_at, created_at, updated_at
		FROM orders WHERE order_id = ?
	`, orderID)
	return scanOrder(row)
}

func getOrderByMerchantTx(ctx context.Context, tx *sql.Tx, appID, merchantOrderID string) (*model.Order, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT order_id, app_id, merchant_order_id, chain, token,
		       receive_address, canonical_hex, fiat, fiat_amount_micro, base_amount_micro, expected_amount_micro,
		       paid_amount_micro, status, status_token, notify_url, redirect_url,
		       webhook_protocol, tx_hash, log_index, confirmations, required_confirmations,
		       expires_at, grace_until, paid_at, created_at, updated_at
		FROM orders WHERE app_id = ? AND merchant_order_id = ?
	`, appID, merchantOrderID)
	return scanOrder(row)
}

func scanOrder(r rowScanner) (*model.Order, error) {
	var o model.Order
	err := r.Scan(
		&o.OrderID, &o.AppID, &o.MerchantOrderID, &o.Chain, &o.Token,
		&o.ReceiveAddress, &o.CanonicalHex, &o.Fiat, &o.FiatAmountMicro, &o.BaseAmountMicro, &o.ExpectedAmountMicro,
		&o.PaidAmountMicro, &o.Status, &o.StatusToken, &o.NotifyURL, &o.RedirectURL,
		&o.WebhookProtocol, &o.TxHash, &o.LogIndex, &o.Confirmations, &o.RequiredConfs,
		&o.ExpiresAt, &o.GraceUntil, &o.PaidAt, &o.CreatedAt, &o.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if o.Fiat == "" {
		o.Fiat = "USD"
	}
	if o.FiatAmountMicro <= 0 {
		o.FiatAmountMicro = o.BaseAmountMicro
	}
	return &o, nil
}

func scanOrders(rows *sql.Rows) ([]model.Order, error) {
	var out []model.Order
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

func startOfTodayUnix(now int64) int64 {
	t := time.Unix(now, 0)
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location()).Unix()
}

func generateID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}
