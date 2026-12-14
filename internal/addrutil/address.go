package addrutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
)

const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

var base58Index [128]int8

func init() {
	for i := range base58Index {
		base58Index[i] = -1
	}
	for i := 0; i < len(base58Alphabet); i++ {
		base58Index[base58Alphabet[i]] = int8(i)
	}
}

// NormalizeAddress 根据链类型验证收款/合约地址，返回 (规范原始地址, 统一 20-byte 小写 0x hex)。
// 统一 CanonicalHex 让 TRON 与 EVM 共享同一套 eth_getLogs 过滤与数据库索引。
func NormalizeAddress(chainType, raw string) (string, string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", "", fmt.Errorf("地址不能为空")
	}
	switch strings.ToLower(strings.TrimSpace(chainType)) {
	case "tron":
		if strings.HasPrefix(clean, "T") {
			hex20, err := TronBase58ToHex20(clean)
			if err != nil {
				return "", "", err
			}
			return clean, hex20, nil
		}
		if strings.HasPrefix(strings.ToLower(clean), "0x") || strings.HasPrefix(strings.ToLower(clean), "41") {
			hex20, err := NormalizeHex20(clean)
			if err != nil {
				return "", "", err
			}
			b58, err := Hex20ToTronBase58(hex20)
			if err != nil {
				return "", "", err
			}
			return b58, hex20, nil
		}
		return "", "", fmt.Errorf("非法 TRON 地址格式: %s", raw)
	default:
		hex20, err := NormalizeHex20(clean)
		if err != nil {
			return "", "", err
		}
		return hex20, hex20, nil
	}
}

// NormalizeHex20 将 0x... (40 hex) 或 TRON 41... (42 hex) 规范化为标准小写 0x + 40 位 hex。
func NormalizeHex20(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "0x")
	if len(s) == 42 && strings.HasPrefix(s, "41") {
		s = s[2:]
	}
	if len(s) != 40 {
		return "", fmt.Errorf("非法 20-byte 地址长度: %s", raw)
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", fmt.Errorf("地址包含非十六进制字符: %s", raw)
	}
	return "0x" + s, nil
}

// TronBase58ToHex20 将 TRON Base58Check 地址（T 开头）解码并验证校验和，返回小写 0x + 40 位 hex。
func TronBase58ToHex20(addr string) (string, error) {
	decoded, err := base58Decode(addr)
	if err != nil {
		return "", fmt.Errorf("TRON Base58 解码失败: %w", err)
	}
	if len(decoded) != 25 {
		return "", fmt.Errorf("TRON 地址长度异常（期望 25 字节，实际 %d）", len(decoded))
	}
	payload := decoded[:21]
	checksum := decoded[21:]
	if payload[0] != 0x41 {
		return "", fmt.Errorf("TRON 主网地址前缀须为 0x41，实际 0x%02x", payload[0])
	}
	h1 := sha256.Sum256(payload)
	h2 := sha256.Sum256(h1[:])
	if !bytes.Equal(checksum, h2[:4]) {
		return "", fmt.Errorf("TRON 地址校验和不匹配: %s", addr)
	}
	return "0x" + hex.EncodeToString(payload[1:]), nil
}

// Hex20ToTronBase58 将 20-byte 0x hex 编码为 TRON Base58Check 地址（T 开头）。
func Hex20ToTronBase58(hex20 string) (string, error) {
	norm, err := NormalizeHex20(hex20)
	if err != nil {
		return "", err
	}
	raw20, err := hex.DecodeString(strings.TrimPrefix(norm, "0x"))
	if err != nil {
		return "", err
	}
	payload := make([]byte, 21)
	payload[0] = 0x41
	copy(payload[1:], raw20)
	h1 := sha256.Sum256(payload)
	h2 := sha256.Sum256(h1[:])
	full := append(payload, h2[:4]...)
	return base58Encode(full), nil
}

// EncodeTopicAddress 将 20-byte 0x 地址左侧补零为标准 32-byte Event Topic。
func EncodeTopicAddress(hex20 string) (string, error) {
	norm, err := NormalizeHex20(hex20)
	if err != nil {
		return "", err
	}
	return "0x" + strings.Repeat("0", 24) + strings.TrimPrefix(norm, "0x"), nil
}

// DecodeTopicAddress 将 32-byte Event Topic 还原为小写 20-byte 0x 地址。
func DecodeTopicAddress(topic string) string {
	s := strings.ToLower(strings.TrimSpace(topic))
	s = strings.TrimPrefix(s, "0x")
	if len(s) < 40 {
		return ""
	}
	tail := s[len(s)-40:]
	if _, err := hex.DecodeString(tail); err != nil {
		return ""
	}
	return "0x" + tail
}

func base58Decode(input string) ([]byte, error) {
	if input == "" {
		return nil, fmt.Errorf("空字符串")
	}
	val := big.NewInt(0)
	radix := big.NewInt(58)
	for i := 0; i < len(input); i++ {
		c := input[i]
		if c >= 128 || base58Index[c] < 0 {
			return nil, fmt.Errorf("非法 Base58 字符: %q", c)
		}
		val.Mul(val, radix)
		val.Add(val, big.NewInt(int64(base58Index[c])))
	}
	decoded := val.Bytes()
	leadingZeros := 0
	for i := 0; i < len(input) && input[i] == '1'; i++ {
		leadingZeros++
	}
	out := make([]byte, leadingZeros+len(decoded))
	copy(out[leadingZeros:], decoded)
	return out, nil
}

func base58Encode(input []byte) string {
	if len(input) == 0 {
		return ""
	}
	val := new(big.Int).SetBytes(input)
	radix := big.NewInt(58)
	mod := new(big.Int)
	var chars []byte
	for val.Sign() > 0 {
		val.DivMod(val, radix, mod)
		chars = append(chars, base58Alphabet[mod.Int64()])
	}
	for i := 0; i < len(input) && input[i] == 0; i++ {
		chars = append(chars, '1')
	}
	for l, r := 0, len(chars)-1; l < r; l, r = l+1, r-1 {
		chars[l], chars[r] = chars[r], chars[l]
	}
	return string(chars)
}
