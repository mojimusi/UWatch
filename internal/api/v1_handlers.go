package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/service"
	"github.com/mojimusi/UWatch/internal/store"
)

func (s *Server) formatOrderResponse(o *model.Order, includePublicURLs bool) map[string]any {
	resp := map[string]any{
		"order_id":               o.OrderID,
		"app_id":                 o.AppID,
		"merchant_order_id":      o.MerchantOrderID,
		"chain":                  o.Chain,
		"token":                  o.Token,
		"fiat":                   o.Fiat,
		"fiat_amount":            model.FormatAmountMicro(o.FiatAmountMicro),
		"receive_address":        o.ReceiveAddress,
		"base_amount":            model.FormatAmountMicro(o.BaseAmountMicro),
		"expected_amount":        model.FormatAmountMicro(o.ExpectedAmountMicro),
		"paid_amount":            model.FormatAmountMicro(o.PaidAmountMicro),
		"status":                 o.Status,
		"tx_hash":                o.TxHash,
		"confirmations":          o.Confirmations,
		"required_confirmations": o.RequiredConfs,
		"expires_at":             o.ExpiresAt,
		"grace_until":            o.GraceUntil,
		"paid_at":                o.PaidAt,
		"created_at":             o.CreatedAt,
		"redirect_url":           o.RedirectURL,
	}
	if ch, ok := s.cfg.Chains[o.Chain]; ok {
		resp["chain_name"] = ch.DisplayName
		if o.TxHash != "" && ch.ExplorerTxURL != "" {
			resp["explorer_tx_url"] = strings.ReplaceAll(ch.ExplorerTxURL, "{tx}", o.TxHash)
		}
	}
	if includePublicURLs && o.StatusToken != "" {
		base := s.cfg.Server.PublicBaseURL
		resp["status_token"] = o.StatusToken
		resp["status_url"] = fmt.Sprintf("%s/api/v1/public/orders/%s/status?token=%s", base, o.OrderID, o.StatusToken)
		resp["qr_svg_url"] = fmt.Sprintf("%s/api/v1/public/orders/%s/qr.svg?token=%s", base, o.OrderID, o.StatusToken)
		resp["verify_tx_url"] = fmt.Sprintf("%s/api/v1/public/orders/%s/verify-tx?token=%s", base, o.OrderID, o.StatusToken)
		if s.cfg.Checkout.Enabled {
			resp["checkout_url"] = fmt.Sprintf("%s/pay/%s?token=%s", base, o.OrderID, o.StatusToken)
		}
	}
	return resp
}

