package chain

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/config"
)

// TestLivePublicRPCMulticallAndTronJSONRPC 仅在 UWATCH_LIVE_RPC_TEST=1 时执行，用于只读验证真实主网公共 RPC 兼容性。
func TestLivePublicRPCMulticallAndTronJSONRPC(t *testing.T) {
	if os.Getenv("UWATCH_LIVE_RPC_TEST") != "1" {
		t.Skip("设置 UWATCH_LIVE_RPC_TEST=1 可开启真实主网公共 RPC 只读联调")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	chains := config.BuiltinChains()

	// 1. BSC 主网实测：用 1 次 Multicall3.aggregate3 同时查 2 个地址的 BEP20 USDT (18 decimals) 余额
	bscCfg := chains["bsc"]
	bscPool := NewRPCPool("bsc", "balance", bscCfg.BalanceRPCs, false, nil, nil)
	usdtBSC := bscCfg.Tokens["USDT"].ContractHex
	// 查询两个公开知名地址（Binance Hot Wallet 8 & Zero Address）的 BEP20 USDT 余额
	qBSC := []BalanceQuery{
		{Key: "USDT:binance", ContractHex: usdtBSC, AddressHex: "0xf977814e90da44bfa03b6295a0616a897441acec"},
		{Key: "USDT:zero", ContractHex: usdtBSC, AddressHex: "0x000000000000000000000000000000000000dead"},
	}
	bals, err := FetchBalancesBatch(ctx, bscPool, bscCfg.Multicall3, qBSC)
	if err != nil {
		t.Fatalf("BSC 真实主网 Multicall3.aggregate3 失败: %v", err)
	}
	t.Logf("BSC 实网 Multicall3 一次查询 2 地址成功: binance_raw=%s dead_raw=%s", bals["USDT:binance"], bals["USDT:zero"])

	// 2. TRON 主网实测：通过内置免费 /jsonrpc 节点池获取最新区块高度 + 小跨度 3 块定向 eth_getLogs
	tronCfg := chains["tron"]
	tronPool := NewRPCPool("tron", "log", tronCfg.LogRPCs, true, nil, nil)
	rawBlk, err := tronPool.CallJSONRPC(ctx, "eth_blockNumber", []any{})
	if err != nil {
		t.Fatalf("TRON 真实主网 eth_blockNumber 失败: %v", err)
	}
	latestBlk, err := parseHexInt64JSON(rawBlk)
	if err != nil || latestBlk <= 0 {
		t.Fatalf("TRON 最新区块高度解析失败: raw=%s err=%v", string(rawBlk), err)
	}
	topicZero, _ := addrutil.EncodeTopicAddress("0x000000000000000000000000000000000000dead")
	logs, err := callEthGetLogsSingle(ctx, tronPool, tronCfg.Tokens["USDT"].ContractHex, topicZero, latestBlk-2, latestBlk)
	if err != nil {
		t.Fatalf("TRON 真实主网 /jsonrpc eth_getLogs 失败 (block=%d): %v", latestBlk, err)
	}
	t.Logf("TRON 实网 /jsonrpc 验证成功: latest_block=%d (3块定向 eth_getLogs 返回 %d 条, 节点健康=%+v)", latestBlk, len(logs), tronPool.Stats()[0].Name)
	_ = fmt.Sprintf("ok")
}
