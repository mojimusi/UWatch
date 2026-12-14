package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/store"
)

// webhookRetryDelays 定义指数退避重试阶梯（5s -> 15s -> 1m -> 5m -> 15m -> 1h）。
var webhookRetryDelays = []int64{5, 15, 60, 300, 900, 3600}

// WebhookWorker 负责异步消费持久化队列 webhook_deliveries 并按双协议签名投递。
type WebhookWorker struct {
	store      *store.Store
	httpClient *http.Client
	notifier   EventNotifier
	wakeCh     chan struct{}
	logger     *slog.Logger
}

// NewWebhookWorker 构造 Webhook 投递后台服务。
func NewWebhookWorker(st *store.Store, httpClient *http.Client, notifier EventNotifier, logger *slog.Logger) *WebhookWorker {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 12 * time.Second}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &WebhookWorker{
		store:      st,
		httpClient: httpClient,
		notifier:   notifier,
		wakeCh:     make(chan struct{}, 1),
		logger:     logger,
	}
}

// SetNotifier 注入通知器（用于死信告警）。
func (w *WebhookWorker) SetNotifier(n EventNotifier) {
	w.notifier = n
}

// WakeUp 非阻塞唤醒 WebhookWorker 立即投递新入队任务。
func (w *WebhookWorker) WakeUp() {
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

// RunLoop 启动后台投递循环直至 ctx 取消。
func (w *WebhookWorker) RunLoop(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		w.ProcessDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-w.wakeCh:
		case <-ticker.C:
		}
	}
}

// ProcessDue 执行一轮到期 Webhook 投递（可供测试直接调用）。
func (w *WebhookWorker) ProcessDue(ctx context.Context) int {
	due, err := w.store.ListDueWebhooks(ctx, time.Now().Unix(), 20)
	if err != nil || len(due) == 0 {
		return 0
	}
	deliveredCount := 0
	for _, d := range due {
		if w.deliverOne(ctx, d) {
			deliveredCount++
		}
	}
	return deliveredCount
}

func (w *WebhookWorker) deliverOne(ctx context.Context, d model.WebhookDelivery) bool {
	app, _ := w.store.GetApp(ctx, d.AppID)
	payload := []byte(d.PayloadJSON)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TargetURL, bytes.NewReader(payload))
	if err != nil {
		w.recordFailure(ctx, app, d, 0, err.Error())
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "uwatch-webhook/1.0")

	if d.Protocol == model.WebhookProtocolV1 {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		secret := ""
		if app != nil {
			secret = app.APISecret
		}
		req.Header.Set("X-UWatch-App", d.AppID)
		req.Header.Set("X-UWatch-Timestamp", ts)
		req.Header.Set("X-UWatch-Signature", SignV1Webhook(secret, ts, payload))
	}

	resp, err := w.httpClient.Do(req)
	if err != nil {
		w.recordFailure(ctx, app, d, 0, err.Error())
		return false
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	bodyText := strings.TrimSpace(string(bodyBytes))

	// HTTP 2xx 即视为投递成功（兼容标准 Webhook 与 BEpusdt 返回 "ok"）
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_ = w.store.UpdateWebhookDelivery(ctx, d.ID, d.Attempt+1, model.WebhookStatusDelivered, 0, resp.StatusCode, "")
		w.logger.Info("Webhook 投递成功", "order_id", d.OrderID, "url", d.TargetURL, "status", resp.StatusCode)
		return true
	}

	errMsg := fmt.Sprintf("HTTP %d: %s", resp.StatusCode, bodyText)
	if len(errMsg) > 240 {
		errMsg = errMsg[:240]
	}
	w.recordFailure(ctx, app, d, resp.StatusCode, errMsg)
	return false
}

func (w *WebhookWorker) recordFailure(ctx context.Context, app *model.App, d model.WebhookDelivery, statusCode int, errMsg string) {
	nextAttempt := d.Attempt + 1
	if nextAttempt >= d.MaxAttempts {
		_ = w.store.UpdateWebhookDelivery(ctx, d.ID, nextAttempt, model.WebhookStatusDead, 0, statusCode, errMsg)
		w.logger.Warn("Webhook 重试耗尽进入死信", "order_id", d.OrderID, "url", d.TargetURL, "error", errMsg)
		if w.notifier != nil {
			d.Attempt = nextAttempt
			d.LastStatusCode = statusCode
			d.LastError = errMsg
			d.Status = model.WebhookStatusDead
			w.notifier.NotifyWebhookDead(ctx, app, d)
		}
		return
	}

	delayIdx := nextAttempt - 1
	if delayIdx >= len(webhookRetryDelays) {
		delayIdx = len(webhookRetryDelays) - 1
	}
	nextRetryAt := time.Now().Unix() + webhookRetryDelays[delayIdx]
	_ = w.store.UpdateWebhookDelivery(ctx, d.ID, nextAttempt, model.WebhookStatusPending, nextRetryAt, statusCode, errMsg)
	w.logger.Warn("Webhook 投递失败已安排重试",
		"order_id", d.OrderID,
		"attempt", nextAttempt,
		"next_retry_in_sec", webhookRetryDelays[delayIdx],
		"error", errMsg,
	)
}
