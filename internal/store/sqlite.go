package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// Store 封装 SQLite WAL 数据库访问与并发写串行锁，杜绝高并发下 SQLITE_BUSY。
type Store struct {
	db      *sql.DB
	writeMu sync.Mutex
}

// Open 打开或创建 SQLite 数据库并执行自动建表迁移。
func Open(path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("创建数据库目录失败 (%s): %w", dir, err)
			}
		}
	}

	dsn := path
	if path != ":memory:" && !strings.Contains(path, "?") {
		dsn = path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 失败: %w", err)
	}
	// SQLite 单连接配合 WAL + 应用层写互斥，既可避免锁冲突又支持 :memory: 单测
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{db: db}
	if err := s.initPragmas(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭数据库连接。
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) initPragmas(ctx context.Context) error {
	pragmas := []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := s.db.ExecContext(ctx, p); err != nil {
			// :memory: 下 journal_mode=WAL 会返回 memory，不报错；仅真实出错时返回
			return fmt.Errorf("执行 SQLite PRAGMA 失败 (%s): %w", p, err)
		}
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS wallet_groups (
			group_id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			strategy TEXT NOT NULL DEFAULT 'idle_first',
			description TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS apps (
			app_id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			api_secret TEXT NOT NULL DEFAULT '',
			bepusdt_token TEXT NOT NULL DEFAULT '',
			wallet_group_id TEXT NOT NULL,
			default_notify_url TEXT NOT NULL DEFAULT '',
			default_redirect_url TEXT NOT NULL DEFAULT '',
			tg_chat_id TEXT NOT NULL DEFAULT '',
			match_mode TEXT NOT NULL DEFAULT 'exact',
			tolerance_micro INTEGER NOT NULL DEFAULT 0,
			amount_step_micro INTEGER NOT NULL DEFAULT 10000,
			brand_name TEXT NOT NULL DEFAULT '',
			logo_url TEXT NOT NULL DEFAULT '',
			theme TEXT NOT NULL DEFAULT 'auto',
			accent_hex TEXT NOT NULL DEFAULT '#10b981',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS wallet_addresses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			group_id TEXT NOT NULL,
			chain TEXT NOT NULL,
			address TEXT NOT NULL,
			canonical_hex TEXT NOT NULL,
			label TEXT NOT NULL DEFAULT '',
			weight INTEGER NOT NULL DEFAULT 1,
			daily_limit_micro INTEGER NOT NULL DEFAULT 0,
			max_concurrent INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_assigned_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			UNIQUE(group_id, chain, canonical_hex)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_wallet_addr_group_chain ON wallet_addresses (group_id, chain, enabled);`,
		`CREATE TABLE IF NOT EXISTS orders (
			order_id TEXT PRIMARY KEY,
			app_id TEXT NOT NULL,
			merchant_order_id TEXT NOT NULL,
			chain TEXT NOT NULL,
			token TEXT NOT NULL,
			receive_address TEXT NOT NULL,
			canonical_hex TEXT NOT NULL,
			fiat TEXT NOT NULL DEFAULT 'USD',
			fiat_amount_micro INTEGER NOT NULL DEFAULT 0,
			base_amount_micro INTEGER NOT NULL,
			expected_amount_micro INTEGER NOT NULL,
			paid_amount_micro INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			status_token TEXT NOT NULL DEFAULT '',
			notify_url TEXT NOT NULL DEFAULT '',
			redirect_url TEXT NOT NULL DEFAULT '',
			webhook_protocol TEXT NOT NULL DEFAULT 'v1',
			tx_hash TEXT NOT NULL DEFAULT '',
			log_index INTEGER NOT NULL DEFAULT 0,
			confirmations INTEGER NOT NULL DEFAULT 0,
			required_confirmations INTEGER NOT NULL DEFAULT 1,
			expires_at INTEGER NOT NULL,
			grace_until INTEGER NOT NULL,
			paid_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			UNIQUE(app_id, merchant_order_id)
		);`,
		// 活跃订单防撞单唯一索引：同链同币同地址在未完成状态下，期望金额绝对不能冲突
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_orders_active_slot
		 ON orders (chain, token, canonical_hex, expected_amount_micro)
		 WHERE status IN ('pending', 'confirming');`,
		`CREATE INDEX IF NOT EXISTS idx_orders_watch_window
		 ON orders (chain, status, grace_until);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_addr_day
		 ON orders (chain, canonical_hex, status, paid_at);`,
		`CREATE TABLE IF NOT EXISTS chain_transfers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chain TEXT NOT NULL,
			token TEXT NOT NULL,
			contract_hex TEXT NOT NULL,
			tx_hash TEXT NOT NULL,
			log_index INTEGER NOT NULL,
			block_number INTEGER NOT NULL,
			block_timestamp INTEGER NOT NULL,
			from_hex TEXT NOT NULL DEFAULT '',
			to_hex TEXT NOT NULL,
			amount_micro INTEGER NOT NULL,
			matched_order_id TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			UNIQUE(chain, tx_hash, log_index)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_transfers_to_chain ON chain_transfers (chain, to_hex, block_number);`,
		`CREATE TABLE IF NOT EXISTS block_cursors (
			chain TEXT PRIMARY KEY,
			last_scanned_block INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS webhook_deliveries (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			order_id TEXT NOT NULL,
			app_id TEXT NOT NULL,
			target_url TEXT NOT NULL,
			protocol TEXT NOT NULL DEFAULT 'v1',
			payload_json TEXT NOT NULL,
			attempt INTEGER NOT NULL DEFAULT 0,
			max_attempts INTEGER NOT NULL DEFAULT 6,
			next_retry_at INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			last_status_code INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_webhooks_due ON webhook_deliveries (status, next_retry_at);`,
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("数据库迁移失败: %w\nSQL: %s", err, stmt)
		}
	}
	// 兼容存量老版本数据库：按需幂等补齐 fiat / fiat_amount_micro 列
	for _, alter := range []string{
		`ALTER TABLE orders ADD COLUMN fiat TEXT NOT NULL DEFAULT 'USD';`,
		`ALTER TABLE orders ADD COLUMN fiat_amount_micro INTEGER NOT NULL DEFAULT 0;`,
	} {
		_, _ = s.db.ExecContext(ctx, alter)
	}
	return nil
}

func (s *Store) withWriteTx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
