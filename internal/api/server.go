package api

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mojimusi/UWatch/internal/chain"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/service"
	"github.com/mojimusi/UWatch/internal/store"
)

// Server 封装 uwatch 全部 HTTP 路由（Headless REST API / 公开查单与 QR / Admin / BEpusdt 兼容 / 托管收银台）。
type Server struct {
	cfg       *config.Config
	store     *store.Store
	orderSvc  *service.OrderService
	chainMgr  *chain.Manager
	logger    *slog.Logger
	mux       *http.ServeMux
	startedAt time.Time
}

// NewServer 构造 HTTP 路由处理器。
func NewServer(
	cfg *config.Config,
	st *store.Store,
	orderSvc *service.OrderService,
	chainMgr *chain.Manager,
	logger *slog.Logger,
) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:       cfg,
		store:     st,
		orderSvc:  orderSvc,
		chainMgr:  chainMgr,
		logger:    logger,
		mux:       http.NewServeMux(),
		startedAt: time.Now(),
	}
	s.registerRoutes()
	return s
}

// Handler 返回标准 http.Handler，便于直接挂载 http.Server 或 httptest.NewServer。
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/health", s.handleHealth)
	s.mux.HandleFunc("/metrics", s.handleMetrics)

	// 现代多平台 REST API
	s.mux.HandleFunc("/api/v1/orders", s.handleV1Orders)
	s.mux.HandleFunc("/api/v1/orders/", s.handleV1OrderSubroute)

	// 公开无头接口（供接入方前端直调：状态轮询 / SVG 二维码 / 自助 TxHash 核销）
	s.mux.HandleFunc("/api/v1/public/orders/", s.handlePublicOrderSubroute)

	// 管理接口（Bearer AdminToken）
	s.mux.HandleFunc("/api/v1/admin/apps", s.handleAdminApps)
	s.mux.HandleFunc("/api/v1/admin/addresses", s.handleAdminAddresses)
	s.mux.HandleFunc("/api/v1/admin/addresses/", s.handleAdminAddressSubroute)
	s.mux.HandleFunc("/api/v1/admin/orders/", s.handleAdminOrderSubroute)

	// 可选 BEpusdt / Epusdt 协议兼容路由
	if s.cfg.Server.EnableBEpusdt {
		s.mux.HandleFunc("/api/v1/order/create-transaction", s.handleBEpusdtCreate)
		s.mux.HandleFunc("/api/v1/order/cancel-transaction", s.handleBEpusdtCancel)
	}

	// 可选白标托管收银台（支持 custom_dir 覆盖）
	if s.cfg.Checkout.Enabled {
		s.mux.HandleFunc("/pay/", s.handleCheckoutPage)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "仅支持 GET")
		return
	}
	activeOrders, _ := s.store.CountActiveOrders(r.Context())
	var chains []chain.ChainHealthSummary
	if s.chainMgr != nil {
		chains = s.chainMgr.HealthReport()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"uptime_seconds": int64(time.Since(s.startedAt).Seconds()),
		"active_orders":  activeOrders,
		"chains":         chains,
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	activeOrders, _ := s.store.CountActiveOrders(r.Context())
	var sb strings.Builder
	sb.WriteString("# HELP uwatch_active_orders Current active pending/confirming orders\n")
	sb.WriteString("# TYPE uwatch_active_orders gauge\n")
	sb.WriteString("uwatch_active_orders " + strconv.Itoa(activeOrders) + "\n")

	if s.chainMgr != nil {
		sb.WriteString("# HELP uwatch_rpc_requests_total Total RPC requests per provider\n")
		sb.WriteString("# TYPE uwatch_rpc_requests_total counter\n")
		sb.WriteString("# HELP uwatch_rpc_429_total Total HTTP/RPC 429 rate limits per provider\n")
		sb.WriteString("# TYPE uwatch_rpc_429_total counter\n")
		sb.WriteString("# HELP uwatch_rpc_healthy Whether RPC provider is healthy (1=healthy, 0=cooling)\n")
		sb.WriteString("# TYPE uwatch_rpc_healthy gauge\n")
		for _, ch := range s.chainMgr.HealthReport() {
			for _, p := range ch.Providers {
				labels := `{chain="` + escapeProm(ch.Chain) + `",pool="` + escapeProm(p.Pool) + `",provider="` + escapeProm(p.Name) + `"}`
				sb.WriteString("uwatch_rpc_requests_total" + labels + " " + strconv.FormatInt(p.TotalRequests, 10) + "\n")
				sb.WriteString("uwatch_rpc_429_total" + labels + " " + strconv.FormatInt(p.Total429s, 10) + "\n")
				h := "0"
				if p.Healthy {
					h = "1"
				}
				sb.WriteString("uwatch_rpc_healthy" + labels + " " + h + "\n")
			}
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(sb.String()))
}

func escapeProm(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// authenticateApp 校验 v1 REST API 签名（X-App-Id / X-Timestamp / X-Signature）。
func (s *Server) authenticateApp(r *http.Request, body []byte) (*model.App, int, string) {
	appID := strings.TrimSpace(r.Header.Get("X-App-Id"))
	tsStr := strings.TrimSpace(r.Header.Get("X-Timestamp"))
	sig := strings.TrimSpace(r.Header.Get("X-Signature"))
	if appID == "" {
		return nil, http.StatusUnauthorized, "缺少请求头 X-App-Id"
	}
	app, err := s.store.GetApp(r.Context(), appID)
	if err != nil {
		return nil, http.StatusInternalServerError, "查询平台信息失败"
	}
	if app == nil || !app.Enabled {
		return nil, http.StatusUnauthorized, "平台不存在或已停用"
	}
	// 若平台配置了 api_secret，则强制验签并防 5 分钟外重放
	if app.APISecret != "" {
		ts, err := strconv.ParseInt(tsStr, 10, 64)
		if err != nil {
			return nil, http.StatusUnauthorized, "缺少或非法的 X-Timestamp"
		}
		diff := time.Now().Unix() - ts
		if diff < -300 || diff > 300 {
			return nil, http.StatusUnauthorized, "请求时间戳偏差超过 300 秒"
		}
		if !service.VerifyV1Request(app.APISecret, tsStr, r.Method, r.URL.Path, body, sig) {
			return nil, http.StatusUnauthorized, "API 签名校验失败"
		}
	}
	return app, http.StatusOK, ""
}

func (s *Server) authenticateAdmin(r *http.Request) bool {
	if s.cfg.Server.AdminToken == "" {
		return false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	token := strings.TrimPrefix(auth, "Bearer ")
	if token == auth {
		token = strings.TrimSpace(r.Header.Get("X-Admin-Token"))
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.Server.AdminToken)) == 1
}

func readBodyLimited(r *http.Request, maxBytes int64) ([]byte, error) {
	defer r.Body.Close()
	return io.ReadAll(io.LimitReader(r.Body, maxBytes))
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"ok":         false,
		"error_code": code,
		"message":    msg,
	})
}

func setPublicCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
}
