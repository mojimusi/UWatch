package service

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// SignV1Request 计算 uwatch v1 REST API 请求签名：HMAC-SHA256(secret, ts + "\n" + method + "\n" + path + "\n" + sha256(body))。
func SignV1Request(secret, timestamp, method, path string, body []byte) string {
	bodyHash := sha256.Sum256(body)
	canonical := strings.Join([]string{
		strings.TrimSpace(timestamp),
		strings.ToUpper(strings.TrimSpace(method)),
		strings.TrimSpace(path),
		hex.EncodeToString(bodyHash[:]),
	}, "\n")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(canonical))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyV1Request 常量时间校验 uwatch v1 REST API 签名。
func VerifyV1Request(secret, timestamp, method, path string, body []byte, provided string) bool {
	if secret == "" || provided == "" {
		return false
	}
	expected := SignV1Request(secret, timestamp, method, path, body)
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(provided)), "sha256=")
	return hmac.Equal([]byte(expected), []byte(clean))
}

// SignV1Webhook 计算 uwatch v1 Webhook 回调签名：HMAC-SHA256(secret, timestamp + "." + payload)。
func SignV1Webhook(secret, timestamp string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// SignBEpusdt 按 v03413/BEpusdt 官方 EpusdtSign 规则计算 MD5 签名（兼容旧发卡网/易支付/eastflow）。
func SignBEpusdt(data map[string]any, token string) string {
	keys := make([]string, 0, len(data))
	for k := range data {
		if k == "signature" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var parts []string
	for _, k := range keys {
		val, ok := data[k]
		if !ok || val == nil {
			continue
		}
		s := formatBEpusdtValue(val)
		if s == "" {
			continue
		}
		parts = append(parts, k+"="+s)
	}
	raw := strings.Join(parts, "&") + token
	sum := md5.Sum([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// VerifyBEpusdt 常量时间校验 BEpusdt/Epusdt 请求签名。
func VerifyBEpusdt(data map[string]any, token string) bool {
	if token == "" {
		return false
	}
	provided, _ := data["signature"].(string)
	provided = strings.ToLower(strings.TrimSpace(provided))
	if provided == "" {
		return false
	}
	expected := SignBEpusdt(data, token)
	return hmac.Equal([]byte(expected), []byte(provided))
}

func formatBEpusdtValue(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case bool:
		if val {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", val)
	}
}
