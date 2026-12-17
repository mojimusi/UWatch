package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/mojimusi/UWatch/internal/chain"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/store"
)

// EventNotifier 解耦上层通知渠道（例如 Telegram Bot 推送到账、异常单内联审批与 Webhook 死信告警）。
type EventNotifier interface {
	NotifyOrderPaid(ctx context.Context, app *model.App, order *model.Order, source string)
	NotifyOrderAnomaly(ctx context.Context, app *model.App, order *model.Order, reason string)
	NotifyWebhookDead(ctx context.Context, app *model.App, delivery model.WebhookDelivery)
}

// OrderService 统一封装下单、自动对账、自助 TxHash 核销、手工补单与取消订单等全部核心业务流转。
type OrderService struct {
	cfg           *config.Config
	store         *store.Store
	chainMgr      *chain.Manager
	fx            *FXRateProvider
	notifier      EventNotifier
	onWebhookWake func()
	logger        *slog.Logger
}

// NewOrderService 构造核心订单服务。
func NewOrderService(cfg *config.Config, st *store.Store, logger *slog.Logger) *OrderService {
	if logger == nil {
		logger = slog.Default()
	}
	return &OrderService{
		cfg:    cfg,
		store:  st,
		fx:     NewFXRateProvider(cfg.Order.CNYRate, nil),
		logger: logger,
	}
}

// SetFXRateProvider 注入自定义汇率提供器（供测试或自定义数据源使用）。
func (s *OrderService) SetFXRateProvider(fx *FXRateProvider) {
	if fx != nil {
		s.fx = fx
	}
}

// SetChainManager 注入链监听管理器（解决初始化顺序依赖）。
func (s *OrderService) SetChainManager(m *chain.Manager) {
	s.chainMgr = m
}

// SetNotifier 注入通知器（如 TG Bot）。
func (s *OrderService) SetNotifier(n EventNotifier) {
	s.notifier = n
}

// SetWebhookWakeup 注入 Webhook 队列即时唤醒回调。
func (s *OrderService) SetWebhookWakeup(fn func()) {
	s.onWebhookWake = fn
}

// CreateOrderRequest 下单入参。
type CreateOrderRequest struct {
	AppID           string
	MerchantOrderID string
	Chain           string
	Token           string
	Fiat            string  // 可选：USD / USDT / CNY（默认 USD）
	ExplicitRate    float64 // 可选：外部显式指定的汇率
	AmountStr       string
	NotifyURL       string
	RedirectURL     string
	WebhookProtocol string
	TTLSeconds      int64
	WalletGroupID   string
}

// CreateOrder 验证链与白名单代币、按需进行 CNY→USDT 折算，并分配防撞单地址槽位。
func (s *OrderService) CreateOrder(ctx context.Context, req CreateOrderRequest) (*model.Order, bool, error) {
	chCfg, tok, ok := s.cfg.FindToken(req.Chain, req.Token)
	if !ok {
		return nil, false, fmt.Errorf("不支持或未启用的链/代币组合: %s/%s", req.Chain, req.Token)
	}
	fiatMicro, err := model.ParseAmountMicro(req.AmountStr)
	if err != nil {
		return nil, false, err
	}
	cryptoMicro, normFiat, _, err := s.fx.ConvertFiatToCryptoMicro(ctx, req.Fiat, fiatMicro, req.ExplicitRate)
	if err != nil {
		return nil, false, err
	}

	reqConfs := chCfg.RequiredConfs
	if threshold, err := s.cfg.LargeAmountThresholdMicro(); err == nil && cryptoMicro >= threshold {
		reqConfs = chCfg.LargeAmountConfs
	}
	ttl := req.TTLSeconds
	if ttl <= 0 {
		ttl = s.cfg.Order.TTLSeconds
	}

	ord, existed, err := s.store.AllocateAndCreateOrder(ctx, store.CreateOrderParams{
		AppID:           req.AppID,
		MerchantOrderID: req.MerchantOrderID,
		Chain:           strings.ToLower(strings.TrimSpace(req.Chain)),
		Token:           tok.Symbol,
		Fiat:            normFiat,
		FiatAmountMicro: fiatMicro,
		BaseAmountMicro: cryptoMicro,
		NotifyURL:       req.NotifyURL,
		RedirectURL:     req.RedirectURL,
		WebhookProtocol: req.WebhookProtocol,
		RequiredConfs:   reqConfs,
		TTLSeconds:      ttl,
		GraceSeconds:    s.cfg.Order.GraceSeconds,
		WalletGroupID:   req.WalletGroupID,
	})
	return ord, existed, err
}

