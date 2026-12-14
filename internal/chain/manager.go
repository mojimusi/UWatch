package chain

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/store"
)

// Manager 统一管理全系统每条启用链的单例 ChainWatcher（跨多平台共享，杜绝重复扫块）。
type Manager struct {
	watchers map[string]*ChainWatcher
	wg       sync.WaitGroup
}

// NewManager 为配置文件中每条启用链初始化单例监听器。
func NewManager(
	cfg *config.Config,
	st *store.Store,
	handler TransferHandler,
	httpClient *http.Client,
	onAlert RateLimitAlertFunc,
	logger *slog.Logger,
) *Manager {
	m := &Manager{watchers: make(map[string]*ChainWatcher)}
	for name, chCfg := range cfg.Chains {
		if chCfg == nil || !chCfg.Enabled {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(name))
		m.watchers[key] = NewChainWatcher(key, chCfg, st, handler, httpClient, onAlert, logger)
	}
	return m
}

// Start 启动所有启用链的后台监听协程。
func (m *Manager) Start(ctx context.Context) {
	for _, w := range m.watchers {
		watcher := w
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			watcher.RunLoop(ctx)
		}()
	}
}

// Wait 等待所有链监听协程优雅退出。
func (m *Manager) Wait() {
	m.wg.Wait()
}

// Watcher 获取指定链的监听器实例（供自助 TxHash 核销和手工触发扫描使用）。
func (m *Manager) Watcher(chainName string) (*ChainWatcher, error) {
	key := strings.ToLower(strings.TrimSpace(chainName))
	w, ok := m.watchers[key]
	if !ok {
		return nil, fmt.Errorf("未启用或不支持的链: %s", chainName)
	}
	return w, nil
}

// ChainHealthSummary 汇总单条链的监听状态与三层 RPC 池健康度。
type ChainHealthSummary struct {
	Chain       string            `json:"chain"`
	LastSummary WatcherRunSummary `json:"last_summary"`
	Providers   []ProviderStats   `json:"providers"`
}

// HealthReport 导出全链健康状态报告（供 /health /metrics 与 TG /rpc 指令使用）。
func (m *Manager) HealthReport() []ChainHealthSummary {
	keys := make([]string, 0, len(m.watchers))
	for k := range m.watchers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]ChainHealthSummary, 0, len(keys))
	for _, k := range keys {
		w := m.watchers[k]
		out = append(out, ChainHealthSummary{
			Chain:       k,
			LastSummary: w.LastSummary(),
			Providers:   w.PoolStats(),
		})
	}
	return out
}
