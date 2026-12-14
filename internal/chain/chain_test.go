package chain

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/store"
)

// encodeMockMulticall3Result 构造标准 Solidity ABI 的 Multicall3.aggregate3 返回值。
func encodeMockMulticall3Result(values []*big.Int) string {
	n := len(values)
	// 每个 Result(bool, bytes) 固定 4 words = 128 bytes:
	// word0: success = 1
	// word1: bytes offset = 0x40 (64)
	// word2: bytes len = 32
	// word3: uint256 value
	const elemSize = 128
	buf := make([]byte, 32+32+n*32+n*elemSize)
	writeUint64Word(buf[0:32], 32)
	writeUint64Word(buf[32:64], uint64(n))

	elemBase := 64
	tupleStart := elemBase + n*32
	for i, v := range values {
		writeUint64Word(buf[elemBase+i*32:elemBase+(i+1)*32], uint64(n*32+i*elemSize))
		t := buf[tupleStart+i*elemSize : tupleStart+(i+1)*elemSize]
		writeUint64Word(t[0:32], 1)
		writeUint64Word(t[32:64], 64)
		writeUint64Word(t[64:96], 32)
		b := v.Bytes()
		copy(t[128-len(b):128], b)
	}
	return "0x" + hex.EncodeToString(buf)
}

func TestMulticall3EncodeDecode(t *testing.T) {
	queries := []BalanceQuery{
		{Key: "USDT:0x1", ContractHex: "0x55d398326f99059ff775485246999027b3197955", AddressHex: "0x1111111111111111111111111111111111111111"},
		{Key: "USDT:0x2", ContractHex: "0x55d398326f99059ff775485246999027b3197955", AddressHex: "0x2222222222222222222222222222222222222222"},
		{Key: "USDT:0x3", ContractHex: "0x55d398326f99059ff775485246999027b3197955", AddressHex: "0x3333333333333333333333333333333333333333"},
	}
	encoded, err := EncodeMulticall3Aggregate3(queries)
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	if !strings.HasPrefix(encoded, "0x82ad56cb") {
		t.Fatalf("Multicall3 selector 错误: %s", encoded[:12])
	}

	wantVals := []*big.Int{
		big.NewInt(0),
		big.NewInt(123456789),
		new(big.Int).Mul(big.NewInt(50), new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)),
	}
	rawResp := encodeMockMulticall3Result(wantVals)
	gotVals, err := DecodeMulticall3Aggregate3(rawResp, 3)
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	for i := range wantVals {
		if gotVals[i].Cmp(wantVals[i]) != 0 {
			t.Fatalf("第 %d 项余额不符: got=%s want=%s", i, gotVals[i], wantVals[i])
		}
	}
}

