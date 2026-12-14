package chain

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/store"
)

// TransferHandler 由上层业务对账器注入，用于处理扫描器捕获的真实链上转入事件。
type TransferHandler func(ctx context.Context, chainName string, latestBlock int64, transfers []ObservedTransfer) error

// WatcherRunSummary 描述一次轮询周期的执行结果，便于可观测性与单测断言。
type WatcherRunSummary struct {
	Chain            string `json:"chain"`
	WatchableOrders  int    `json:"watchable_orders"`
	ActiveAddresses  int    `json:"active_addresses"`
	SkippedLogs      bool   `json:"skipped_logs"`
	UsedFallback     bool   `json:"used_fallback"`
	ChangedAddresses int    `json:"changed_addresses"`
	TransfersFound   int    `json:"transfers_found"`
	LatestBlock      int64  `json:"latest_block"`
	Reason           string `json:"reason"`
}

// ChainWatcher 是单条链的全局单例按需监听器（汇总所有平台的活跃收款地址统一扫描）。
type ChainWatcher struct {
	chainName   string
	cfg         *config.ChainConfig
	store       *store.Store
	handler     TransferHandler
	logger      *slog.Logger

	balancePool  *RPCPool
	logPool      *RPCPool
	wideLogPool  *RPCPool
	tronFullPool *RPCPool

	mu               sync.Mutex
	lastBalances     map[string]*big.Int // key = TOKEN:canonical_hex
	seenOrderIDs     map[string]struct{}
	lastScannedBlock int64
	lastLogScanAt    time.Time
	lastSummary      WatcherRunSummary
	blockTSCache     map[int64]int64
}

// NewChainWatcher 构造单链监听器。
func NewChainWatcher(
	chainName string,
	cfg *config.ChainConfig,
	st *store.Store,
	handler TransferHandler,
	httpClient *http.Client,
	onAlert RateLimitAlertFunc,
	logger *slog.Logger,
) *ChainWatcher {
	if logger == nil {
		logger = slog.Default()
	}
	return &ChainWatcher{
		chainName:    strings.ToLower(strings.TrimSpace(chainName)),
		cfg:          cfg,
		store:        st,
		handler:      handler,
		logger:       logger,
		balancePool:  NewRPCPool(chainName, "balance", cfg.BalanceRPCs, false, httpClient, onAlert),
		logPool:      NewRPCPool(chainName, "log", cfg.LogRPCs, true, httpClient, onAlert),
		wideLogPool:  NewRPCPool(chainName, "wide_log", cfg.WideLogRPCs, true, httpClient, onAlert),
		tronFullPool: NewRPCPool(chainName, "tron_fullnode", cfg.TronFullNodeRPCs, false, httpClient, onAlert),
		lastBalances: make(map[string]*big.Int),
		seenOrderIDs: make(map[string]struct{}),
		blockTSCache: make(map[int64]int64),
	}
}

// RunLoop 启动后台监听循环，直到 ctx 取消。
func (w *ChainWatcher) RunLoop(ctx context.Context) {
	interval := time.Duration(w.cfg.PollIntervalSec) * time.Second
	if interval < 2*time.Second {
		interval = 2 * time.Second
	}
	w.logger.Info("链上按需监听器已启动",
		"chain", w.chainName,
		"poll_interval", interval.String(),
		"fallback_log_sec", w.cfg.FallbackLogSec,
		"balance_nodes", w.balancePool.Size(),
		"log_nodes", w.logPool.Size(),
	)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// 启动后先执行一次检查（无单时直接 0 请求返回）
	if _, err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
		w.logger.Warn("链上监听轮询异常", "chain", w.chainName, "error", err)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
				w.logger.Warn("链上监听轮询异常", "chain", w.chainName, "error", err)
			}
		}
	}
}