// handleV1Orders 处理 POST /api/v1/orders 创建订单。
func (s *Server) handleV1Orders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 POST")
		return
	}
	body, err := readBodyLimited(r, 64<<10)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_body", "读取请求体失败")
		return
	}
	app, code, msg := s.authenticateApp(r, body)
	if code != http.StatusOK {
		writeJSONError(w, code, "unauthorized", msg)
		return
	}

	var req struct {
		MerchantOrderID string `json:"merchant_order_id"`
		Chain           string `json:"chain"`
		Token           string `json:"token"`
		Fiat            string `json:"fiat"` // 可选：USD / USDT / CNY（默认 USD）
		Amount          string `json:"amount"`
		NotifyURL       string `json:"notify_url"`
		RedirectURL     string `json:"redirect_url"`
		TTLSeconds      int64  `json:"ttl_seconds"`
		WalletGroupID   string `json:"wallet_group_id"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", "请求 JSON 格式非法")
		return
	}
	if req.Token == "" {
		req.Token = "USDT"
	}

	ord, existed, err := s.orderSvc.CreateOrder(r.Context(), service.CreateOrderRequest{
		AppID:           app.AppID,
		MerchantOrderID: req.MerchantOrderID,
		Chain:           req.Chain,
		Token:           req.Token,
		Fiat:            req.Fiat,
		AmountStr:       req.Amount,
		NotifyURL:       req.NotifyURL,
		RedirectURL:     req.RedirectURL,
		WebhookProtocol: model.WebhookProtocolV1,
		TTLSeconds:      req.TTLSeconds,
		WalletGroupID:   req.WalletGroupID,
	})
	if err != nil {
		status := http.StatusBadRequest
		errCode := "create_order_failed"
		if errors.Is(err, store.ErrNoAvailableAddress) || errors.Is(err, store.ErrAmountSlotExhausted) {
			status = http.StatusServiceUnavailable
			errCode = "pool_busy"
		}
		writeJSONError(w, status, errCode, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"idempotent": existed,
		"order":    s.formatOrderResponse(ord, true),
	})
}

// handleV1OrderSubroute 处理 /api/v1/orders/{id}[/cancel|/verify-tx]。
func (s *Server) handleV1OrderSubroute(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/orders/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSONError(w, http.StatusNotFound, "not_found", "缺少 order_id")
		return
	}
	orderID := parts[0]
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}

	var body []byte
	if r.Method == http.MethodPost {
		var err error
		body, err = readBodyLimited(r, 32<<10)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_body", "读取请求体失败")
			return
		}
	}
	app, code, msg := s.authenticateApp(r, body)
	if code != http.StatusOK {
		writeJSONError(w, code, "unauthorized", msg)
		return
	}

	ord, err := s.store.GetOrder(r.Context(), orderID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	if ord == nil || ord.AppID != app.AppID {
		writeJSONError(w, http.StatusNotFound, "order_not_found", "订单不存在")
		return
	}

	switch {
	case action == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"order": s.formatOrderResponse(ord, true),
		})
	case action == "cancel" && r.Method == http.MethodPost:
		updated, err := s.orderSvc.CancelOrder(r.Context(), orderID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "cancel_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"order": s.formatOrderResponse(updated, false),
		})
	case action == "verify-tx" && r.Method == http.MethodPost:
		var req struct {
			TxHash string `json:"tx_hash"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_json", "请求 JSON 格式非法")
			return
		}
		updated, res, err := s.orderSvc.VerifyTxForOrder(r.Context(), orderID, req.TxHash)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "verify_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         res.Verified,
			"verified":   res.Verified,
			"error_code": res.ErrorCode,
			"message":    res.ErrorMsg,
			"order":      s.formatOrderResponse(updated, false),
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "不支持的路由或方法")
	}
}

// handlePublicOrderSubroute 处理面向终端用户前端的无头公开接口（凭短效 status_token 访问，无需暴露 App Secret）。
func (s *Server) handlePublicOrderSubroute(w http.ResponseWriter, r *http.Request) {
	setPublicCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/public/orders/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 2 {
		writeJSONError(w, http.StatusNotFound, "not_found", "非法路径")
		return
	}
	orderID, action := parts[0], parts[1]
	token := strings.TrimSpace(r.URL.Query().Get("token"))

	ord, err := s.store.GetOrder(r.Context(), orderID)
	if err != nil || ord == nil {
		writeJSONError(w, http.StatusNotFound, "order_not_found", "订单不存在")
		return
	}
	if ord.StatusToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(ord.StatusToken)) != 1 {
		writeJSONError(w, http.StatusForbidden, "invalid_token", "访问令牌无效")
		return
	}

	switch {
	case action == "status" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"order": s.formatOrderResponse(ord, false),
		})
	case action == "qr.svg" && r.Method == http.MethodGet:
		svg, err := buildQRCodeSVG(ord.ReceiveAddress)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "qr_error", "生成二维码失败")
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(svg))
	case action == "verify-tx" && r.Method == http.MethodPost:
		body, err := readBodyLimited(r, 16<<10)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_body", "读取请求体失败")
			return
		}
		var req struct {
			TxHash string `json:"tx_hash"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_json", "请求 JSON 格式非法")
			return
		}
		updated, res, err := s.orderSvc.VerifyTxForOrder(r.Context(), orderID, req.TxHash)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "verify_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         res.Verified,
			"verified":   res.Verified,
			"error_code": res.ErrorCode,
			"message":    res.ErrorMsg,
			"order":      s.formatOrderResponse(updated, false),
		})
	default:
		writeJSONError(w, http.StatusNotFound, "not_found", "未知公开操作")
	}
}

// buildQRCodeSVG 使用纯 Go 将收款地址渲染为极轻、高清晰度矢量 SVG 二维码（零外部图形库依赖）。
func buildQRCodeSVG(content string) (string, error) {
	qr, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", err
	}
	bitmap := qr.Bitmap()
	size := len(bitmap)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, size, size))
	sb.WriteString(`<rect width="100%" height="100%" fill="#ffffff"/>`)
	sb.WriteString(`<path fill="#0f172a" d="`)
	for y, row := range bitmap {
		for x, dark := range row {
			if dark {
				sb.WriteString(fmt.Sprintf("M%d %dh1v1h-1z", x, y))
			}
		}
	}
	sb.WriteString(`"/></svg>`)
	return sb.String(), nil
}

