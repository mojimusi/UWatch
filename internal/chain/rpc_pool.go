package chain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/mojimusi/UWatch/internal/config"
)

// RateLimitAlertFunc 是某个 RPC 账号触发 429 熔断时的告警回调函数。
type RateLimitAlertFunc func(chainName, poolName, providerName, reason string)

// ProviderStats 描述单个 RPC 账号/节点的实时健康与配额统计（用于 /health /metrics /rpc）。
type ProviderStats struct {
	Name            string `json:"name"`
	URL             string `json:"url"`
	Pool            string `json:"pool"`
	Healthy         bool   `json:"healthy"`
	CooldownLeftSec int64  `json:"cooldown_left_sec"`
	MaxBlockRange   int64  `json:"max_block_range"`
	TotalRequests   int64  `json:"total_requests"`
	Total429s       int64  `json:"total_429s"`
	TotalErrors     int64  `json:"total_errors"`
	LastError       string `json:"last_error,omitempty"`
}

type providerNode struct {
	cfg     config.RPCProviderConfig
	limiter *rate.Limiter

	mu              sync.Mutex
	consecutiveErrs int
	cooldownUntil   time.Time
	totalRequests   int64
	total429s       int64
	totalErrors     int64
	lastError       string
}

func newProviderNode(cfg config.RPCProviderConfig) *providerNode {
	if cfg.Name == "" {
		cfg.Name = cfg.URL
	}
	if cfg.RPSLimit <= 0 {
		cfg.RPSLimit = 5
	}
	if cfg.MaxBlockRange <= 0 {
		cfg.MaxBlockRange = 10
	}
	if cfg.CooldownSeconds <= 0 {
		cfg.CooldownSeconds = 45
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 8
	}
	burst := int(cfg.RPSLimit)
	if burst < 1 {
		burst = 1
	}
	return &providerNode{
		cfg:     cfg,
		limiter: rate.NewLimiter(rate.Limit(cfg.RPSLimit), burst),
	}
}

func (n *providerNode) isCooling(now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return now.Before(n.cooldownUntil)
}

func (n *providerNode) markOK() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.consecutiveErrs = 0
	n.cooldownUntil = time.Time{}
	n.lastError = ""
}

func (n *providerNode) markFailed(is429 bool, retryAfter time.Duration, errMsg string) time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.totalErrors++
	if is429 {
		n.total429s++
	}
	n.consecutiveErrs++
	n.lastError = errMsg

	// 指数退避（base * 2^(errs-1)，上限 5 分钟）+ ±15% 随机抖动，防 Retry Storm
	base := time.Duration(n.cfg.CooldownSeconds) * time.Second
	shift := n.consecutiveErrs - 1
	if shift > 4 {
		shift = 4
	}
	backoff := base * time.Duration(1<<shift)
	if backoff > 5*time.Minute {
		backoff = 5 * time.Minute
	}
	if retryAfter > backoff {
		backoff = retryAfter
	}
	jitter := time.Duration(float64(backoff) * (0.85 + rand.Float64()*0.30))
	n.cooldownUntil = time.Now().Add(jitter)
	return jitter
}

func (n *providerNode) stats(poolName string, now time.Time) ProviderStats {
	n.mu.Lock()
	defer n.mu.Unlock()
	var left int64
	if now.Before(n.cooldownUntil) {
		left = int64(n.cooldownUntil.Sub(now).Seconds())
		if left < 1 {
			left = 1
		}
	}
	return ProviderStats{
		Name:            n.cfg.Name,
		URL:             maskURLSecret(n.cfg.URL),
		Pool:            poolName,
		Healthy:         left == 0,
		CooldownLeftSec: left,
		MaxBlockRange:   n.cfg.MaxBlockRange,
		TotalRequests:   n.totalRequests,
		Total429s:       n.total429s,
		TotalErrors:     n.totalErrors,
		LastError:       n.lastError,
	}
}

// RPCPool 多账号多节点防 429 池：支持 round-robin（免费均摊）与 priority（免费优先/付费兜底）。
type RPCPool struct {
	chainName      string
	poolName       string
	preferPriority bool
	nodes          []*providerNode
	httpClient     *http.Client
	onAlert        RateLimitAlertFunc

	mu       sync.Mutex
	rrCursor int
}