// RunOnce 执行单轮核心省量监听流程（可被后台循环或测试直接驱动）。
func (w *ChainWatcher) RunOnce(ctx context.Context) (WatcherRunSummary, error) {
	now := time.Now()
	nowUnix := now.Unix()

	// 1. 清理超时 pending 订单，查询全部需要监听的订单（pending / confirming / 宽限期内 expired）
	_, _ = w.store.ExpireOverdueOrders(ctx, nowUnix)
	orders, err := w.store.ListWatchableOrders(ctx, w.chainName, nowUnix)
	if err != nil {
		return WatcherRunSummary{Chain: w.chainName, Reason: "db_error"}, err
	}

	// 2. 零空转铁律：无活跃/宽限期订单时直接休眠，0 RPC 请求！
	if len(orders) == 0 {
		w.resetIdle()
		sum := WatcherRunSummary{Chain: w.chainName, SkippedLogs: true, Reason: "idle_zero_rpc"}
		w.setLastSummary(sum)
		return sum, nil
	}

	// 3. 合并去重所有平台当前活跃的 (token, canonical_hex) 监听目标
	type tokenTargets struct {
		token     config.TokenConfig
		addrs     []string
		addrSet   map[string]struct{}
	}
	byToken := make(map[string]*tokenTargets)
	allAddrSet := make(map[string]struct{})
	currentOrderIDs := make(map[string]struct{}, len(orders))
	earliestCreated := nowUnix

	for _, o := range orders {
		currentOrderIDs[o.OrderID] = struct{}{}
		if o.CreatedAt > 0 && o.CreatedAt < earliestCreated {
			earliestCreated = o.CreatedAt
		}
		tok, ok := w.cfg.Tokens[strings.ToUpper(o.Token)]
		if !ok || tok.ContractHex == "" {
			continue
		}
		tt, exists := byToken[tok.Symbol]
		if !exists {
			tt = &tokenTargets{token: tok, addrSet: make(map[string]struct{})}
			byToken[tok.Symbol] = tt
		}
		hexAddr := strings.ToLower(o.CanonicalHex)
		if _, seen := tt.addrSet[hexAddr]; !seen {
			tt.addrSet[hexAddr] = struct{}{}
			tt.addrs = append(tt.addrs, hexAddr)
		}
		allAddrSet[hexAddr] = struct{}{}
	}

	var queries []BalanceQuery
	for sym, tt := range byToken {
		sort.Strings(tt.addrs)
		for _, addr := range tt.addrs {
			queries = append(queries, BalanceQuery{
				Key:         sym + ":" + addr,
				ContractHex: tt.token.ContractHex,
				AddressHex:  addr,
			})
		}
	}
	if len(queries) == 0 {
		sum := WatcherRunSummary{Chain: w.chainName, WatchableOrders: len(orders), SkippedLogs: true, Reason: "no_valid_tokens"}
		w.setLastSummary(sum)
		return sum, nil
	}

	// 4. 批量 balanceOf 预检（EVM 走 1 次 Multicall3 / TRON 走免费节点 Batch 或直接切 O(1) eth_getLogs）
	changedByToken := make(map[string][]string)
	hasUnseenOrder := w.hasUnseenOrders(currentOrderIDs)
	fallbackDue := w.isFallbackDue(now)
	firstScan := false
	precheckOK := false

	// 对于 TRON 如果同时活跃地址较多 (> 5)，免费 jsonrpc 直接发 1 次 eth_getLogs 比逐个 balanceOf 更省，跳过预检直查日志
	skipPrecheck := w.cfg.Type == "tron" && len(queries) > 5
	if !skipPrecheck && w.balancePool.Size() > 0 {
		balances, bErr := FetchBalancesBatch(ctx, w.balancePool, w.cfg.Multicall3, queries)
		if bErr == nil {
			precheckOK = true
			w.mu.Lock()
			for _, q := range queries {
				curBal := balances[q.Key]
				if curBal == nil {
					continue
				}
				prevBal, existed := w.lastBalances[q.Key]
				if !existed {
					firstScan = true
				} else if prevBal.Cmp(curBal) != 0 {
					parts := strings.SplitN(q.Key, ":", 2)
					changedByToken[parts[0]] = append(changedByToken[parts[0]], parts[1])
				}
				w.lastBalances[q.Key] = new(big.Int).Set(curBal)
			}
			// 清理已不再活跃的地址余额缓存，避免内存增长
			activeKeys := make(map[string]struct{}, len(queries))
			for _, q := range queries {
				activeKeys[q.Key] = struct{}{}
			}
			for k := range w.lastBalances {
				if _, ok := activeKeys[k]; !ok {
					delete(w.lastBalances, k)
				}
			}
			for oid := range currentOrderIDs {
				w.seenOrderIDs[oid] = struct{}{}
			}
			w.mu.Unlock()
		} else {
			w.logger.Debug("balanceOf 预检失败，降级执行定向日志扫描", "chain", w.chainName, "error", bErr)
		}
	}

	changedAddrCount := 0
	for _, list := range changedByToken {
		changedAddrCount += len(list)
	}

	// 检查是否有 confirming 订单需要刷新最新区块高度以推进确认数
	hasConfirming := false
	for _, o := range orders {
		if o.Status == model.OrderStatusConfirming {
			hasConfirming = true
			break
		}
	}

	// 99% 轮询周期：预检成功 + 余额未变动 + 无新单首扫 + 未到 90s 兜底 + 无 confirming 订单 -> 0 次 eth_getLogs！
	if precheckOK && changedAddrCount == 0 && !fallbackDue && !(firstScan && hasUnseenOrder) && !hasConfirming {
		sum := WatcherRunSummary{
			Chain:           w.chainName,
			WatchableOrders: len(orders),
			ActiveAddresses: len(allAddrSet),
			SkippedLogs:     true,
			Reason:          "balance_unchanged",
		}
		w.setLastSummary(sum)
		return sum, nil
	}

	// 5. 获取最新区块高度（如果仅有 confirming 订单且余额未变，仅推进确认数即可）
	latestBlock, usedFallback, err := w.fetchLatestBlock(ctx)
	if err != nil {
		return WatcherRunSummary{Chain: w.chainName, WatchableOrders: len(orders), Reason: "latest_block_error"}, err
	}

	// 计算本次扫描区块起点（优先内存游标 -> SQLite 持久化游标 -> 按最早在途订单时间估算）
	fromBlock := w.computeFromBlock(ctx, latestBlock, earliestCreated, nowUnix)

	// 决定本轮需要拉取日志的目标地址：
	// 若是因为余额变化触发（非 90s 全量兜底、非首次扫描），只查余额发生变化的精准地址子集！
	needAllAddrs := !precheckOK || fallbackDue || firstScan || hasUnseenOrder || skipPrecheck

	var transfers []ObservedTransfer
	if !usedFallback {
		for sym, tt := range byToken {
			targetAddrs := tt.addrs
			if !needAllAddrs {
				targetAddrs = changedByToken[sym]
			}
			if len(targetAddrs) == 0 {
				continue
			}
			tfs, logErr := w.fetchLogsForToken(ctx, tt.token, targetAddrs, fromBlock, latestBlock)
			if logErr != nil {
				// TRON 节点禁用或限流 /jsonrpc 时，自动降级为 FullNode 整块回执扫描（依然 O(1)）
				if w.cfg.Type == "tron" && w.tronFullPool.Size() > 0 {
					w.logger.Warn("TRON eth_getLogs 异常，自动降级 FullNode 整块回执扫描", "error", logErr)
					usedFallback = true
					break
				}
				return WatcherRunSummary{Chain: w.chainName, WatchableOrders: len(orders), LatestBlock: latestBlock, Reason: "get_logs_error"}, logErr
			}
			transfers = append(transfers, tfs...)
		}
	}

	if usedFallback && w.cfg.Type == "tron" && w.tronFullPool.Size() > 0 {
		tokensByContract := make(map[string]config.TokenConfig, len(byToken))
		for _, tt := range byToken {
			tokensByContract[tt.token.ContractHex] = tt.token
		}
		tfs, fbErr := FetchTronTransfersByBlockFallback(ctx, w.tronFullPool, fromBlock, latestBlock, latestBlock, tokensByContract, allAddrSet)
		if fbErr != nil {
			return WatcherRunSummary{Chain: w.chainName, WatchableOrders: len(orders), LatestBlock: latestBlock, UsedFallback: true, Reason: "tron_fallback_error"}, fbErr
		}
		transfers = tfs
	}

	// 更新断点续扫游标
	w.mu.Lock()
	w.lastScannedBlock = latestBlock
	w.lastLogScanAt = now
	for oid := range currentOrderIDs {
		w.seenOrderIDs[oid] = struct{}{}
	}
	w.mu.Unlock()
	_ = w.store.SetBlockCursor(ctx, w.chainName, latestBlock)

	// 6. 将捕获的真实转入流水与最新块高交付业务对账器（哪怕 transfers 为空也会推进 confirming 确认数）
	if w.handler != nil && (len(transfers) > 0 || hasConfirming) {
		if err := w.handler(ctx, w.chainName, latestBlock, transfers); err != nil {
			return WatcherRunSummary{Chain: w.chainName, WatchableOrders: len(orders), LatestBlock: latestBlock, TransfersFound: len(transfers), Reason: "handler_error"}, err
		}
	}

	reason := "log_scan"
	if changedAddrCount > 0 {
		reason = "balance_changed"
	} else if fallbackDue {
		reason = "fallback_interval"
	} else if firstScan || hasUnseenOrder {
		reason = "first_or_new_order"
	}
	sum := WatcherRunSummary{
		Chain:            w.chainName,
		WatchableOrders:  len(orders),
		ActiveAddresses:  len(allAddrSet),
		SkippedLogs:      false,
		UsedFallback:     usedFallback,
		ChangedAddresses: changedAddrCount,
		TransfersFound:   len(transfers),
		LatestBlock:      latestBlock,
		Reason:           reason,
	}
	w.setLastSummary(sum)
	return sum, nil
}