// HandleObservedTransfers 处理链上监听器捕获的真实转入事件，并推进 confirming 订单确认数。
func (s *OrderService) HandleObservedTransfers(
	ctx context.Context,
	chainName string,
	latestBlock int64,
	transfers []chain.ObservedTransfer,
) error {
	now := time.Now().Unix()
	watchable, err := s.store.ListWatchableOrders(ctx, chainName, now)
	if err != nil {
		return err
	}
	if len(watchable) == 0 {
		return nil
	}

	// 1. 先推进已有 confirming 订单的确认深度
	for i := range watchable {
		ord := &watchable[i]
		if ord.Status != model.OrderStatusConfirming || ord.TxHash == "" {
			continue
		}
		// 若本轮 transfers 中包含同一 tx 可直接拿最新 confirmations；否则用已存信息递增估算
		newConfs := ord.Confirmations + 1
		for _, tf := range transfers {
			if strings.EqualFold(tf.TxHash, ord.TxHash) && tf.LogIndex == ord.LogIndex && tf.Confirmations > newConfs {
				newConfs = tf.Confirmations
			}
		}
		if newConfs >= ord.RequiredConfs {
			updated, changed, err := s.store.UpdateOrderStatus(
				ctx, ord.OrderID,
				[]string{model.OrderStatusConfirming},
				model.OrderStatusPaid,
				ord.PaidAmountMicro, ord.TxHash, ord.LogIndex, newConfs,
			)
			if err == nil && changed {
				s.afterOrderPaid(ctx, updated, "auto_confirmed")
				ord.Status = model.OrderStatusPaid
			}
		}
	}

	// 2. 缓存相关 App 配置（用于获取精确/容差匹配策略）
	appCache := make(map[string]*model.App)
	getApp := func(appID string) *model.App {
		if a, ok := appCache[appID]; ok {
			return a
		}
		a, _ := s.store.GetApp(ctx, appID)
		appCache[appID] = a
		return a
	}

	// 3. 逐条处理新捕获的链上 Transfer 日志（严防重放）
	for _, tf := range transfers {
		inserted, err := s.store.RecordTransferIfNew(ctx, model.ChainTransfer{
			Chain:          tf.Chain,
			Token:          tf.Token,
			ContractHex:    tf.ContractHex,
			TxHash:         tf.TxHash,
			LogIndex:       tf.LogIndex,
			BlockNumber:    tf.BlockNumber,
			BlockTimestamp: tf.BlockTimestamp,
			FromHex:        tf.FromHex,
			ToHex:          tf.ToHex,
			AmountMicro:    tf.AmountMicro,
		})
		if err != nil {
			s.logger.Warn("落库链上流水失败", "chain", tf.Chain, "tx", tf.TxHash, "error", err)
			continue
		}
		if !inserted {
			// 已记录过的 (chain, tx_hash, log_index)，跳过避免重复消费
			continue
		}

		// 查找同地址、同币种、且在时间窗内的候选订单
		var exactCandidate *model.Order
		var anomalyCandidates []*model.Order
		for i := range watchable {
			ord := &watchable[i]
			if ord.Status != model.OrderStatusPending && ord.Status != model.OrderStatusExpired {
				continue
			}
			if !strings.EqualFold(ord.CanonicalHex, tf.ToHex) || !strings.EqualFold(ord.Token, tf.Token) {
				continue
			}
			if !s.inTimeWindow(ord, tf.BlockTimestamp) {
				continue
			}
			app := getApp(ord.AppID)
			if isAmountMatched(tf.AmountMicro, ord.ExpectedAmountMicro, app) {
				exactCandidate = ord
				break
			}
			if ord.Status == model.OrderStatusPending {
				anomalyCandidates = append(anomalyCandidates, ord)
			}
		}

		if exactCandidate != nil {
			s.applyMatchedTransfer(ctx, exactCandidate, tf, getApp(exactCandidate.AppID))
			continue
		}

		// 金额不完全匹配时：若该地址当前仅有唯一一笔 pending 订单，自动归类为 underpaid / overpaid 供人工审批
		if len(anomalyCandidates) == 1 {
			ord := anomalyCandidates[0]
			s.applyAnomalyTransfer(ctx, ord, tf, getApp(ord.AppID))
		}
	}
	return nil
}

