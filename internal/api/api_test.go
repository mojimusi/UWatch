package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mojimusi/UWatch/internal/chain"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/service"
	"github.com/mojimusi/UWatch/internal/store"
	"github.com/mojimusi/UWatch/internal/tgbot"
)

func TestEndToEndAPIWhiteLabelCheckoutBEpusdtAndTGBot(t *testing.T) {
	ctx := context.Background()
	cfg := config.DefaultConfig()
	cfg.Server.AdminToken = "admin-secret"
	cfg.Server.EnableBEpusdt = true
	cfg.Checkout.Enabled = true

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer st.Close()

	_ = st.UpsertWalletGroup(ctx, model.WalletGroup{GroupID: "default", Name: "共享主池", Strategy: model.StrategyIdleFirst})
	_, _ = st.UpsertWalletAddress(ctx, model.WalletAddress{
		GroupID: "default", Chain: "bsc",
		Address:      "0x1111111111111111111111111111111111111111",
		CanonicalHex: "0x1111111111111111111111111111111111111111",
		Label:        "BSC-1", Enabled: true,
	})
	_, _ = st.UpsertWalletAddress(ctx, model.WalletAddress{
		GroupID: "default", Chain: "tron",
		Address:      "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t",
		CanonicalHex: "0xa614f803b6fd780986a42c78ec9c7f77e6ded13c",
		Label:        "TRON-1", Enabled: true,
	})
	_ = st.UpsertApp(ctx, model.App{
		AppID: "eastflow", Name: "EastFlow", APISecret: "ef-secret", BEpusdtToken: "ef-bep-token",
		WalletGroupID: "default", BrandName: "EastFlow Pro 收银台", Theme: "dark", AccentHex: "#6366f1",
		MatchMode: model.MatchModeExact, AmountStepMicro: 10_000, Enabled: true,
	})

	orderSvc := service.NewOrderService(cfg, st, nil)
	chainMgr := chain.NewManager(cfg, st, orderSvc.HandleObservedTransfers, nil, nil, nil)
	orderSvc.SetChainManager(chainMgr)

	srv := NewServer(cfg, st, orderSvc, chainMgr, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	cfg.Server.PublicBaseURL = ts.URL

	// 1. 现代 v1 签名下单
	bodyBytes := []byte(`{"merchant_order_id":"ord_v1_1","chain":"bsc","token":"USDT","amount":"19.9"}`)
	nowStr := strconv.FormatInt(time.Now().Unix(), 10)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/orders", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-App-Id", "eastflow")
	req.Header.Set("X-Timestamp", nowStr)
	req.Header.Set("X-Signature", service.SignV1Request("ef-secret", nowStr, http.MethodPost, "/api/v1/orders", bodyBytes))

	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("v1 下单失败: status=%v err=%v", resp.StatusCode, err)
	}
	var createRes struct {
		OK    bool           `json:"ok"`
		Order map[string]any `json:"order"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&createRes)
	resp.Body.Close()

	orderID := createRes.Order["order_id"].(string)
	statusToken := createRes.Order["status_token"].(string)
	if !createRes.OK || orderID == "" || statusToken == "" {
		t.Fatalf("下单返回缺少关键字段: %+v", createRes)
	}

	// 2. 公开无头接口：查状态 & 获取 SVG 二维码
	qrResp, err := http.Get(ts.URL + "/api/v1/public/orders/" + orderID + "/qr.svg?token=" + statusToken)
	if err != nil || qrResp.StatusCode != http.StatusOK {
		t.Fatalf("获取 QR SVG 失败: err=%v", err)
	}
	qrBody, _ := io.ReadAll(qrResp.Body)
	qrResp.Body.Close()
	if !strings.Contains(string(qrBody), "<svg") {
		t.Fatalf("QR 响应不是有效 SVG")
	}

	// 3. 白标托管收银台页面渲染：应包含该平台的自定义品牌名与暗黑主色
	payResp, err := http.Get(ts.URL + "/pay/" + orderID + "?token=" + statusToken)
	if err != nil || payResp.StatusCode != http.StatusOK {
		t.Fatalf("访问白标收银台失败: err=%v", err)
	}
	payHTML, _ := io.ReadAll(payResp.Body)
	payResp.Body.Close()
	if !strings.Contains(string(payHTML), "EastFlow Pro 收银台") || !strings.Contains(string(payHTML), "#6366f1") {
		t.Fatalf("白标收银台未正确注入平台品牌配置")
	}

	// 4. BEpusdt 兼容路由下单（验证 TRON TRC20）
	bepPayload := map[string]any{
		"order_id":     "bep_order_99",
		"amount":       29.5,
		"trade_type":   "usdt.trc20",
		"notify_url":   "https://example.com/cb",
		"redirect_url": "https://example.com/",
		"timeout":      1200,
	}
	bepPayload["signature"] = service.SignBEpusdt(bepPayload, "ef-bep-token")
	bepRaw, _ := json.Marshal(bepPayload)
	bepResp, err := http.Post(ts.URL+"/api/v1/order/create-transaction", "application/json", bytes.NewReader(bepRaw))
	if err != nil || bepResp.StatusCode != http.StatusOK {
		t.Fatalf("BEpusdt 兼容下单失败: err=%v", err)
	}
	var bepRes struct {
		StatusCode int            `json:"status_code"`
		Data       map[string]any `json:"data"`
	}
	_ = json.NewDecoder(bepResp.Body).Decode(&bepRes)
	bepResp.Body.Close()
	if bepRes.StatusCode != 200 || bepRes.Data["token"] != "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t" {
		t.Fatalf("BEpusdt 兼容响应异常: %+v", bepRes)
	}

	// 5. 健康检查与 Prometheus Metrics
	mResp, err := http.Get(ts.URL + "/metrics")
	if err != nil || mResp.StatusCode != http.StatusOK {
		t.Fatalf("metrics 异常: err=%v", err)
	}
	mBody, _ := io.ReadAll(mResp.Body)
	mResp.Body.Close()
	if !strings.Contains(string(mBody), "uwatch_active_orders 2") {
		t.Fatalf("metrics 活跃订单数不符: %s", string(mBody))
	}

	// 6. TG Bot 管理指令闭环验证（/apps, /addr list, /rpc, /pay）
	bot := tgbot.NewBot(cfg, st, orderSvc, chainMgr, nil, nil, nil)
	if out := bot.DispatchCommand(ctx, "/apps"); !strings.Contains(out, "eastflow") {
		t.Fatalf("TG /apps 输出异常: %s", out)
	}
	if out := bot.DispatchCommand(ctx, "/rpc"); !strings.Contains(out, "BSC") || !strings.Contains(out, "TRON") {
		t.Fatalf("TG /rpc 输出异常: %s", out)
	}
	if out := bot.DispatchCommand(ctx, "/help"); !strings.Contains(out, "/verify") {
		t.Fatalf("TG /help 缺少 /verify 指令说明: %s", out)
	}
	if out := bot.DispatchCommand(ctx, "/pay eastflow bsc USDT 5"); !strings.Contains(out, "收款单已创建") {
		t.Fatalf("TG /pay 输出异常: %s", out)
	}

	// 7. 严格模拟 dujiao-next v1.6.1 真实下单 + CNY->USDT 折算 + 回调验签闭环（107.66 CNY / 6.7 = 16.07 USDT）
	var callbackReceived bool
	const djToken = "ef-bep-token"
	djCallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var cb struct {
			TradeID            string  `json:"trade_id"`
			OrderID            string  `json:"order_id"`
			Amount             float64 `json:"amount"`
			ActualAmount       float64 `json:"actual_amount"`
			Token              string  `json:"token"`
			BlockTransactionID string  `json:"block_transaction_id"`
			Signature          string  `json:"signature"`
			Status             int     `json:"status"`
		}
		if err := json.Unmarshal(raw, &cb); err != nil {
			t.Errorf("dujiao-next 回调 JSON 解析失败: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// 100% 复现 dujiao-next v1.6.1 bepusdt.go:357-373 验签逻辑
		params := map[string]any{
			"trade_id":             cb.TradeID,
			"order_id":             cb.OrderID,
			"amount":               cb.Amount,
			"actual_amount":        cb.ActualAmount,
			"token":                cb.Token,
			"block_transaction_id": cb.BlockTransactionID,
			"status":               cb.Status,
		}
		if cb.Status != 2 || cb.Amount != 107.66 || cb.ActualAmount != 16.07 {
			t.Errorf("回调金额或状态不符: %+v", cb)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if service.SignBEpusdt(params, djToken) != strings.ToLower(cb.Signature) {
			t.Errorf("dujiao-next VerifyCallback MD5 签名校验失败: got=%s", cb.Signature)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		callbackReceived = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer djCallbackSrv.Close()

	// 注入固定 6.70 汇率测试 CNY 折算（107.66 / 6.70 = 16.07）
	orderSvc.SetFXRateProvider(service.NewFXRateProvider(6.70, nil))
	whWorker := service.NewWebhookWorker(st, djCallbackSrv.Client(), nil, nil)

	djPayload := map[string]any{
		"order_id":     "DJP20261217151707084458",
		"amount":       107.66,
		"fiat":         "CNY",
		"trade_type":   "usdt.bep20",
		"notify_url":   djCallbackSrv.URL,
		"redirect_url": "https://aikeys.fun/pay",
	}
	djPayload["signature"] = service.SignBEpusdt(djPayload, djToken)
	djRaw, _ := json.Marshal(djPayload)
	djResp, err := http.Post(ts.URL+"/api/v1/order/create-transaction", "application/json", bytes.NewReader(djRaw))
	if err != nil || djResp.StatusCode != http.StatusOK {
		t.Fatalf("dujiao-next CNY 下单失败: err=%v", err)
	}
	// 严格使用 dujiao-next v1.6.1 bepusdt.go:234-247 的真实结构体（Amount & ActualAmount 必须为 string！）
	var djCreateResp struct {
		StatusCode int    `json:"status_code"`
		Message    string `json:"message"`
		Data       struct {
			Fiat           string `json:"fiat"`
			TradeID        string `json:"trade_id"`
			OrderID        string `json:"order_id"`
			Amount         string `json:"amount"`
			ActualAmount   string `json:"actual_amount"`
			Token          string `json:"token"`
			ExpirationTime int    `json:"expiration_time"`
			PaymentURL     string `json:"payment_url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(djResp.Body).Decode(&djCreateResp); err != nil {
		t.Fatalf("dujiao-next 真实结构体反序列化失败（string 类型不兼容）: %v", err)
	}
	djResp.Body.Close()

	if djCreateResp.StatusCode != 200 || djCreateResp.Data.Fiat != "CNY" ||
		djCreateResp.Data.Amount != "107.66" || djCreateResp.Data.ActualAmount != "16.07" {
		t.Fatalf("dujiao-next 下单响应不符: %+v", djCreateResp)
	}

	// 模拟链上收到 16.07 USDT 触发回调并验证 dujiao-next 验签通过
	err = orderSvc.HandleObservedTransfers(ctx, "bsc", 9000, []chain.ObservedTransfer{{
		Chain: "bsc", Token: "USDT", ContractHex: cfg.Chains["bsc"].Tokens["USDT"].ContractHex,
		TxHash: "0xdddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		LogIndex: 0, BlockNumber: 8995, BlockTimestamp: time.Now().Unix(),
		ToHex: "0x1111111111111111111111111111111111111111", AmountMicro: 16_070_000, Confirmations: 10,
	}})
	if err != nil {
		t.Fatalf("处理链上到账失败: %v", err)
	}
	whWorker.ProcessDue(ctx)
	if !callbackReceived {
		t.Fatalf("dujiao-next 回调未成功投递或验签未通过")
	}
}