// PoolStats 返回本链三层 RPC 节点池的实时健康快照。
func (w *ChainWatcher) PoolStats() []ProviderStats {
	var all []ProviderStats
	all = append(all, w.balancePool.Stats()...)
	all = append(all, w.logPool.Stats()...)
	all = append(all, w.wideLogPool.Stats()...)
	if w.tronFullPool.Size() > 0 {
		all = append(all, w.tronFullPool.Stats()...)
	}
	return all
}

// LastSummary 返回最近一轮监听的统计快照。
func (w *ChainWatcher) LastSummary() WatcherRunSummary {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastSummary
}

func (w *ChainWatcher) setLastSummary(s WatcherRunSummary) {
	w.mu.Lock()
	w.lastSummary = s
	w.mu.Unlock()
}

func (w *ChainWatcher) resetIdle() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.lastBalances)
	clear(w.seenOrderIDs)
	w.lastScannedBlock = 0
	w.lastLogScanAt = time.Time{}
}

func (w *ChainWatcher) hasUnseenOrders(current map[string]struct{}) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id := range current {
		if _, ok := w.seenOrderIDs[id]; !ok {
			return true
		}
	}
	return false
}

func (w *ChainWatcher) isFallbackDue(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lastLogScanAt.IsZero() {
		return false
	}
	return now.Sub(w.lastLogScanAt) >= time.Duration(w.cfg.FallbackLogSec)*time.Second
}