func TestRPCPool429FailoverAndAlert(t *testing.T) {
	var n1Hits, n2Hits atomic.Int64
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n1Hits.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n2Hits.Add(1)
		if r.Header.Get("TRON-PRO-API-KEY") != "key-account-2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x1234"}`))
	}))
	defer srv2.Close()

	var alerted atomic.Int64
	pool := NewRPCPool("tron", "log", []config.RPCProviderConfig{
		{Name: "trongrid-acc-1", URL: srv1.URL, Headers: map[string]string{"TRON-PRO-API-KEY": "key-account-1"}, RPSLimit: 100, CooldownSeconds: 30},
		{Name: "trongrid-acc-2", URL: srv2.URL, Headers: map[string]string{"TRON-PRO-API-KEY": "key-account-2"}, RPSLimit: 100, CooldownSeconds: 30},
	}, true, srv1.Client(), func(chainName, poolName, providerName, reason string) {
		alerted.Add(1)
	})

	// 连续调用 3 次：第 1 次 acc-1 命中 429 自动熔断并切到 acc-2；后 2 次应直接走健康的 acc-2，不再骚扰 acc-1！
	for i := 0; i < 3; i++ {
		raw, err := pool.CallJSONRPC(context.Background(), "eth_blockNumber", []any{})
		if err != nil {
			t.Fatalf("第 %d 次调用失败: %v", i, err)
		}
		if string(raw) != `"0x1234"` {
			t.Fatalf("返回值错误: %s", string(raw))
		}
	}

	if n1Hits.Load() != 1 {
		t.Fatalf("期望 429 节点进入冷却后仅被请求 1 次，实际 %d 次", n1Hits.Load())
	}
	if n2Hits.Load() != 3 {
		t.Fatalf("期望备用节点承接全部 3 次请求，实际 %d 次", n2Hits.Load())
	}
	if alerted.Load() != 1 {
		t.Fatalf("期望触发 1 次 429 告警回调，实际 %d 次", alerted.Load())
	}
	stats := pool.Stats()
	if stats[0].Healthy || stats[0].Total429s != 1 || !stats[1].Healthy {
		t.Fatalf("节点健康快照不符合预期: %+v", stats)
	}
}

func TestWatcherZeroIdleAndMulticallTargetedLogs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer st.Close()

	_ = st.UpsertWalletGroup(ctx, model.WalletGroup{GroupID: "default", Name: "默认", Strategy: model.StrategyIdleFirst})
	_ = st.UpsertApp(ctx, model.App{AppID: "app1", Name: "App1", WalletGroupID: "default", Enabled: true})

	// 配置 3 个活跃 BSC 地址
	addrs := []string{
		"0x1111111111111111111111111111111111111111",
		"0x2222222222222222222222222222222222222222",
		"0x3333333333333333333333333333333333333333",
	}
	for _, a := range addrs {
		_, _ = st.UpsertWalletAddress(ctx, model.WalletAddress{
			GroupID: "default", Chain: "bsc", Address: a, CanonicalHex: a, Enabled: true,
		})
	}

	usdtContract := "0x55d398326f99059ff775485246999027b3197955"
	var mu sync.Mutex
	balances := []*big.Int{big.NewInt(0), big.NewInt(0), big.NewInt(0)}
	var totalRPCCalls, ethCallCount, getLogsCount atomic.Int64
	var lastGetLogsTopic2 any
	var returnTransferForAddr2 bool

	mockRPC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalRPCCalls.Add(1)
		var req jsonRPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)

		switch req.Method {
		case "eth_call":
			ethCallCount.Add(1)
			mu.Lock()
			res := encodeMockMulticall3Result(balances)
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":"%s"}`, res)
		case "eth_blockNumber":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x1000"}`))
		case "eth_getBlockByNumber":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"timestamp":"0x67000000"}}`))
		case "eth_getLogs":
			getLogsCount.Add(1)
			params, _ := req.Params.([]any)
			filter, _ := params[0].(map[string]any)
			topics, _ := filter["topics"].([]any)
			mu.Lock()
			if len(topics) >= 3 {
				lastGetLogsTopic2 = topics[2]
			}
			sendLog := returnTransferForAddr2
			mu.Unlock()
			if sendLog {
				// 10 USDT (18 decimals) = 0x8ac7230489e80000
				toTopic, _ := addrutil.EncodeTopicAddress(addrs[1])
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":[{"address":"%s","topics":["%s","0x000000000000000000000000aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","%s"],"data":"0x0000000000000000000000000000000000000000000000008ac7230489e80000","blockNumber":"0x1000","transactionHash":"0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","logIndex":"0x2"}]}`,
					usdtContract, ERC20TransferTopic, toTopic)
			} else {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":[]}`))
			}
		}
	}))
	defer mockRPC.Close()

	chCfg := &config.ChainConfig{
		Enabled:         true,
		Type:            "evm",
		Multicall3:      config.Multicall3Address,
		BlockTimeMS:     750,
		PollIntervalSec: 5,
		FallbackLogSec:  90,
		RequiredConfs:   1,
		Tokens: map[string]config.TokenConfig{
			"USDT": {Symbol: "USDT", Contract: usdtContract, ContractHex: usdtContract, Decimals: 18},
		},
		BalanceRPCs: []config.RPCProviderConfig{{Name: "mock", URL: mockRPC.URL, RPSLimit: 100, MaxBlockRange: 20}},
		LogRPCs:     []config.RPCProviderConfig{{Name: "mock", URL: mockRPC.URL, RPSLimit: 100, MaxBlockRange: 20}},
		WideLogRPCs: []config.RPCProviderConfig{{Name: "mock", URL: mockRPC.URL, RPSLimit: 100, MaxBlockRange: 500}},
	}

	var captured []ObservedTransfer
	watcher := NewChainWatcher("bsc", chCfg, st, func(ctx context.Context, chainName string, latestBlock int64, tfs []ObservedTransfer) error {
		captured = append(captured, tfs...)
		return nil
	}, mockRPC.Client(), nil, nil)

	// 1. 零空转验收：无订单时跑 3 轮，RPC 调用次数必须严格为 0！
	for i := 0; i < 3; i++ {
		sum, err := watcher.RunOnce(ctx)
		if err != nil || sum.Reason != "idle_zero_rpc" {
			t.Fatalf("无单期望 idle_zero_rpc, got=%+v err=%v", sum, err)
		}
	}
	if totalRPCCalls.Load() != 0 {
		t.Fatalf("无订单时发起了 %d 次 RPC 请求，违反零空转原则！", totalRPCCalls.Load())
	}

	// 2. 下 3 笔订单覆盖全部 3 个地址
	for i := 0; i < 3; i++ {
		_, _, err := st.AllocateAndCreateOrder(ctx, store.CreateOrderParams{
			AppID: "app1", MerchantOrderID: fmt.Sprintf("m_%d", i),
			Chain: "bsc", Token: "USDT", BaseAmountMicro: 10 * model.AmountScale,
		})
		if err != nil {
			t.Fatalf("下单失败: %v", err)
		}
	}

	// 第 1 轮首扫（记录 Multicall3 余额基线 + 1 次初始日志）
	if _, err := watcher.RunOnce(ctx); err != nil {
		t.Fatalf("首扫失败: %v", err)
	}
	logsAfterFirst := getLogsCount.Load()

	// 接下来连续 5 轮余额未变动：应只跑 1 次 Multicall3 eth_call，eth_getLogs 增量严格为 0！
	for i := 0; i < 5; i++ {
		sum, err := watcher.RunOnce(ctx)
		if err != nil || !sum.SkippedLogs || sum.Reason != "balance_unchanged" {
			t.Fatalf("余额未变应跳过 eth_getLogs, got=%+v err=%v", sum, err)
		}
	}
	if getLogsCount.Load() != logsAfterFirst {
		t.Fatalf("余额未变时多发了 eth_getLogs: before=%d after=%d", logsAfterFirst, getLogsCount.Load())
	}

	// 3. 模拟仅第 2 个地址余额增加 10 USDT：应立即只针对第 2 个地址精准发 1 次 eth_getLogs！
	mu.Lock()
	balances[1], _ = new(big.Int).SetString("10000000000000000000", 10)
	returnTransferForAddr2 = true
	mu.Unlock()

	sum, err := watcher.RunOnce(ctx)
	if err != nil || sum.SkippedLogs || sum.ChangedAddresses != 1 || sum.TransfersFound != 1 {
		t.Fatalf("余额变动精准定位失败: sum=%+v err=%v", sum, err)
	}
	wantTopic2, _ := addrutil.EncodeTopicAddress(addrs[1])
	if lastGetLogsTopic2 != wantTopic2 {
		t.Fatalf("应仅针对余额变化的第 2 个地址查日志，实际 topics[2]=%#v", lastGetLogsTopic2)
	}
	if len(captured) != 1 || captured[0].AmountMicro != 10*model.AmountScale || captured[0].ToHex != addrs[1] {
		t.Fatalf("捕获的转入事件异常: %+v", captured)
	}
}