func (s *OrderService) applyMatchedTransfer(ctx context.Context, ord *model.Order, tf chain.ObservedTransfer, app *model.App) {
	// 超时但在宽限期内到账 -> late_paid，不自动发货，推 TG 管理员一键补单防止业务纠纷
	if ord.Status == model.OrderStatusExpired {
		updated, changed, err := s.store.UpdateOrderStatus(
			ctx, ord.OrderID,
			[]string{model.OrderStatusExpired},
			model.OrderStatusLatePaid,
			tf.AmountMicro, tf.TxHash, tf.LogIndex, tf.Confirmations,
		)
		if err == nil && changed {
			_ = s.store.MarkTransferMatched(ctx, tf.Chain, tf.TxHash, tf.LogIndex, ord.OrderID)
			ord.Status = model.OrderStatusLatePaid
			if s.notifier != nil {
				s.notifier.NotifyOrderAnomaly(ctx, app, updated, "超时宽限期内迟付到账，请核对后决定是否补单")
			}
		}
		return
	}

	targetStatus := model.OrderStatusPaid
	if tf.Confirmations < ord.RequiredConfs {
		targetStatus = model.OrderStatusConfirming
	}

	updated, changed, err := s.store.UpdateOrderStatus(
		ctx, ord.OrderID,
		[]string{model.OrderStatusPending},
		targetStatus,
		tf.AmountMicro, tf.TxHash, tf.LogIndex, tf.Confirmations,
	)
	if err != nil || !changed {
		return
	}
	_ = s.store.MarkTransferMatched(ctx, tf.Chain, tf.TxHash, tf.LogIndex, ord.OrderID)
	ord.Status = updated.Status
	if updated.Status == model.OrderStatusPaid {
		s.afterOrderPaid(ctx, updated, "auto_watcher")
	}
}

func (s *OrderService) applyAnomalyTransfer(ctx context.Context, ord *model.Order, tf chain.ObservedTransfer, app *model.App) {
	if tf.AmountMicro > ord.ExpectedAmountMicro {
		// 多付场景：如配置自动接受且确认数达标直接放行，否则标为 overpaid 走 TG 一键审批
		if s.cfg.Order.AutoAcceptOverpaid {
			s.applyMatchedTransfer(ctx, ord, tf, app)
			return
		}
		updated, changed, err := s.store.UpdateOrderStatus(
			ctx, ord.OrderID,
			[]string{model.OrderStatusPending},
			model.OrderStatusOverpaid,
			tf.AmountMicro, tf.TxHash, tf.LogIndex, tf.Confirmations,
		)
		if err == nil && changed {
			_ = s.store.MarkTransferMatched(ctx, tf.Chain, tf.TxHash, tf.LogIndex, ord.OrderID)
			ord.Status = model.OrderStatusOverpaid
			if s.notifier != nil {
				s.notifier.NotifyOrderAnomaly(ctx, app, updated, fmt.Sprintf(
					"实付超出应付（实付 %s / 应付 %s %s）",
					model.FormatAmountMicro(tf.AmountMicro),
					model.FormatAmountMicro(ord.ExpectedAmountMicro),
					ord.Token,
				))
			}
		}
		return
	}

	// 少付场景 -> underpaid，推 TG 人工核销
	updated, changed, err := s.store.UpdateOrderStatus(
		ctx, ord.OrderID,
		[]string{model.OrderStatusPending},
		model.OrderStatusUnderpaid,
		tf.AmountMicro, tf.TxHash, tf.LogIndex, tf.Confirmations,
	)
	if err == nil && changed {
		_ = s.store.MarkTransferMatched(ctx, tf.Chain, tf.TxHash, tf.LogIndex, ord.OrderID)
		ord.Status = model.OrderStatusUnderpaid
		if s.notifier != nil {
			s.notifier.NotifyOrderAnomaly(ctx, app, updated, fmt.Sprintf(
				"实付不足（实付 %s / 应付 %s %s）",
				model.FormatAmountMicro(tf.AmountMicro),
				model.FormatAmountMicro(ord.ExpectedAmountMicro),
				ord.Token,
			))
		}
	}
}