func (w *ChainWatcher) fetchLatestBlock(ctx context.Context) (int64, bool, error) {
	pool := w.balancePool
	if pool.Size() == 0 {
		pool = w.logPool
	}
	if pool.Size() > 0 {
		raw, err := pool.CallJSONRPC(ctx, "eth_blockNumber", []any{})
		if err == nil {
			v, perr := parseHexInt64JSON(raw)
			if perr == nil && v > 0 {
				return v, false, nil
			}
		}
	}
	// TRON 降级用 FullNode getnowblock
	if w.cfg.Type == "tron" && w.tronFullPool.Size() > 0 {
		v, err := FetchTronNowBlock(ctx, w.tronFullPool)
		if err == nil && v > 0 {
			return v, true, nil
		}
		return 0, true, err
	}
	return 0, false, fmt.Errorf("[%s] 无法获取最新区块高度", w.chainName)
}

func (w *ChainWatcher) computeFromBlock(ctx context.Context, latestBlock, earliestOrderTS, nowUnix int64) int64 {
	w.mu.Lock()
	memCursor := w.lastScannedBlock
	w.mu.Unlock()

	if memCursor > 0 {
		// 回退 2 个块做重叠缓冲，依靠 chain_transfers(chain, tx_hash, log_index) 幂等去重防边缘遗漏
		from := memCursor - 2
		if from < 1 {
			from = 1
		}
		if from > latestBlock {
			return latestBlock
		}
		return from
	}

	// 尝试读取持久化的断点游标（进程重启无缝续扫），但最多回溯不超过 1500 块避免空扫太久
	if persisted, err := w.store.GetBlockCursor(ctx, w.chainName); err == nil && persisted > 0 && persisted <= latestBlock {
		if latestBlock-persisted <= 1500 {
			from := persisted - 2
			if from < 1 {
				from = 1
			}
			return from
		}
	}

	// 按最早在途订单的存活时间估算需要回溯的区块数
	ageSec := nowUnix - earliestOrderTS + 30
	if ageSec < 30 {
		ageSec = 30
	}
	estBlocks := (ageSec * 1000) / w.cfg.BlockTimeMS
	if estBlocks < 15 {
		estBlocks = 15
	}
	if estBlocks > 1200 {
		estBlocks = 1200
	}
	from := latestBlock - estBlocks
	if from < 1 {
		from = 1
	}
	return from
}

