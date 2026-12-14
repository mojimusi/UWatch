package chain

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strings"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
)

var (
	evmTxHashRe  = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)
	tronTxHashRe = regexp.MustCompile(`^(0x)?[0-9a-fA-F]{64}$`)
)

// TxVerifyResult 是自助粘贴 TxHash 核销的标准化校验结果。
type TxVerifyResult struct {
	Verified       bool
	ErrorCode      string
	ErrorMsg       string
	TxHash         string
	LogIndex       int64
	BlockNumber    int64
	BlockTimestamp int64
	FromHex        string
	AmountMicro    int64
	Confirmations  int64
}

// VerifyTransaction 校验用户自助提交的 TxHash（同时支持 TRON 与全系 EVM）。
// 严格核验：交易回执 status == 0x1 / receipt.result == SUCCESS + 白名单合约 Transfer log + 目标收款地址 + 区块时间。
func (w *ChainWatcher) VerifyTransaction(
	ctx context.Context,
	txHash string,
	tok config.TokenConfig,
	expectedToHex string,
	minTimestamp int64,
) TxVerifyResult {
	cleanHash := strings.TrimSpace(txHash)
	targetHex := strings.ToLower(strings.TrimSpace(expectedToHex))

	if w.cfg.Type == "tron" {
		if !tronTxHashRe.MatchString(cleanHash) {
			return TxVerifyResult{ErrorCode: "invalid_tx_hash", ErrorMsg: "TRON 交易哈希格式不正确（应为 64 位十六进制）", TxHash: cleanHash}
		}
		return w.verifyTronTx(ctx, cleanHash, tok, targetHex, minTimestamp)
	}

	if !evmTxHashRe.MatchString(cleanHash) {
		return TxVerifyResult{ErrorCode: "invalid_tx_hash", ErrorMsg: "交易哈希格式不正确（应为 0x 开头的 66 位十六进制）", TxHash: cleanHash}
	}
	return w.verifyEVMTx(ctx, strings.ToLower(cleanHash), tok, targetHex, minTimestamp)
}

func (w *ChainWatcher) verifyEVMTx(
	ctx context.Context,
	cleanHash string,
	tok config.TokenConfig,
	targetHex string,
	minTimestamp int64,
) TxVerifyResult {
	pool := w.logPool
	if pool.Size() == 0 {
		pool = w.balancePool
	}
	if pool.Size() == 0 {
		return TxVerifyResult{ErrorCode: "rpc_unconfigured", ErrorMsg: "该链未配置 RPC 节点", TxHash: cleanHash}
	}

	raw, err := pool.CallJSONRPC(ctx, "eth_getTransactionReceipt", []any{cleanHash})
	if err != nil {
		return TxVerifyResult{ErrorCode: "rpc_error", ErrorMsg: fmt.Sprintf("查询链上回执超时，请稍后重试: %v", err), TxHash: cleanHash}
	}
	if len(raw) == 0 || string(raw) == "null" {
		return TxVerifyResult{ErrorCode: "tx_not_found", ErrorMsg: "链上暂未查到该交易，可能刚广播尚未打包，请 10 秒后重试", TxHash: cleanHash}
	}

	var receipt struct {
		Status      string      `json:"status"`
		BlockNumber string      `json:"blockNumber"`
		Logs        []rawEthLog `json:"logs"`
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return TxVerifyResult{ErrorCode: "rpc_error", ErrorMsg: "解析交易回执失败", TxHash: cleanHash}
	}
	if strings.ToLower(strings.TrimSpace(receipt.Status)) != "0x1" {
		return TxVerifyResult{ErrorCode: "tx_failed", ErrorMsg: "该笔链上交易执行失败（status != 0x1），无法核销", TxHash: cleanHash}
	}

	return w.extractVerifiedTransferFromLogs(ctx, cleanHash, parseHexInt64Str(receipt.BlockNumber), 0, receipt.Logs, tok, targetHex, minTimestamp)
}