func TestTronFallbackBlocksFakeOutOfEnergyDeposit(t *testing.T) {
	usdtHex := "a614f803b6fd780986a42c78ec9c7f77e6ded13c"
	targetHex := "0x1111111111111111111111111111111111111111"
	topicTransferNo0x := strings.TrimPrefix(ERC20TransferTopic, "0x")
	topicToNo0x := "0000000000000000000000001111111111111111111111111111111111111111"

	// 同一个区块里同时放 1 笔 OUT_OF_ENERGY 假充值（100U）和 1 笔 SUCCESS 真充值（10U）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `[
			{
				"id": "fake_tx_out_of_energy",
				"blockNumber": 100,
				"blockTimeStamp": 1730000000000,
				"receipt": {"result": "OUT_OF_ENERGY"},
				"log": [{
					"address": "%s",
					"topics": ["%s", "0000000000000000000000002222222222222222222222222222222222222222", "%s"],
					"data": "0000000000000000000000000000000000000000000000000000000005f5e100"
				}]
			},
			{
				"id": "real_tx_success",
				"blockNumber": 100,
				"blockTimeStamp": 1730000000000,
				"receipt": {"result": "SUCCESS"},
				"log": [{
					"address": "%s",
					"topics": ["%s", "0000000000000000000000002222222222222222222222222222222222222222", "%s"],
					"data": "0000000000000000000000000000000000000000000000000000000000989680"
				}]
			}
		]`, usdtHex, topicTransferNo0x, topicToNo0x, usdtHex, topicTransferNo0x, topicToNo0x)
	}))
	defer srv.Close()

	pool := NewRPCPool("tron", "tron_fullnode", []config.RPCProviderConfig{{Name: "mock", URL: srv.URL, RPSLimit: 100}}, false, srv.Client(), nil)
	tokens := map[string]config.TokenConfig{
		"0x" + usdtHex: {Symbol: "USDT", ContractHex: "0x" + usdtHex, Decimals: 6},
	}
	targetSet := map[string]struct{}{targetHex: {}}

	tfs, err := FetchTronTransfersByBlockFallback(context.Background(), pool, 100, 100, 105, tokens, targetSet)
	if err != nil {
		t.Fatalf("降级扫描失败: %v", err)
	}
	if len(tfs) != 1 {
		t.Fatalf("期望严格拦截 OUT_OF_ENERGY 假充值只保留 1 条真转账，实际 %d 条: %+v", len(tfs), tfs)
	}
	if tfs[0].TxHash != "real_tx_success" || tfs[0].AmountMicro != 10_000_000 {
		t.Fatalf("捕获结果异常: %+v", tfs[0])
	}
}