type rawEthLog struct {
	Address          string   `json:"address"`
	Topics           []string `json:"topics"`
	Data             string   `json:"data"`
	BlockNumber      string   `json:"blockNumber"`
	TransactionHash  string   `json:"transactionHash"`
	LogIndex         string   `json:"logIndex"`
	Removed          bool     `json:"removed"`
}

func (w *ChainWatcher) fetchLogsForToken(
	ctx context.Context,
	tok config.TokenConfig,
	targetAddrs []string,
	fromBlock, toBlock int64,
) ([]ObservedTransfer, error) {
	if fromBlock > toBlock || len(targetAddrs) == 0 {
		return nil, nil
	}

	// 构造 topics[2]：单地址传字符串兼容性最佳，多地址传 OR 数组实现 O(1) 批量过滤
	topics2List := make([]string, 0, len(targetAddrs))
	addrSet := make(map[string]struct{}, len(targetAddrs))
	for _, a := range targetAddrs {
		norm := strings.ToLower(strings.TrimSpace(a))
		topic, err := addrutil.EncodeTopicAddress(norm)
		if err != nil {
			continue
		}
		topics2List = append(topics2List, topic)
		addrSet[norm] = struct{}{}
	}
	if len(topics2List) == 0 {
		return nil, nil
	}

	var topic2Param any = topics2List
	if len(topics2List) == 1 {
		topic2Param = topics2List[0]
	}

	rawLogs, err := w.queryEthGetLogsSmart(ctx, tok.ContractHex, topic2Param, fromBlock, toBlock)
	if err != nil && len(topics2List) > 1 {
		// 极少数免费节点不支持 topics[2] 数组时，自动退化为逐地址查询该小区间
		var merged []rawEthLog
		for _, singleTopic := range topics2List {
			sub, subErr := w.queryEthGetLogsSmart(ctx, tok.ContractHex, singleTopic, fromBlock, toBlock)
			if subErr != nil {
				return nil, subErr
			}
			merged = append(merged, sub...)
		}
		rawLogs = merged
	} else if err != nil {
		return nil, err
	}

	var out []ObservedTransfer
	for _, item := range rawLogs {
		if item.Removed {
			continue
		}
		// 严校验白名单合约地址
		contractNorm, err := addrutil.NormalizeHex20(item.Address)
		if err != nil || contractNorm != tok.ContractHex {
			continue
		}
		if len(item.Topics) < 3 {
			continue
		}
		if strings.ToLower(strings.TrimSpace(item.Topics[0])) != ERC20TransferTopic {
			continue
		}
		toHex := addrutil.DecodeTopicAddress(item.Topics[2])
		if _, ok := addrSet[toHex]; !ok {
			continue
		}
		fromHex := addrutil.DecodeTopicAddress(item.Topics[1])
		txHash := strings.ToLower(strings.TrimSpace(item.TransactionHash))
		if txHash == "" {
			continue
		}

		valClean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(item.Data)), "0x")
		if valClean == "" {
			continue
		}
		valBig, ok := new(big.Int).SetString(valClean, 16)
		if !ok || valBig.Sign() <= 0 {
			continue
		}
		amtMicro, err := model.RawBigIntToMicro(valBig, tok.Decimals)
		if err != nil || amtMicro <= 0 {
			continue
		}

		blkNum := parseHexInt64Str(item.BlockNumber)
		logIdx := parseHexInt64Str(item.LogIndex)
		blkTS := w.resolveBlockTimestamp(ctx, blkNum)
		confs := toBlock - blkNum + 1
		if confs < 1 {
			confs = 1
		}

		out = append(out, ObservedTransfer{
			Chain:          w.chainName,
			Token:          tok.Symbol,
			ContractHex:    tok.ContractHex,
			TxHash:         txHash,
			LogIndex:       logIdx,
			BlockNumber:    blkNum,
			BlockTimestamp: blkTS,
			FromHex:        fromHex,
			ToHex:          toHex,
			AmountMicro:    amtMicro,
			Confirmations:  confs,
		})
	}
	return out, nil
}

