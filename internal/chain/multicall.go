package chain

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/mojimusi/UWatch/internal/addrutil"
)

const (
	// ERC20TransferTopic 是标准 Transfer(address,address,uint256) 事件签名哈希。
	ERC20TransferTopic = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
	// ERC20BalanceOfSelector 是 balanceOf(address) 的 4-byte selector。
	ERC20BalanceOfSelector = "70a08231"
	// Multicall3Aggregate3Selector 是 aggregate3((address,bool,bytes)[]) 的 4-byte selector。
	Multicall3Aggregate3Selector = "82ad56cb"
)

// BalanceQuery 描述一次需要查询的 (代币合约, 目标收款地址) 余额预检任务。
type BalanceQuery struct {
	Key         string // 业务唯一键，如 "USDT:0xabc..."
	ContractHex string // 20-byte 0x hex
	AddressHex  string // 20-byte 0x hex
}

// FetchBalancesBatch 批量获取多个 (合约, 地址) 的链上代币余额（原始 uint256）：
// 1. 若配置了 Multicall3（全系主流 EVM），用 1 次 eth_call 打包查询全部地址（真正 O(1)）；
// 2. 若未配置或节点报错，自动降级为单次 HTTP JSON-RPC Batch；
// 3. 若节点连 Batch 都不支持，最终退化为逐个 eth_call。
func FetchBalancesBatch(
	ctx context.Context,
	pool *RPCPool,
	multicall3Addr string,
	queries []BalanceQuery,
) (map[string]*big.Int, error) {
	if len(queries) == 0 {
		return map[string]*big.Int{}, nil
	}

	// 单地址直接 1 次 eth_call，无需走 Multicall3 封装
	if len(queries) == 1 {
		bal, err := fetchSingleBalance(ctx, pool, queries[0])
		if err != nil {
			return nil, err
		}
		return map[string]*big.Int{queries[0].Key: bal}, nil
	}

	// 优先尝试 Multicall3（单次 eth_call 查最多 100 个地址）
	if strings.TrimSpace(multicall3Addr) != "" {
		if res, err := fetchViaMulticall3(ctx, pool, multicall3Addr, queries); err == nil {
			return res, nil
		}
	}

	// 次选单次 HTTP JSON-RPC Batch
	if res, err := fetchViaJSONRPCBatch(ctx, pool, queries); err == nil {
		return res, nil
	}

	// 最终兜底：逐个 eth_call
	out := make(map[string]*big.Int, len(queries))
	for _, q := range queries {
		bal, err := fetchSingleBalance(ctx, pool, q)
		if err != nil {
			return nil, err
		}
		out[q.Key] = bal
	}
	return out, nil
}

func encodeBalanceOfCalldata(addrHex string) ([]byte, error) {
	norm, err := addrutil.NormalizeHex20(addrHex)
	if err != nil {
		return nil, err
	}
	addrBytes, err := hex.DecodeString(strings.TrimPrefix(norm, "0x"))
	if err != nil {
		return nil, err
	}
	sel, _ := hex.DecodeString(ERC20BalanceOfSelector)
	out := make([]byte, 36)
	copy(out[0:4], sel)
	copy(out[16:36], addrBytes)
	return out, nil
}

func fetchSingleBalance(ctx context.Context, pool *RPCPool, q BalanceQuery) (*big.Int, error) {
	callData, err := encodeBalanceOfCalldata(q.AddressHex)
	if err != nil {
		return nil, err
	}
	raw, err := pool.CallJSONRPC(ctx, "eth_call", []any{
		map[string]string{
			"to":   q.ContractHex,
			"data": "0x" + hex.EncodeToString(callData),
		},
		"latest",
	})
	if err != nil {
		return nil, err
	}
	return parseHexBigIntJSON(raw)
}

func fetchViaJSONRPCBatch(ctx context.Context, pool *RPCPool, queries []BalanceQuery) (map[string]*big.Int, error) {
	paramsList := make([]any, len(queries))
	for i, q := range queries {
		callData, err := encodeBalanceOfCalldata(q.AddressHex)
		if err != nil {
			return nil, err
		}
		paramsList[i] = []any{
			map[string]string{
				"to":   q.ContractHex,
				"data": "0x" + hex.EncodeToString(callData),
			},
			"latest",
		}
	}
	raws, err := pool.BatchJSONRPC(ctx, "eth_call", paramsList)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*big.Int, len(queries))
	for i, q := range queries {
		bal, err := parseHexBigIntJSON(raws[i])
		if err != nil {
			return nil, err
		}
		out[q.Key] = bal
	}
	return out, nil
}

