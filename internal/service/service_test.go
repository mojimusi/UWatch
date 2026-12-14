package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mojimusi/UWatch/internal/chain"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/store"
)

type spyNotifier struct {
	paidCount    atomic.Int64
	anomalyCount atomic.Int64
	deadCount    atomic.Int64
}

func (s *spyNotifier) NotifyOrderPaid(ctx context.Context, app *model.App, order *model.Order, source string) {
	s.paidCount.Add(1)
}
func (s *spyNotifier) NotifyOrderAnomaly(ctx context.Context, app *model.App, order *model.Order, reason string) {
	s.anomalyCount.Add(1)
}
func (s *spyNotifier) NotifyWebhookDead(ctx context.Context, app *model.App, delivery model.WebhookDelivery) {
	s.deadCount.Add(1)
}

func TestOrderMatchingBatchTransferAndAnomalies(t *testing.T) {
	ctx := context.Background()
	cfg := config.DefaultConfig()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer st.Close()

	// 准备模拟 Webhook 接收端（校验 HMAC-SHA256 签名）
	var whReceived atomic.Int64
	const secret = "test-v1-secret-123"
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ts := r.Header.Get("X-UWatch-Timestamp")
		sig := r.Header.Get("X-UWatch-Signature")
		if sig != SignV1Webhook(secret, ts, body) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		whReceived.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer whSrv.Close()

	_ = st.UpsertWalletGroup(ctx, model.WalletGroup{GroupID: "default", Name: "默认", Strategy: model.StrategyIdleFirst})
	addr1 := "0x1111111111111111111111111111111111111111"
	addr2 := "0x2222222222222222222222222222222222222222"
	_, _ = st.UpsertWalletAddress(ctx, model.WalletAddress{GroupID: "default", Chain: "bsc", Address: addr1, CanonicalHex: addr1, Enabled: true})
	_, _ = st.UpsertWalletAddress(ctx, model.WalletAddress{GroupID: "default", Chain: "bsc", Address: addr2, CanonicalHex: addr2, Enabled: true})

	_ = st.UpsertApp(ctx, model.App{
		AppID: "shop", Name: "Shop", APISecret: secret, WalletGroupID: "default",
		DefaultNotify: whSrv.URL, MatchMode: model.MatchModeTolerance,
		ToleranceMicro: 50_000, AmountStepMicro: 100_000, Enabled: true,
	})

	spy := &spyNotifier{}
	svc := NewOrderService(cfg, st, nil)
	svc.SetNotifier(spy)
	whWorker := NewWebhookWorker(st, whSrv.Client(), spy, nil)

	// 1. 创建 2 笔订单（分别分到 addr1 和 addr2）
	o1, _, err := svc.CreateOrder(ctx, CreateOrderRequest{
		AppID: "shop", MerchantOrderID: "m1", Chain: "bsc", Token: "USDT", AmountStr: "10",
	})
	if err != nil {
		t.Fatalf("创建 o1 失败: %v", err)
	}
	o2, _, err := svc.CreateOrder(ctx, CreateOrderRequest{
		AppID: "shop", MerchantOrderID: "m2", Chain: "bsc", Token: "USDT", AmountStr: "20",
	})
	if err != nil {
		t.Fatalf("创建 o2 失败: %v", err)
	}

	// 2. 模拟交易所一笔批量转账交易（同一 tx_hash，不同 log_index=1 和 log_index=2）：
	//    - 对 o1 实付 9.96U（命中 ±0.05 容差区间）-> paid
	//    - 对 o2 实付 18.00U（明显少付）-> underpaid + 异常告警
	now := time.Now().Unix()
	batchTx := "0xcccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	err = svc.HandleObservedTransfers(ctx, "bsc", 5000, []chain.ObservedTransfer{
		{
			Chain: "bsc", Token: "USDT", ContractHex: cfg.Chains["bsc"].Tokens["USDT"].ContractHex,
			TxHash: batchTx, LogIndex: 1, BlockNumber: 4990, BlockTimestamp: now,
			ToHex: o1.CanonicalHex, AmountMicro: 9_960_000, Confirmations: 10,
		},
		{
			Chain: "bsc", Token: "USDT", ContractHex: cfg.Chains["bsc"].Tokens["USDT"].ContractHex,
			TxHash: batchTx, LogIndex: 2, BlockNumber: 4990, BlockTimestamp: now,
			ToHex: o2.CanonicalHex, AmountMicro: 18_000_000, Confirmations: 10,
		},
	})
	if err != nil {
		t.Fatalf("对账处理失败: %v", err)
	}

	got1, _ := st.GetOrder(ctx, o1.OrderID)
	got2, _ := st.GetOrder(ctx, o2.OrderID)
	if got1.Status != model.OrderStatusPaid || got1.PaidAmountMicro != 9_960_000 {
		t.Fatalf("o1 期望容差命中 paid，实际: %+v", got1)
	}
	if got2.Status != model.OrderStatusUnderpaid || got2.PaidAmountMicro != 18_000_000 {
		t.Fatalf("o2 期望标记为 underpaid，实际: %+v", got2)
	}
	if spy.paidCount.Load() != 1 || spy.anomalyCount.Load() != 1 {
		t.Fatalf("通知计数异常: paid=%d anomaly=%d", spy.paidCount.Load(), spy.anomalyCount.Load())
	}

	// 3. 重复回放同一批 transfers 必须完全幂等，不重复记账、不重复推通知
	_ = svc.HandleObservedTransfers(ctx, "bsc", 5001, []chain.ObservedTransfer{
		{
			Chain: "bsc", Token: "USDT", ContractHex: cfg.Chains["bsc"].Tokens["USDT"].ContractHex,
			TxHash: batchTx, LogIndex: 1, BlockNumber: 4990, BlockTimestamp: now,
			ToHex: o1.CanonicalHex, AmountMicro: 9_960_000, Confirmations: 11,
		},
	})
	if spy.paidCount.Load() != 1 {
		t.Fatalf("幂等去重失效，重复触发了到账通知")
	}

	// 4. 管理员人工确认补单 o2 -> paid 并触发第二条 Webhook
	if _, err := svc.ManualConfirmOrder(ctx, o2.OrderID); err != nil {
		t.Fatalf("人工补单失败: %v", err)
	}

	delivered := whWorker.ProcessDue(ctx)
	if delivered != 2 || whReceived.Load() != 2 {
		t.Fatalf("Webhook 投递数量不符: delivered=%d received=%d", delivered, whReceived.Load())
	}
}

func TestBEpusdtSignCompatibility(t *testing.T) {
	payload := map[string]any{
		"order_id":     "ef_1001",
		"amount":       19.0,
		"fiat":         "USD",
		"rate":         "1",
		"trade_type":   "usdt.bep20",
		"notify_url":   "https://eastflow.win/cb",
		"redirect_url": "https://eastflow.win/",
		"timeout":      1800,
	}
	sig := SignBEpusdt(payload, "my-bepusdt-token")
	payload["signature"] = sig
	if !VerifyBEpusdt(payload, "my-bepusdt-token") {
		t.Fatalf("BEpusdt 签名验签失败")
	}
	if VerifyBEpusdt(payload, "wrong-token") {
		t.Fatalf("错误 token 不应通过验签")
	}

	// 确认 json round-trip 后 float64 仍能验签通过
	raw, _ := json.Marshal(payload)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	if !VerifyBEpusdt(decoded, "my-bepusdt-token") {
		t.Fatalf("JSON 反序列化后 BEpusdt 验签失败")
	}
}