// queryEthGetLogsSmart 按区块跨度智能选择 log_pool（小跨度）或 wide_log_pool（大跨度），失败自动缩小分片回落。
func (w *ChainWatcher) queryEthGetLogsSmart(
	ctx context.Context,
	contractHex string,
	topic2Param any,
	fromBlock, toBlock int64,
) ([]rawEthLog, error) {
	span := toBlock - fromBlock + 1
	smallSpan := w.logPool.MaxBlockRangeHint()
	if smallSpan <= 0 {
		smallSpan = 10
	}

	// 小跨度：直接走 log_pool（免费优先 -> 付费兜底）
	if span <= smallSpan {
		return callEthGetLogsSingle(ctx, w.logPool, contractHex, topic2Param, fromBlock, toBlock)
	}

	// 大跨度：优先走 wide_log_pool（如 NodeReal 1000 块 / PublicNode 500 块）按节点跨度切片
	if w.wideLogPool.Size() > 0 {
		wideSpan := w.wideLogPool.MaxBlockRangeHint()
		if wideSpan < smallSpan {
			wideSpan = smallSpan
		}
		var all []rawEthLog
		var wideErr error
		for cursor := fromBlock; cursor <= toBlock; cursor += wideSpan {
			end := cursor + wideSpan - 1
			if end > toBlock {
				end = toBlock
			}
			chunk, err := callEthGetLogsSingle(ctx, w.wideLogPool, contractHex, topic2Param, cursor, end)
			if err != nil {
				wideErr = err
				break
			}
			all = append(all, chunk...)
		}
		if wideErr == nil {
			return all, nil
		}
	}

	// 大跨度节点波动时：自动降级为最近最多 5 * smallSpan 块，按 smallSpan 分片走 log_pool 兜底
	maxFallbackBlocks := smallSpan * 5
	start := fromBlock
	if toBlock-start+1 > maxFallbackBlocks {
		start = toBlock - maxFallbackBlocks + 1
	}
	var fallbackLogs []rawEthLog
	for cursor := start; cursor <= toBlock; cursor += smallSpan {
		end := cursor + smallSpan - 1
		if end > toBlock {
			end = toBlock
		}
		chunk, err := callEthGetLogsSingle(ctx, w.logPool, contractHex, topic2Param, cursor, end)
		if err != nil {
			return nil, err
		}
		fallbackLogs = append(fallbackLogs, chunk...)
	}
	return fallbackLogs, nil
}

func callEthGetLogsSingle(
	ctx context.Context,
	pool *RPCPool,
	contractHex string,
	topic2Param any,
	fromBlock, toBlock int64,
) ([]rawEthLog, error) {
	filter := map[string]any{
		"fromBlock": fmt.Sprintf("0x%x", fromBlock),
		"toBlock":   fmt.Sprintf("0x%x", toBlock),
		"address":   contractHex,
		"topics":    []any{ERC20TransferTopic, nil, topic2Param},
	}
	raw, err := pool.CallJSONRPC(ctx, "eth_getLogs", []any{filter})
	if err != nil {
		return nil, err
	}
	var logs []rawEthLog
	if err := json.Unmarshal(raw, &logs); err != nil {
		return nil, fmt.Errorf("解析 eth_getLogs 结果失败: %w", err)
	}
	return logs, nil
}

func (w *ChainWatcher) resolveBlockTimestamp(ctx context.Context, blockNum int64) int64 {
	if blockNum <= 0 {
		return 0
	}
	w.mu.Lock()
	if ts, ok := w.blockTSCache[blockNum]; ok {
		w.mu.Unlock()
		return ts
	}
	w.mu.Unlock()

	pool := w.balancePool
	if pool.Size() == 0 {
		pool = w.logPool
	}
	if pool.Size() == 0 {
		return 0
	}
	raw, err := pool.CallJSONRPC(ctx, "eth_getBlockByNumber", []any{fmt.Sprintf("0x%x", blockNum), false})
	if err != nil {
		return 0
	}
	var blk struct {
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &blk); err != nil {
		return 0
	}
	ts := parseHexInt64Str(blk.Timestamp)
	if ts > 0 {
		w.mu.Lock()
		if len(w.blockTSCache) > 512 {
			clear(w.blockTSCache)
		}
		w.blockTSCache[blockNum] = ts
		w.mu.Unlock()
	}
	return ts
}

func parseHexInt64JSON(raw json.RawMessage) (int64, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return 0, err
	}
	v := parseHexInt64Str(s)
	if v == 0 && strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "0x") != "0" {
		return 0, fmt.Errorf("非法 hex 整数: %s", s)
	}
	return v, nil
}

func parseHexInt64Str(s string) int64 {
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "0x")
	if clean == "" {
		return 0
	}
	v, err := strconv.ParseInt(clean, 16, 64)
	if err != nil {
		return 0
	}
	return v
}