// EncodeMulticall3Aggregate3 严格按 Solidity ABI 编码 aggregate3((address,bool,bytes)[]) 调用数据。
func EncodeMulticall3Aggregate3(queries []BalanceQuery) (string, error) {
	n := len(queries)
	if n == 0 {
		return "", fmt.Errorf("queries 不能为空")
	}

	sel, _ := hex.DecodeString(Multicall3Aggregate3Selector)
	// 每个 tuple 固定 6 words = 192 bytes:
	// word0: address target
	// word1: bool allowFailure (1)
	// word2: offset to bytes = 0x60 (96)
	// word3: bytes length = 0x24 (36)
	// word4..5: 36 bytes balanceOf calldata + 28 bytes zero padding
	const tupleSize = 192
	totalPayload := 4 + 32 + 32 + n*32 + n*tupleSize
	buf := make([]byte, totalPayload)
	copy(buf[0:4], sel)

	// 参数 0 offset = 0x20
	writeUint64Word(buf[4:36], 32)
	// 数组长度 = n
	writeUint64Word(buf[36:68], uint64(n))

	offsetsStart := 68
	tuplesStart := offsetsStart + n*32

	for i, q := range queries {
		// tuple i 相对于 offsetsStart 的字节偏移
		relOffset := uint64(n*32 + i*tupleSize)
		writeUint64Word(buf[offsetsStart+i*32:offsetsStart+(i+1)*32], relOffset)

		contractNorm, err := addrutil.NormalizeHex20(q.ContractHex)
		if err != nil {
			return "", err
		}
		contractBytes, err := hex.DecodeString(strings.TrimPrefix(contractNorm, "0x"))
		if err != nil {
			return "", err
		}
		callData, err := encodeBalanceOfCalldata(q.AddressHex)
		if err != nil {
			return "", err
		}

		t := buf[tuplesStart+i*tupleSize : tuplesStart+(i+1)*tupleSize]
		copy(t[12:32], contractBytes)        // word 0: target
		writeUint64Word(t[32:64], 1)         // word 1: allowFailure = true
		writeUint64Word(t[64:96], 96)        // word 2: offset to callData (0x60)
		writeUint64Word(t[96:128], 36)       // word 3: len(callData) = 36
		copy(t[128:164], callData)           // word 4..5: balanceOf(addr)
	}

	return "0x" + hex.EncodeToString(buf), nil
}

// DecodeMulticall3Aggregate3 解码 aggregate3 返回的 Result[] (bool success, bytes returnData)。
func DecodeMulticall3Aggregate3(rawHex string, expectedCount int) ([]*big.Int, error) {
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(rawHex)), "0x")
	data, err := hex.DecodeString(clean)
	if err != nil {
		return nil, fmt.Errorf("Multicall3 返回非合法 hex: %w", err)
	}
	if len(data) < 64 {
		return nil, fmt.Errorf("Multicall3 返回长度不足: %d", len(data))
	}

	arrOffset := readUint64Word(data[0:32])
	if int(arrOffset)+32 > len(data) {
		return nil, fmt.Errorf("Multicall3 数组偏移越界")
	}
	arrLen := int(readUint64Word(data[arrOffset : arrOffset+32]))
	if arrLen != expectedCount {
		return nil, fmt.Errorf("Multicall3 返回条数不匹配: 期望 %d 实际 %d", expectedCount, arrLen)
	}

	elemBase := int(arrOffset) + 32
	if elemBase+arrLen*32 > len(data) {
		return nil, fmt.Errorf("Multicall3 元素偏移区越界")
	}

	out := make([]*big.Int, arrLen)
	for i := 0; i < arrLen; i++ {
		relOff := int(readUint64Word(data[elemBase+i*32 : elemBase+(i+1)*32]))
		tuplePos := elemBase + relOff
		if tuplePos+64 > len(data) {
			return nil, fmt.Errorf("Multicall3 第 %d 项 tuple 越界", i)
		}
		success := readUint64Word(data[tuplePos : tuplePos+32])
		if success == 0 {
			return nil, fmt.Errorf("Multicall3 第 %d 项子调用失败", i)
		}
		bytesRelOff := int(readUint64Word(data[tuplePos+32 : tuplePos+64]))
		bytesPos := tuplePos + bytesRelOff
		if bytesPos+32 > len(data) {
			return nil, fmt.Errorf("Multicall3 第 %d 项 returnData 长度越界", i)
		}
		bLen := int(readUint64Word(data[bytesPos : bytesPos+32]))
		if bLen == 0 || bytesPos+32+bLen > len(data) {
			return nil, fmt.Errorf("Multicall3 第 %d 项 returnData 数据异常 (len=%d)", i, bLen)
		}
		valBytes := data[bytesPos+32 : bytesPos+32+bLen]
		out[i] = new(big.Int).SetBytes(valBytes)
	}
	return out, nil
}

func fetchViaMulticall3(ctx context.Context, pool *RPCPool, multicall3Addr string, queries []BalanceQuery) (map[string]*big.Int, error) {
	// 单次最多打包 80 个地址，防止极端情况超出公共节点 gas/payload 限制
	const chunkSize = 80
	out := make(map[string]*big.Int, len(queries))
	for start := 0; start < len(queries); start += chunkSize {
		end := start + chunkSize
		if end > len(queries) {
			end = len(queries)
		}
		chunk := queries[start:end]
		encoded, err := EncodeMulticall3Aggregate3(chunk)
		if err != nil {
			return nil, err
		}
		raw, err := pool.CallJSONRPC(ctx, "eth_call", []any{
			map[string]string{
				"to":   multicall3Addr,
				"data": encoded,
			},
			"latest",
		})
		if err != nil {
			return nil, err
		}
		var hexStr string
		if err := json.Unmarshal(raw, &hexStr); err != nil {
			return nil, err
		}
		vals, err := DecodeMulticall3Aggregate3(hexStr, len(chunk))
		if err != nil {
			return nil, err
		}
		for i, q := range chunk {
			out[q.Key] = vals[i]
		}
	}
	return out, nil
}

func writeUint64Word(dst []byte, v uint64) {
	// 32 字节大端 word，高 24 字节全 0
	for i := 0; i < 24; i++ {
		dst[i] = 0
	}
	binary.BigEndian.PutUint64(dst[24:32], v)
}

func readUint64Word(word []byte) uint64 {
	return binary.BigEndian.Uint64(word[24:32])
}

func parseHexBigIntJSON(raw json.RawMessage) (*big.Int, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("期望 hex 字符串: %w", err)
	}
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "0x")
	if clean == "" {
		return big.NewInt(0), nil
	}
	v, ok := new(big.Int).SetString(clean, 16)
	if !ok {
		return nil, fmt.Errorf("非法十六进制数: %s", s)
	}
	return v, nil
}