// VerifyTxForOrder 用户自助提交 TxHash 秒级核销订单（支持 TRON 与全系 EVM）。
func (s *OrderService) VerifyTxForOrder(ctx context.Context, orderID, txHash string) (*model.Order, chain.TxVerifyResult, error) {
	ord, err := s.store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, chain.TxVerifyResult{}, err
	}
	if ord == nil {
		return nil, chain.TxVerifyResult{}, fmt.Errorf("订单不存在: %s", orderID)
	}
	if ord.Status == model.OrderStatusPaid {
		return ord, chain.TxVerifyResult{Verified: true, TxHash: ord.TxHash, AmountMicro: ord.PaidAmountMicro}, nil
	}
	if ord.Status == model.OrderStatusCancelled {
		return ord, chain.TxVerifyResult{ErrorCode: "order_cancelled", ErrorMsg: "该订单已取消"}, nil
	}
	if s.chainMgr == nil {
		return ord, chain.TxVerifyResult{ErrorCode: "watcher_unavailable", ErrorMsg: "链上验证器未就绪"}, nil
	}
	_, tok, ok := s.cfg.FindToken(ord.Chain, ord.Token)
	if !ok {
		return ord, chain.TxVerifyResult{ErrorCode: "token_unsupported", ErrorMsg: "不支持的链或代币"}, nil
	}
	watcher, err := s.chainMgr.Watcher(ord.Chain)
	if err != nil {
		return ord, chain.TxVerifyResult{ErrorCode: "chain_disabled", ErrorMsg: err.Error()}, nil
	}

	minTS := ord.CreatedAt - s.cfg.Order.ClockSkewSeconds
	res := watcher.VerifyTransaction(ctx, txHash, tok, ord.CanonicalHex, minTS)
	if !res.Verified {
		return ord, res, nil
	}

	// 防重放检查：严禁拿其他已支付订单的交易哈希重复核销
	used, err := s.store.IsTxHashUsedForAnotherOrder(ctx, ord.Chain, res.TxHash, res.LogIndex, ord.OrderID)
	if err != nil {
		return ord, chain.TxVerifyResult{ErrorCode: "db_error", ErrorMsg: err.Error()}, err
	}
	if used {
		return ord, chain.TxVerifyResult{
			Verified:  false,
			ErrorCode: "tx_already_used",
			ErrorMsg:  "该交易哈希已被其他订单核销，禁止重复使用",
			TxHash:    res.TxHash,
		}, nil
	}

	// 幂等落库流水
	_, _ = s.store.RecordTransferIfNew(ctx, model.ChainTransfer{
		Chain:          ord.Chain,
		Token:          ord.Token,
		ContractHex:    tok.ContractHex,
		TxHash:         res.TxHash,
		LogIndex:       res.LogIndex,
		BlockNumber:    res.BlockNumber,
		BlockTimestamp: res.BlockTimestamp,
		FromHex:        res.FromHex,
		ToHex:          ord.CanonicalHex,
		AmountMicro:    res.AmountMicro,
		MatchedOrderID: ord.OrderID,
	})

	app, _ := s.store.GetApp(ctx, ord.AppID)
	tf := chain.ObservedTransfer{
		Chain:          ord.Chain,
		Token:          ord.Token,
		ContractHex:    tok.ContractHex,
		TxHash:         res.TxHash,
		LogIndex:       res.LogIndex,
		BlockNumber:    res.BlockNumber,
		BlockTimestamp: res.BlockTimestamp,
		FromHex:        res.FromHex,
		ToHex:          ord.CanonicalHex,
		AmountMicro:    res.AmountMicro,
		Confirmations:  res.Confirmations,
	}

	if isAmountMatched(res.AmountMicro, ord.ExpectedAmountMicro, app) {
		s.applyMatchedTransfer(ctx, ord, tf, app)
	} else {
		s.applyAnomalyTransfer(ctx, ord, tf, app)
	}
	fresh, _ := s.store.GetOrder(ctx, ord.OrderID)
	if fresh != nil {
		ord = fresh
	}
	return ord, res, nil
}

