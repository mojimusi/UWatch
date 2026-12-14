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
}
