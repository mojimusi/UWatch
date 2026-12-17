package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/service"
)

// mapBEpusdtTradeType 将 BEpusdt/Epusdt 的 trade_type 映射为 uwatch 标准 (chain, token)。
func mapBEpusdtTradeType(tradeType string) (string, string, error) {
	key := strings.ToLower(strings.TrimSpace(tradeType))
	switch key {
	case "", "usdt.trc20", "trc20":
		return "tron", "USDT", nil
	case "usdc.trc20":
		return "tron", "USDC", nil
	case "usdt.bep20", "usdt.bsc", "bep20":
		return "bsc", "USDT", nil
	case "usdc.bep20", "usdc.bsc":
		return "bsc", "USDC", nil
	case "usdt.arbitrum", "usdt.arb":
		return "arbitrum", "USDT", nil
	case "usdc.arbitrum", "usdc.arb":
		return "arbitrum", "USDC", nil
	case "usdt.polygon", "usdt.matic":
		return "polygon", "USDT", nil
	case "usdc.polygon", "usdc.matic":
		return "polygon", "USDC", nil
	case "usdt.base":
		return "base", "USDT", nil
	case "usdc.base":
		return "base", "USDC", nil
	default:
		return "", "", fmt.Errorf("不支持的 BEpusdt trade_type: %s", tradeType)
	}
}

func (s *Server) matchBEpusdtApp(r *http.Request, payload map[string]any) (*model.App, error) {
	apps, err := s.store.FindBEpusdtApps(r.Context())
	if err != nil {
		return nil, err
	}
	for i := range apps {
		if service.VerifyBEpusdt(payload, apps[i].BEpusdtToken) {
			return &apps[i], nil
		}
	}
	return nil, nil
}

// handleBEpusdtCreate 兼容 POST /api/v1/order/create-transaction（方便 eastflow / 独角数卡 / 彩虹易支付零代码迁移）。
func (s *Server) handleBEpusdtCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"status_code": 405, "message": "method not allowed"})
		return
	}
	body, err := readBodyLimited(r, 64<<10)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status_code": 400, "message": "bad body"})
		return
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status_code": 400, "message": "invalid json"})
		return
	}

	app, err := s.matchBEpusdtApp(r, payload)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status_code": 500, "message": err.Error()})
		return
	}
	if app == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status_code": 401, "message": "signature verification failed"})
		return
	}

	merchantOrderID := strings.TrimSpace(fmt.Sprintf("%v", payload["order_id"]))
	if merchantOrderID == "" || merchantOrderID == "<nil>" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status_code": 400, "message": "order_id is required"})
		return
	}
	tradeType, _ := payload["trade_type"].(string)
	chainName, tokenSym, err := mapBEpusdtTradeType(tradeType)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status_code": 400, "message": err.Error()})
		return
	}

	amtStr := formatAnyAmount(payload["amount"])
	fiatStr, _ := payload["fiat"].(string)
	var explicitRate float64
	if rawRate, ok := payload["rate"]; ok {
		if r, perr := strconv.ParseFloat(formatAnyAmount(rawRate), 64); perr == nil && r > 0 {
			explicitRate = r
		}
	}
	notifyURL, _ := payload["notify_url"].(string)
	redirectURL, _ := payload["redirect_url"].(string)
	var timeoutSec int64
	if rawTimeout, ok := payload["timeout"]; ok {
		if f, ok := rawTimeout.(float64); ok && f > 0 {
			timeoutSec = int64(f)
		}
	}

	ord, _, err := s.orderSvc.CreateOrder(r.Context(), service.CreateOrderRequest{
		AppID:           app.AppID,
		MerchantOrderID: merchantOrderID,
		Chain:           chainName,
		Token:           tokenSym,
		Fiat:            fiatStr,
		ExplicitRate:    explicitRate,
		AmountStr:       amtStr,
		NotifyURL:       notifyURL,
		RedirectURL:     redirectURL,
		WebhookProtocol: model.WebhookProtocolBEpusdt,
		TTLSeconds:      timeoutSec,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status_code": 400, "message": err.Error()})
		return
	}

	// 严格对齐 v03413/BEpusdt 与 dujiao-next v1.6.1 (bepusdt.go:237-246)：
	// data.fiat / data.amount / data.actual_amount 必须返回 string 类型！
	fiatMicro := ord.FiatAmountMicro
	if fiatMicro <= 0 {
		fiatMicro = ord.BaseAmountMicro
	}
	payURL := fmt.Sprintf("%s/pay/%s?token=%s", s.cfg.Server.PublicBaseURL, ord.OrderID, ord.StatusToken)

	writeJSON(w, http.StatusOK, map[string]any{
		"status_code": 200,
		"message":     "success",
		"data": map[string]any{
			"fiat":            ord.Fiat,
			"trade_id":        ord.OrderID,
			"order_id":        ord.MerchantOrderID,
			"amount":          model.FormatAmountMicro(fiatMicro),
			"actual_amount":   model.FormatAmountMicro(ord.ExpectedAmountMicro),
			"token":           ord.ReceiveAddress,
			"expiration_time": ord.ExpiresAt - ord.CreatedAt,
			"payment_url":     payURL,
		},
	})
}

// handleBEpusdtCancel 兼容 POST /api/v1/order/cancel-transaction。
func (s *Server) handleBEpusdtCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"status_code": 405, "message": "method not allowed"})
		return
	}
	body, err := readBodyLimited(r, 32<<10)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status_code": 400, "message": "bad body"})
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status_code": 400, "message": "invalid json"})
		return
	}
	app, err := s.matchBEpusdtApp(r, payload)
	if err != nil || app == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"status_code": 401, "message": "signature verification failed"})
		return
	}
	tradeID, _ := payload["trade_id"].(string)
	ord, err := s.store.GetOrder(r.Context(), strings.TrimSpace(tradeID))
	if err != nil || ord == nil || ord.AppID != app.AppID {
		writeJSON(w, http.StatusOK, map[string]any{"status_code": 404, "message": "order not found"})
		return
	}
	if _, err := s.orderSvc.CancelOrder(r.Context(), ord.OrderID); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status_code": 400, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status_code": 200, "message": "success"})
}

func formatAnyAmount(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(val, 10)
	case int:
		return strconv.Itoa(val)
	default:
		return ""
	}
}