func (w *ChainWatcher) verifyTronTx(
	ctx context.Context,
	cleanHash string,
	tok config.TokenConfig,
	targetHex string,
	minTimestamp int64,
) TxVerifyResult {
	// 优先走 JSON-RPC eth_getTransactionReceipt（与 EVM 完全统一）
	rpcHash := strings.ToLower(cleanHash)
	if !strings.HasPrefix(rpcHash, "0x") {
		rpcHash = "0x" + rpcHash
	}
	if w.logPool.Size() > 0 || w.balancePool.Size() > 0 {
		res := w.verifyEVMTx(ctx, rpcHash, tok, targetHex, minTimestamp)
		if res.Verified || (res.ErrorCode != "rpc_error" && res.ErrorCode != "rpc_unconfigured") {
			// TRON 规范交易哈希习惯不带 0x，保持规范小写 64 位
			res.TxHash = strings.TrimPrefix(rpcHash, "0x")
			return res
		}
	}

	// 降级走 TRON FullNode /wallet/gettransactioninfobyid
	if w.tronFullPool.Size() == 0 {
		return TxVerifyResult{ErrorCode: "rpc_unconfigured", ErrorMsg: "TRON RPC 节点均不可用", TxHash: cleanHash}
	}
	bareHash := strings.TrimPrefix(strings.ToLower(cleanHash), "0x")
	raw, err := w.tronFullPool.PostFullNodeJSON(ctx, "/wallet/gettransactioninfobyid", map[string]string{"value": bareHash})
	if err != nil {
		return TxVerifyResult{ErrorCode: "rpc_error", ErrorMsg: fmt.Sprintf("查询 TRON 回执失败: %v", err), TxHash: bareHash}
	}
	var info tronTxInfo
	if err := json.Unmarshal(raw, &info); err != nil || info.ID == "" {
		return TxVerifyResult{ErrorCode: "tx_not_found", ErrorMsg: "波场链上暂未查到该交易，请 10 秒后重试", TxHash: bareHash}
	}
	if strings.ToUpper(strings.TrimSpace(info.Receipt.Result)) != "SUCCESS" {
		return TxVerifyResult{
			ErrorCode: "tx_failed",
			ErrorMsg:  fmt.Sprintf("该笔 TRON 交易执行失败（%s），无法核销", info.Receipt.Result),
			TxHash:    bareHash,
		}
	}

	// 转成统一 rawEthLog 结构复用校验逻辑
	logs := make([]rawEthLog, 0, len(info.Log))
	for i, lg := range info.Log {
		topics := make([]string, len(lg.Topics))
		for j, t := range lg.Topics {
			if !strings.HasPrefix(strings.ToLower(t), "0x") {
				topics[j] = "0x" + strings.ToLower(t)
			} else {
				topics[j] = strings.ToLower(t)
			}
		}
		addr := lg.Address
		if !strings.HasPrefix(strings.ToLower(addr), "0x") {
			addr = "0x" + strings.ToLower(addr)
		}
		logs = append(logs, rawEthLog{
			Address:         addr,
			Topics:          topics,
			Data:            "0x" + strings.TrimPrefix(strings.ToLower(lg.Data), "0x"),
			BlockNumber:     fmt.Sprintf("0x%x", info.BlockNumber),
			TransactionHash: bareHash,
			LogIndex:        fmt.Sprintf("0x%x", i),
		})
	}
	tsSec := info.BlockTimeStamp
	if tsSec > 10_000_000_000 {
		tsSec /= 1000
	}
	return w.extractVerifiedTransferFromLogs(ctx, bareHash, info.BlockNumber, tsSec, logs, tok, targetHex, minTimestamp)
}

func (w *ChainWatcher) extractVerifiedTransferFromLogs(
	ctx context.Context,
	txHash string,
	blockNum int64,
	knownBlockTS int64,
	logs []rawEthLog,
	tok config.TokenConfig,
	targetHex string,
	minTimestamp int64,
) TxVerifyResult {
	totalVal := big.NewInt(0)
	var firstLogIdx int64 = -1
	var fromHex string

	for idx, lg := range logs {
		contractNorm, err := addrutil.NormalizeHex20(lg.Address)
		if err != nil || contractNorm != tok.ContractHex {
			continue
		}
		if len(lg.Topics) < 3 {
			continue
		}
		if strings.ToLower(strings.TrimSpace(lg.Topics[0])) != ERC20TransferTopic {
			continue
		}
		if addrutil.DecodeTopicAddress(lg.Topics[2]) != targetHex {
			continue
		}
		valClean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(lg.Data)), "0x")
		if valClean == "" {
			continue
		}
		v, ok := new(big.Int).SetString(valClean, 16)
		if !ok || v.Sign() <= 0 {
			continue
		}
		totalVal.Add(totalVal, v)
		if firstLogIdx < 0 {
			if lg.LogIndex != "" {
				firstLogIdx = parseHexInt64Str(lg.LogIndex)
			} else {
				firstLogIdx = int64(idx)
			}
			fromHex = addrutil.DecodeTopicAddress(lg.Topics[1])
		}
	}

	if totalVal.Sign() <= 0 {
		return TxVerifyResult{
			ErrorCode: "no_matching_transfer",
			ErrorMsg:  fmt.Sprintf("该笔交易中未发现转入指定收款地址的官方 %s 记录，请核对网络与地址", tok.Symbol),
			TxHash:    txHash,
		}
	}

	amtMicro, err := model.RawBigIntToMicro(totalVal, tok.Decimals)
	if err != nil || amtMicro <= 0 {
		return TxVerifyResult{ErrorCode: "invalid_amount", ErrorMsg: "解析转入金额异常", TxHash: txHash}
	}

	blockTS := knownBlockTS
	if blockTS <= 0 && blockNum > 0 {
		blockTS = w.resolveBlockTimestamp(ctx, blockNum)
	}
	if blockTS > 0 && minTimestamp > 0 && blockTS < minTimestamp {
		return TxVerifyResult{
			ErrorCode:      "tx_too_old",
			ErrorMsg:       "该笔转账发生时间早于当前订单创建时间，不能用于核销本订单",
			TxHash:         txHash,
			BlockNumber:    blockNum,
			BlockTimestamp: blockTS,
		}
	}

	var confs int64 = 1
	if latest, _, lerr := w.fetchLatestBlock(ctx); lerr == nil && latest >= blockNum && blockNum > 0 {
		confs = latest - blockNum + 1
	}

	return TxVerifyResult{
		Verified:       true,
		TxHash:         txHash,
		LogIndex:       firstLogIdx,
		BlockNumber:    blockNum,
		BlockTimestamp: blockTS,
		FromHex:        fromHex,
		AmountMicro:    amtMicro,
		Confirmations:  confs,
	}
}