// ===== 管理员接口 =====

func (s *Server) handleAdminApps(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdmin(r) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "管理员鉴权失败")
		return
	}
	switch r.Method {
	case http.MethodGet:
		apps, err := s.store.ListApps(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		// 脱敏返回密钥
		for i := range apps {
			apps[i].APISecret = ""
			apps[i].BEpusdtToken = ""
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "apps": apps})
	case http.MethodPost:
		body, err := readBodyLimited(r, 32<<10)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_body", "读取请求体失败")
			return
		}
		var app model.App
		if err := json.Unmarshal(body, &app); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_json", "JSON 格式非法")
			return
		}
		if strings.TrimSpace(app.AppID) == "" {
			writeJSONError(w, http.StatusBadRequest, "invalid_app_id", "app_id 不能为空")
			return
		}
		if err := s.store.UpsertApp(r.Context(), app); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "app_id": app.AppID})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 GET/POST")
	}
}

func (s *Server) handleAdminAddresses(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdmin(r) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "管理员鉴权失败")
		return
	}
	switch r.Method {
	case http.MethodGet:
		addrs, err := s.store.ListWalletAddresses(r.Context(), r.URL.Query().Get("group_id"), r.URL.Query().Get("chain"))
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "addresses": addrs})
	case http.MethodPost:
		body, err := readBodyLimited(r, 32<<10)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_body", "读取请求体失败")
			return
		}
		var req struct {
			GroupID       string `json:"group_id"`
			Chain         string `json:"chain"`
			Address       string `json:"address"`
			Label         string `json:"label"`
			Weight        int    `json:"weight"`
			DailyLimitUSD string `json:"daily_limit_usd"`
			MaxConcurrent int    `json:"max_concurrent"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_json", "JSON 格式非法")
			return
		}
		chainKey := strings.ToLower(strings.TrimSpace(req.Chain))
		chCfg, ok := s.cfg.Chains[chainKey]
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "unknown_chain", "不支持的链: "+req.Chain)
			return
		}
		normAddr, canonHex, err := addrutil.NormalizeAddress(chCfg.Type, req.Address)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_address", err.Error())
			return
		}
		var dailyMicro int64
		if strings.TrimSpace(req.DailyLimitUSD) != "" {
			dailyMicro, err = model.ParseAmountMicro(req.DailyLimitUSD)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid_limit", err.Error())
				return
			}
		}
		id, err := s.store.UpsertWalletAddress(r.Context(), model.WalletAddress{
			GroupID:         req.GroupID,
			Chain:           chainKey,
			Address:         normAddr,
			CanonicalHex:    canonHex,
			Label:           req.Label,
			Weight:          req.Weight,
			DailyLimitMicro: dailyMicro,
			MaxConcurrent:   req.MaxConcurrent,
			Enabled:         true,
		})
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "address": normAddr, "canonical_hex": canonHex})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 GET/POST")
	}
}

func (s *Server) handleAdminAddressSubroute(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdmin(r) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "管理员鉴权失败")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/addresses/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || parts[1] != "toggle" || r.Method != http.MethodPost {
		writeJSONError(w, http.StatusNotFound, "not_found", "非法路径")
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_id", "地址 ID 非法")
		return
	}
	body, _ := readBodyLimited(r, 8<<10)
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", "JSON 格式非法")
		return
	}
	if err := s.store.SetWalletAddressEnabled(r.Context(), id, req.Enabled); err != nil {
		writeJSONError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "enabled": req.Enabled})
}

func (s *Server) handleAdminOrderSubroute(w http.ResponseWriter, r *http.Request) {
	if !s.authenticateAdmin(r) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized", "管理员鉴权失败")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/orders/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || parts[1] != "confirm" || r.Method != http.MethodPost {
		writeJSONError(w, http.StatusNotFound, "not_found", "非法路径")
		return
	}
	ord, err := s.orderSvc.ManualConfirmOrder(r.Context(), parts[0])
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "confirm_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "order": s.formatOrderResponse(ord, false)})
}
