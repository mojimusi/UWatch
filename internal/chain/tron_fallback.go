package chain

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
)

// ObservedTransfer 表示扫描器从链上捕获的一条标准化、已校验成功的入账事件。
type ObservedTransfer struct {
	Chain          string
	Token          string
	ContractHex    string
	TxHash         string
	LogIndex       int64
	BlockNumber    int64
	BlockTimestamp int64
	FromHex        string
	ToHex          string
	AmountMicro    int64
	Confirmations  int64
}

type tronNowBlockResp struct {
	BlockHeader struct {
		RawData struct {
			Number    int64 `json:"number"`
			Timestamp int64 `json:"timestamp"`
		} `json:"raw_data"`
	} `json:"block_header"`
}

type tronTxInfo struct {
	ID             string `json:"id"`
	BlockNumber    int64  `json:"blockNumber"`
	BlockTimeStamp int64  `json:"blockTimeStamp"`
	Receipt        struct {
		Result string `json:"result"`
	} `json:"receipt"`
	Log []struct {
		Address string   `json:"address"`
		Topics  []string `json:"topics"`
		Data    string   `json:"data"`
	} `json:"log"`
}

// FetchTronNowBlock 通过 FullNode HTTP API 获取当前最新区块高度（80 Credits，用于降级模式）。
func FetchTronNowBlock(ctx context.Context, pool *RPCPool) (int64, error) {
	raw, err := pool.PostFullNodeJSON(ctx, "/wallet/getnowblock", map[string]any{})
	if err != nil {
		return 0, err
	}
	var resp tronNowBlockResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return 0, fmt.Errorf("解析 TRON getnowblock 失败: %w", err)
	}
	if resp.BlockHeader.RawData.Number <= 0 {
		return 0, fmt.Errorf("TRON getnowblock 返回区块高度异常")
	}
	return resp.BlockHeader.RawData.Number, nil
}

// FetchTronTransfersByBlockFallback 当 TRON /jsonrpc 不可用时，按整块回执降级扫描（依然是 O(1)，严验 receipt.result == SUCCESS）。
func FetchTronTransfersByBlockFallback(
	ctx context.Context,
	pool *RPCPool,
	fromBlock, toBlock, latestBlock int64,
	tokensByContract map[string]config.TokenConfig,
	targetToSet map[string]struct{},
) ([]ObservedTransfer, error) {
	if fromBlock > toBlock {
		return nil, nil
	}
	// 防止一次降级拉取过多块，最多扫描最近 25 块（约 75 秒）
	if toBlock-fromBlock > 24 {
		fromBlock = toBlock - 24
	}
	transferTopicNo0x := strings.TrimPrefix(ERC20TransferTopic, "0x")

	var out []ObservedTransfer
	for blk := fromBlock; blk <= toBlock; blk++ {
		raw, err := pool.PostFullNodeJSON(ctx, "/wallet/gettransactioninfobyblocknum", map[string]int64{"num": blk})
		if err != nil {
			return out, err
		}
		var infos []tronTxInfo
		if err := json.Unmarshal(raw, &infos); err != nil {
			return out, fmt.Errorf("解析 TRON block %d 回执失败: %w", blk, err)
		}
		for _, info := range infos {
			// 安全铁律：只采信执行结果为 SUCCESS 的交易，彻底拦截 OUT_OF_ENERGY / REVERT 假充值！
			if strings.ToUpper(strings.TrimSpace(info.Receipt.Result)) != "SUCCESS" {
				continue
			}
			txHash := strings.ToLower(strings.TrimSpace(info.ID))
			if txHash == "" {
				continue
			}
			tsSec := info.BlockTimeStamp
			if tsSec > 10_000_000_000 {
				tsSec /= 1000
			}
			confs := latestBlock - info.BlockNumber + 1
			if confs < 1 {
				confs = 1
			}
			for logIdx, lg := range info.Log {
				contractHex, err := addrutil.NormalizeHex20(lg.Address)
				if err != nil {
					continue
				}
				tok, ok := tokensByContract[contractHex]
				if !ok {
					continue
				}
				if len(lg.Topics) < 3 {
					continue
				}
				t0 := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(lg.Topics[0])), "0x")
				if t0 != transferTopicNo0x {
					continue
				}
				toHex := addrutil.DecodeTopicAddress(lg.Topics[2])
				if _, wanted := targetToSet[toHex]; !wanted {
					continue
				}
				fromHex := addrutil.DecodeTopicAddress(lg.Topics[1])
				rawData := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(lg.Data)), "0x")
				if rawData == "" {
					continue
				}
				valBig, ok := new(big.Int).SetString(rawData, 16)
				if !ok || valBig.Sign() <= 0 {
					continue
				}
				amtMicro, err := model.RawBigIntToMicro(valBig, tok.Decimals)
				if err != nil || amtMicro <= 0 {
					continue
				}
				out = append(out, ObservedTransfer{
					Chain:          "tron",
					Token:          tok.Symbol,
					ContractHex:    contractHex,
					TxHash:         txHash,
					LogIndex:       int64(logIdx),
					BlockNumber:    info.BlockNumber,
					BlockTimestamp: tsSec,
					FromHex:        fromHex,
					ToHex:          toHex,
					AmountMicro:    amtMicro,
					Confirmations:  confs,
				})
			}
		}
	}
	return out, nil
}
