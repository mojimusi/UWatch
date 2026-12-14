package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/mojimusi/UWatch/internal/model"
)

// RecordTransferIfNew 幂等写入一条链上真实转入流水；若 (chain, tx_hash, log_index) 已存在，返回 inserted=false。
func (s *Store) RecordTransferIfNew(ctx context.Context, tf model.ChainTransfer) (bool, error) {
	if tf.CreatedAt == 0 {
		tf.CreatedAt = time.Now().Unix()
	}
	tf.Chain = strings.ToLower(strings.TrimSpace(tf.Chain))
	tf.Token = strings.ToUpper(strings.TrimSpace(tf.Token))
	tf.TxHash = strings.ToLower(strings.TrimSpace(tf.TxHash))
	tf.ContractHex = strings.ToLower(strings.TrimSpace(tf.ContractHex))
	tf.FromHex = strings.ToLower(strings.TrimSpace(tf.FromHex))
	tf.ToHex = strings.ToLower(strings.TrimSpace(tf.ToHex))

	var inserted bool
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO chain_transfers (
				chain, token, contract_hex, tx_hash, log_index,
				block_number, block_timestamp, from_hex, to_hex,
				amount_micro, matched_order_id, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			tf.Chain, tf.Token, tf.ContractHex, tf.TxHash, tf.LogIndex,
			tf.BlockNumber, tf.BlockTimestamp, tf.FromHex, tf.ToHex,
			tf.AmountMicro, tf.MatchedOrderID, tf.CreatedAt,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		inserted = n > 0
		return nil
	})
	return inserted, err
}

// MarkTransferMatched 将某条链上流水关联到已匹配的订单 ID。
func (s *Store) MarkTransferMatched(ctx context.Context, chain, txHash string, logIndex int64, orderID string) error {
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE chain_transfers SET matched_order_id = ?
			WHERE chain = ? AND tx_hash = ? AND log_index = ?
		`, orderID, strings.ToLower(strings.TrimSpace(chain)), strings.ToLower(strings.TrimSpace(txHash)), logIndex)
		return err
	})
}

// IsTxHashUsedForAnotherOrder 检查某笔交易哈希（指定 log_index）是否已被其他订单消耗，防止重放核销。
func (s *Store) IsTxHashUsedForAnotherOrder(ctx context.Context, chain, txHash string, logIndex int64, currentOrderID string) (bool, error) {
	var matched string
	err := s.db.QueryRowContext(ctx, `
		SELECT matched_order_id FROM chain_transfers
		WHERE chain = ? AND tx_hash = ? AND log_index = ?
	`, strings.ToLower(strings.TrimSpace(chain)), strings.ToLower(strings.TrimSpace(txHash)), logIndex).Scan(&matched)
	if err == sql.ErrNoRows {
		// 再兜底查 orders 表防止手动补单场景
		var oid string
		err2 := s.db.QueryRowContext(ctx, `
			SELECT order_id FROM orders
			WHERE chain = ? AND LOWER(tx_hash) = ? AND log_index = ? AND order_id != ?
			LIMIT 1
		`, strings.ToLower(strings.TrimSpace(chain)), strings.ToLower(strings.TrimSpace(txHash)), logIndex, currentOrderID).Scan(&oid)
		if err2 == sql.ErrNoRows {
			return false, nil
		}
		return err2 == nil && oid != "", err2
	}
	if err != nil {
		return false, err
	}
	return matched != "" && matched != currentOrderID, nil
}

// GetBlockCursor 读取指定链上次已扫描到的区块高度。
func (s *Store) GetBlockCursor(ctx context.Context, chain string) (int64, error) {
	var h int64
	err := s.db.QueryRowContext(ctx, `
		SELECT last_scanned_block FROM block_cursors WHERE chain = ?
	`, strings.ToLower(strings.TrimSpace(chain))).Scan(&h)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return h, err
}

// SetBlockCursor 持久化指定链的已扫区块高度（断点续扫）。
func (s *Store) SetBlockCursor(ctx context.Context, chain string, blockNum int64) error {
	now := time.Now().Unix()
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO block_cursors (chain, last_scanned_block, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(chain) DO UPDATE SET
				last_scanned_block = excluded.last_scanned_block,
				updated_at = excluded.updated_at
		`, strings.ToLower(strings.TrimSpace(chain)), blockNum, now)
		return err
	})
}

// EnqueueWebhook 将一条待发送的 Webhook 回调写入持久化重试队列。
func (s *Store) EnqueueWebhook(ctx context.Context, d model.WebhookDelivery) (int64, error) {
	now := time.Now().Unix()
	if d.CreatedAt == 0 {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 6
	}
	if d.Status == "" {
		d.Status = model.WebhookStatusPending
	}
	if d.NextRetryAt == 0 {
		d.NextRetryAt = now
	}
	if d.Protocol == "" {
		d.Protocol = model.WebhookProtocolV1
	}

	var id int64
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO webhook_deliveries (
				order_id, app_id, target_url, protocol, payload_json,
				attempt, max_attempts, next_retry_at, status,
				last_status_code, last_error, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', ?, ?)
		`,
			d.OrderID, d.AppID, d.TargetURL, d.Protocol, d.PayloadJSON,
			d.Attempt, d.MaxAttempts, d.NextRetryAt, d.Status,
			d.CreatedAt, d.UpdatedAt,
		)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return nil
	})
	return id, err
}

// ListDueWebhooks 拉取当前到期的待投递 Webhook 任务。
func (s *Store) ListDueWebhooks(ctx context.Context, now int64, limit int) ([]model.WebhookDelivery, error) {
	if now <= 0 {
		now = time.Now().Unix()
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, order_id, app_id, target_url, protocol, payload_json,
		       attempt, max_attempts, next_retry_at, status,
		       last_status_code, last_error, created_at, updated_at
		FROM webhook_deliveries
		WHERE status = ? AND next_retry_at <= ?
		ORDER BY next_retry_at ASC, id ASC
		LIMIT ?
	`, model.WebhookStatusPending, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.WebhookDelivery
	for rows.Next() {
		var d model.WebhookDelivery
		if err := rows.Scan(
			&d.ID, &d.OrderID, &d.AppID, &d.TargetURL, &d.Protocol, &d.PayloadJSON,
			&d.Attempt, &d.MaxAttempts, &d.NextRetryAt, &d.Status,
			&d.LastStatusCode, &d.LastError, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// UpdateWebhookDelivery 更新一次 Webhook 投递尝试结果。
func (s *Store) UpdateWebhookDelivery(
	ctx context.Context,
	id int64,
	attempt int,
	status string,
	nextRetryAt int64,
	statusCode int,
	lastErr string,
) error {
	now := time.Now().Unix()
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE webhook_deliveries
			SET attempt = ?, status = ?, next_retry_at = ?,
			    last_status_code = ?, last_error = ?, updated_at = ?
			WHERE id = ?
		`, attempt, status, nextRetryAt, statusCode, lastErr, now, id)
		return err
	})
}

// RequeueOrderWebhooks 将某订单失败/死信的 Webhook 重新激活投递（供 TG 一键重发使用）。
func (s *Store) RequeueOrderWebhooks(ctx context.Context, orderID string) (int64, error) {
	now := time.Now().Unix()
	var n int64
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE webhook_deliveries
			SET status = ?, attempt = 0, next_retry_at = ?, updated_at = ?
			WHERE order_id = ? AND status != ?
		`, model.WebhookStatusPending, now, now, orderID, model.WebhookStatusDelivered)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}