// ManualConfirmOrder 管理员人工一键确认补单（用于处理 underpaid / overpaid / late_paid / expired 等异常单）。
func (s *OrderService) ManualConfirmOrder(ctx context.Context, orderID string) (*model.Order, error) {
	ord, err := s.store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if ord == nil {
		return nil, fmt.Errorf("订单不存在: %s", orderID)
	}
	if ord.Status == model.OrderStatusPaid {
		return ord, nil
	}
	paidMicro := ord.PaidAmountMicro
	if paidMicro <= 0 {
		paidMicro = ord.ExpectedAmountMicro
	}
	updated, changed, err := s.store.UpdateOrderStatus(
		ctx,
		orderID,
		[]string{
			model.OrderStatusPending,
			model.OrderStatusConfirming,
			model.OrderStatusUnderpaid,
			model.OrderStatusOverpaid,
			model.OrderStatusLatePaid,
			model.OrderStatusExpired,
		},
		model.OrderStatusPaid,
		paidMicro, ord.TxHash, ord.LogIndex, ord.RequiredConfs,
	)
	if err != nil {
		return nil, err
	}
	if changed {
		s.afterOrderPaid(ctx, updated, "manual_confirm")
	}
	return updated, nil
}

// CancelOrder 取消未支付订单并立即释放金额槽位。
func (s *OrderService) CancelOrder(ctx context.Context, orderID string) (*model.Order, error) {
	updated, _, err := s.store.UpdateOrderStatus(
		ctx,
		orderID,
		[]string{model.OrderStatusPending},
		model.OrderStatusCancelled,
		0, "", 0, 0,
	)
	return updated, err
}

func (s *OrderService) afterOrderPaid(ctx context.Context, ord *model.Order, source string) {
	app, _ := s.store.GetApp(ctx, ord.AppID)
	s.logger.Info("订单支付成功",
		"order_id", ord.OrderID,
		"app_id", ord.AppID,
		"chain", ord.Chain,
		"token", ord.Token,
		"amount", model.FormatAmountMicro(ord.PaidAmountMicro),
		"tx_hash", ord.TxHash,
		"source", source,
	)

	// 入队持久化 Webhook（若下单时或平台默认配置了 notify_url）
	if strings.TrimSpace(ord.NotifyURL) != "" {
		payloadJSON, err := buildWebhookPayload(ord, app)
		if err == nil {
			_, qErr := s.store.EnqueueWebhook(ctx, model.WebhookDelivery{
				OrderID:     ord.OrderID,
				AppID:       ord.AppID,
				TargetURL:   ord.NotifyURL,
				Protocol:    ord.WebhookProtocol,
				PayloadJSON: payloadJSON,
				MaxAttempts: 6,
			})
			if qErr != nil {
				s.logger.Error("Webhook 入队失败", "order_id", ord.OrderID, "error", qErr)
			} else if s.onWebhookWake != nil {
				s.onWebhookWake()
			}
		}
	}

	if s.notifier != nil {
		s.notifier.NotifyOrderPaid(ctx, app, ord, source)
	}
}