// NewRPCPool 构造一层 RPC 节点池。
func NewRPCPool(
	chainName, poolName string,
	cfgs []config.RPCProviderConfig,
	preferPriority bool,
	httpClient *http.Client,
	onAlert RateLimitAlertFunc,
) *RPCPool {
	var nodes []*providerNode
	for _, c := range cfgs {
		if strings.TrimSpace(c.URL) == "" {
			continue
		}
		nodes = append(nodes, newProviderNode(c))
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &RPCPool{
		chainName:      chainName,
		poolName:       poolName,
		preferPriority: preferPriority,
		nodes:          nodes,
		httpClient:     httpClient,
		onAlert:        onAlert,
	}
}

// Size 返回池中配置的节点数量。
func (p *RPCPool) Size() int {
	return len(p.nodes)
}

// MinMaxBlockRange 返回池中节点的最小块跨度限制（安全上限）。
func (p *RPCPool) MaxBlockRangeHint() int64 {
	var best int64
	now := time.Now()
	for _, n := range p.nodes {
		if !n.isCooling(now) && n.cfg.MaxBlockRange > best {
			best = n.cfg.MaxBlockRange
		}
	}
	if best == 0 && len(p.nodes) > 0 {
		best = p.nodes[0].cfg.MaxBlockRange
	}
	if best <= 0 {
		return 10
	}
	return best
}

// Stats 导出该池全部节点的健康快照。
func (p *RPCPool) Stats() []ProviderStats {
	now := time.Now()
	out := make([]ProviderStats, 0, len(p.nodes))
	for _, n := range p.nodes {
		out = append(out, n.stats(p.poolName, now))
	}
	return out
}

func (p *RPCPool) orderedCandidates() []*providerNode {
	n := len(p.nodes)
	if n == 0 {
		return nil
	}
	p.mu.Lock()
	var base []*providerNode
	if p.preferPriority {
		base = append(base, p.nodes...)
	} else {
		start := p.rrCursor % n
		p.rrCursor = (p.rrCursor + 1) % n
		base = append(base, p.nodes[start:]...)
		base = append(base, p.nodes[:start]...)
	}
	p.mu.Unlock()

	now := time.Now()
	var healthy, cooling []*providerNode
	for _, node := range base {
		if node.isCooling(now) {
			cooling = append(cooling, node)
		} else {
			healthy = append(healthy, node)
		}
	}
	// 健康节点优先；若全部节点都短暂冷却，最后仍尝试冷却节点兜底避免彻底假死
	return append(healthy, cooling...)
}

type jsonRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *jsonRPCError   `json:"error"`
}

