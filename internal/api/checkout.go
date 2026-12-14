package api

import (
	"crypto/subtle"
	"embed"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/mojimusi/UWatch/internal/model"
)

//go:embed static/checkout.html
var embeddedCheckoutFS embed.FS

type checkoutViewData struct {
	BrandName      string
	LogoURL        string
	Theme          string
	AccentHex      string
	OrderID        string
	MerchantID     string
	Chain          string
	ChainName      string
	Token          string
	ReceiveAddress string
	ExpectedAmount string
	Status         string
	ExpiresAt      int64
	StatusToken    string
	StatusURL      string
	QRURL          string
	VerifyTxURL    string
	RedirectURL    string
}

func (s *Server) handleCheckoutPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	orderID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/pay/"), "/")
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if orderID == "" {
		http.Error(w, "缺少订单号", http.StatusBadRequest)
		return
	}

	ord, err := s.store.GetOrder(r.Context(), orderID)
	if err != nil || ord == nil {
		http.Error(w, "订单不存在", http.StatusNotFound)
		return
	}
	if ord.StatusToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(ord.StatusToken)) != 1 {
		http.Error(w, "收银台访问令牌无效", http.StatusForbidden)
		return
	}

	app, _ := s.store.GetApp(r.Context(), ord.AppID)
	brand := s.cfg.Checkout.DefaultBrand
	theme := s.cfg.Checkout.DefaultTheme
	accent := s.cfg.Checkout.DefaultAccent
	logoURL := ""
	if app != nil {
		if app.BrandName != "" {
			brand = app.BrandName
		} else if app.Name != "" {
			brand = app.Name
		}
		if app.Theme != "" {
			theme = app.Theme
		}
		if app.AccentHex != "" {
			accent = app.AccentHex
		}
		logoURL = app.LogoURL
	}

	chainName := strings.ToUpper(ord.Chain)
	if ch, ok := s.cfg.Chains[ord.Chain]; ok && ch.DisplayName != "" {
		chainName = ch.DisplayName
	}

	view := checkoutViewData{
		BrandName:      brand,
		LogoURL:        logoURL,
		Theme:          theme,
		AccentHex:      accent,
		OrderID:        ord.OrderID,
		MerchantID:     ord.MerchantOrderID,
		Chain:          ord.Chain,
		ChainName:      chainName,
		Token:          ord.Token,
		ReceiveAddress: ord.ReceiveAddress,
		ExpectedAmount: model.FormatAmountMicro(ord.ExpectedAmountMicro),
		Status:         ord.Status,
		ExpiresAt:      ord.ExpiresAt,
		StatusToken:    ord.StatusToken,
		StatusURL:      "/api/v1/public/orders/" + ord.OrderID + "/status?token=" + ord.StatusToken,
		QRURL:          "/api/v1/public/orders/" + ord.OrderID + "/qr.svg?token=" + ord.StatusToken,
		VerifyTxURL:    "/api/v1/public/orders/" + ord.OrderID + "/verify-tx?token=" + ord.StatusToken,
		RedirectURL:    ord.RedirectURL,
	}

	tmpl, err := s.loadCheckoutTemplate()
	if err != nil {
		s.logger.Error("加载收银台模板失败", "error", err)
		http.Error(w, "收银台模板加载失败", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = tmpl.Execute(w, view)
}

func (s *Server) loadCheckoutTemplate() (*template.Template, error) {
	// 支持通过 checkout.custom_dir 磁盘文件覆盖内置模板，方便开源用户免重新编译定制 UI
	if dir := strings.TrimSpace(s.cfg.Checkout.CustomDir); dir != "" {
		customPath := filepath.Join(dir, "checkout.html")
		if raw, err := os.ReadFile(customPath); err == nil {
			return template.New("checkout.html").Parse(string(raw))
		}
	}
	return template.ParseFS(embeddedCheckoutFS, "static/checkout.html")
}