func (s *OrderService) inTimeWindow(ord *model.Order, blockTS int64) bool {
	if blockTS <= 0 {
		return true
	}
	if ord.CreatedAt > 0 && blockTS < ord.CreatedAt-s.cfg.Order.ClockSkewSeconds {
		return false
	}
	limitTS := ord.GraceUntil
	if limitTS <= 0 {
		limitTS = ord.ExpiresAt + s.cfg.Order.GraceSeconds
	}
	if limitTS > 0 && blockTS > limitTS+s.cfg.Order.ClockSkewSeconds {
		return false
	}
	return true
}

func isAmountMatched(paidMicro, expectedMicro int64, app *model.App) bool {
	if paidMicro == expectedMicro {
		return true
	}
	if app != nil && app.MatchMode == model.MatchModeTolerance && app.ToleranceMicro > 0 {
		// 左闭右开 [expected - tol, expected + tol)，相邻 2*tol 步长在数学上零重叠
		return paidMicro >= expectedMicro-app.ToleranceMicro && paidMicro < expectedMicro+app.ToleranceMicro
	}
	return false
}

func buildWebhookPayload(ord *model.Order, app *model.App) (string, error) {
	if ord.WebhookProtocol == model.WebhookProtocolBEpusdt {
		token := ""
		if app != nil {
			token = app.BEpusdtToken
		}
		fiatMicro := ord.FiatAmountMicro
		if fiatMicro <= 0 {
			fiatMicro = ord.BaseAmountMicro
		}
		// 对齐 dujiao-next v1.6.1 VerifyCallback：amount 为原始法币金额，actual_amount 为实收稳定币金额，均按 float64 参与 MD5 签名
		amountFloat, _ := strconv.ParseFloat(model.FormatAmountMicro(fiatMicro), 64)
		actualFloat, _ := strconv.ParseFloat(model.FormatAmountMicro(ord.PaidAmountMicro), 64)
		payload := map[string]any{
			"trade_id":             ord.OrderID,
			"order_id":             ord.MerchantOrderID,
			"amount":               amountFloat,
			"actual_amount":        actualFloat,
			"token":                ord.ReceiveAddress,
			"block_transaction_id": ord.TxHash,
			"status":               2, // BEpusdt 约定 2 = 支付成功
		}
		payload["signature"] = SignBEpusdt(payload, token)
		raw, err := json.Marshal(payload)
		return string(raw), err
	}

	fiatMicro := ord.FiatAmountMicro
	if fiatMicro <= 0 {
		fiatMicro = ord.BaseAmountMicro
	}
	fiat := ord.Fiat
	if fiat == "" {
		fiat = "USD"
	}
	payload := map[string]any{
		"event":             "order.paid",
		"order_id":          ord.OrderID,
		"app_id":            ord.AppID,
		"merchant_order_id": ord.MerchantOrderID,
		"chain":             ord.Chain,
		"token":             ord.Token,
		"fiat":              fiat,
		"fiat_amount":       model.FormatAmountMicro(fiatMicro),
		"receive_address":   ord.ReceiveAddress,
		"base_amount":       model.FormatAmountMicro(ord.BaseAmountMicro),
		"expected_amount":   model.FormatAmountMicro(ord.ExpectedAmountMicro),
		"paid_amount":       model.FormatAmountMicro(ord.PaidAmountMicro),
		"status":            ord.Status,
		"tx_hash":           ord.TxHash,
		"log_index":         ord.LogIndex,
		"paid_at":           ord.PaidAt,
	}
	raw, err := json.Marshal(payload)
	return string(raw), err
}