// CallJSONRPC 执行单次 JSON-RPC 调用；命中 429/超时/节点报错自动冷却并毫秒级切下一个账号。
func (p *RPCPool) CallJSONRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	candidates := p.orderedCandidates()
	if len(candidates) == 0 {
		return nil, fmt.Errorf("[%s/%s] 未配置任何可用 RPC 节点", p.chainName, p.poolName)
	}

	reqBody, err := json.Marshal(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, node := range candidates {
		if err := node.limiter.Wait(ctx); err != nil {
			return nil, err
		}
		raw, is429, retryAfter, err := p.doHTTPPost(ctx, node, node.cfg.URL, reqBody)
		if err != nil {
			lastErr = err
			cool := node.markFailed(is429, retryAfter, err.Error())
			if is429 && p.onAlert != nil {
				p.onAlert(p.chainName, p.poolName, node.cfg.Name, fmt.Sprintf("HTTP 429 限流，已自动冷却 %ds 并切换备用节点", int(cool.Seconds())))
			}
			continue
		}

		var rpcResp jsonRPCResponse
		if err := json.Unmarshal(raw, &rpcResp); err != nil {
			lastErr = fmt.Errorf("解析 JSON-RPC 响应失败: %w", err)
			node.markFailed(false, 0, lastErr.Error())
			continue
		}
		if rpcResp.Error != nil {
			errMsg := fmt.Sprintf("rpc error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
			isLimit := isRateLimitMessage(rpcResp.Error.Code, rpcResp.Error.Message)
			lastErr = errors.New(errMsg)
			cool := node.markFailed(isLimit, 0, errMsg)
			if isLimit && p.onAlert != nil {
				p.onAlert(p.chainName, p.poolName, node.cfg.Name, fmt.Sprintf("RPC 限流 (%s)，已冷却 %ds", errMsg, int(cool.Seconds())))
			}
			continue
		}
		node.markOK()
		return rpcResp.Result, nil
	}
	return nil, fmt.Errorf("[%s/%s] 全部节点调用 %s 失败: %w", p.chainName, p.poolName, method, lastErr)
}

// BatchJSONRPC 将多个只读 JSON-RPC 调用合并为单次 HTTP Batch 往返（用于无 Multicall3 链的批量 balanceOf）。
func (p *RPCPool) BatchJSONRPC(ctx context.Context, method string, paramsList []any) ([]json.RawMessage, error) {
	if len(paramsList) == 0 {
		return nil, nil
	}
	candidates := p.orderedCandidates()
	if len(candidates) == 0 {
		return nil, fmt.Errorf("[%s/%s] 未配置任何可用 RPC 节点", p.chainName, p.poolName)
	}

	batch := make([]jsonRPCRequest, len(paramsList))
	for i, pm := range paramsList {
		batch[i] = jsonRPCRequest{
			JSONRPC: "2.0",
			ID:      i + 1,
			Method:  method,
			Params:  pm,
		}
	}
	reqBody, err := json.Marshal(batch)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, node := range candidates {
		if err := node.limiter.Wait(ctx); err != nil {
			return nil, err
		}
		raw, is429, retryAfter, err := p.doHTTPPost(ctx, node, node.cfg.URL, reqBody)
		if err != nil {
			lastErr = err
			cool := node.markFailed(is429, retryAfter, err.Error())
			if is429 && p.onAlert != nil {
				p.onAlert(p.chainName, p.poolName, node.cfg.Name, fmt.Sprintf("Batch HTTP 429，已冷却 %ds", int(cool.Seconds())))
			}
			continue
		}
		var resps []jsonRPCResponse
		if err := json.Unmarshal(raw, &resps); err != nil {
			lastErr = fmt.Errorf("节点不支持 Batch JSON-RPC: %w", err)
			node.markFailed(false, 0, lastErr.Error())
			continue
		}
		results := make([]json.RawMessage, len(paramsList))
		var rpcErr error
		for _, r := range resps {
			if r.Error != nil {
				rpcErr = fmt.Errorf("batch item %d error %d: %s", r.ID, r.Error.Code, r.Error.Message)
				break
			}
			if r.ID >= 1 && r.ID <= len(results) {
				results[r.ID-1] = r.Result
			}
		}
		if rpcErr != nil {
			lastErr = rpcErr
			node.markFailed(false, 0, rpcErr.Error())
			continue
		}
		node.markOK()
		return results, nil
	}
	return nil, fmt.Errorf("[%s/%s] 全部节点 Batch %s 失败: %w", p.chainName, p.poolName, method, lastErr)
}

// PostFullNodeJSON 调用 TRON FullNode HTTP 接口（如 /wallet/getnowblock、/wallet/gettransactioninfobyblocknum）。
func (p *RPCPool) PostFullNodeJSON(ctx context.Context, path string, payload any) ([]byte, error) {
	candidates := p.orderedCandidates()
	if len(candidates) == 0 {
		return nil, fmt.Errorf("[%s/%s] 未配置 FullNode 节点", p.chainName, p.poolName)
	}
	reqBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, node := range candidates {
		if err := node.limiter.Wait(ctx); err != nil {
			return nil, err
		}
		target := strings.TrimRight(node.cfg.URL, "/") + "/" + strings.TrimLeft(path, "/")
		raw, is429, retryAfter, err := p.doHTTPPost(ctx, node, target, reqBody)
		if err != nil {
			lastErr = err
			cool := node.markFailed(is429, retryAfter, err.Error())
			if is429 && p.onAlert != nil {
				p.onAlert(p.chainName, p.poolName, node.cfg.Name, fmt.Sprintf("FullNode HTTP 429，已冷却 %ds", int(cool.Seconds())))
			}
			continue
		}
		node.markOK()
		return raw, nil
	}
	return nil, fmt.Errorf("[%s/%s] 全部 FullNode 调用 %s 失败: %w", p.chainName, p.poolName, path, lastErr)
}

func (p *RPCPool) doHTTPPost(ctx context.Context, node *providerNode, targetURL string, body []byte) ([]byte, bool, time.Duration, error) {
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(node.cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, false, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "uwatch/1.0")
	for k, v := range node.cfg.Headers {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}

	node.mu.Lock()
	node.totalRequests++
	node.mu.Unlock()

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, false, 0, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, false, 0, err
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		ra := parseRetryAfter(resp.Header.Get("Retry-After"))
		return nil, true, ra, fmt.Errorf("HTTP 429: %s", truncateStr(string(respBytes), 120))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateStr(string(respBytes), 120))
	}
	return respBytes, false, 0, nil
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func isRateLimitMessage(code int, msg string) bool {
	if code == -32005 || code == 429 {
		return true
	}
	low := strings.ToLower(msg)
	return strings.Contains(low, "rate limit") ||
		strings.Contains(low, "too many requests") ||
		strings.Contains(low, "exceeded") ||
		strings.Contains(low, "quota")
}

func maskURLSecret(u string) string {
	// 隐藏 Alchemy/NodeReal 等 URL 末尾可能包含的 API Key 段，避免监控输出泄漏密钥
	parts := strings.Split(u, "/")
	if len(parts) >= 4 {
		last := parts[len(parts)-1]
		if len(last) > 16 {
			parts[len(parts)-1] = last[:4] + "****" + last[len(last)-4:]
			return strings.Join(parts, "/")
		}
	}
	return u
}

func truncateStr(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
