package model

import (
	"fmt"
	"math/big"
	"strings"
)

// AmountScale 表示内部统一记账单位：1 USDT/USDC = 1_000_000 micro units（精确 6 位小数）。
const AmountScale int64 = 1_000_000

// 订单状态常量。
const (
	OrderStatusPending    = "pending"
	OrderStatusConfirming = "confirming"
	OrderStatusPaid       = "paid"
	OrderStatusUnderpaid  = "underpaid"
	OrderStatusOverpaid   = "overpaid"
	OrderStatusExpired    = "expired"
	OrderStatusLatePaid   = "late_paid"
	OrderStatusCancelled  = "cancelled"
)

// 金额匹配模式常量。
const (
	MatchModeExact     = "exact"     // 精确匹配（默认）
	MatchModeTolerance = "tolerance" // 左闭右开容差区间 [expected - tol, expected + tol)
)

// 地址池调度策略常量。
const (
	StrategyIdleFirst  = "idle_first"  // 空闲地址独占优先，溢出再复用并加步长
	StrategyRoundRobin = "round_robin" // 均匀轮询所有健康地址
	StrategyWeighted   = "weighted"    // 按权重分配
)

// Webhook 投递状态常量。
const (
	WebhookStatusPending   = "pending"
	WebhookStatusDelivered = "delivered"
	WebhookStatusDead      = "dead"
)

// Webhook 协议常量。
const (
	WebhookProtocolV1      = "v1"
	WebhookProtocolBEpusdt = "bepusdt"
)

// App 表示接入的一个业务平台/商户（支持多平台隔离与白标配置）。
type App struct {
	AppID           string `json:"app_id"`
	Name            string `json:"name"`
	APISecret       string `json:"api_secret,omitempty"`
	BEpusdtToken    string `json:"bepusdt_token,omitempty"`
	WalletGroupID   string `json:"wallet_group_id"`
	DefaultNotify   string `json:"default_notify_url"`
	DefaultRedirect string `json:"default_redirect_url"`
	TGChatID        string `json:"tg_chat_id"`
	MatchMode       string `json:"match_mode"`
	ToleranceMicro  int64  `json:"tolerance_micro"`
	AmountStepMicro int64  `json:"amount_step_micro"`
	// 白标收银台展示配置
	BrandName  string `json:"brand_name"`
	LogoURL    string `json:"logo_url"`
	Theme      string `json:"theme"`       // light / dark / auto
	AccentHex  string `json:"accent_hex"`  // 主色如 #16a34a
	Enabled    bool   `json:"enabled"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

// WalletGroup 表示收款地址池分组（既可多平台共享，也可单平台独占）。
type WalletGroup struct {
	GroupID     string `json:"group_id"`
	Name        string `json:"name"`
	Strategy    string `json:"strategy"`
	Description string `json:"description"`
	CreatedAt   int64  `json:"created_at"`
}

// WalletAddress 表示一个纯 Watch-Only 的收款钱包地址（严禁存私钥）。
type WalletAddress struct {
	ID              int64  `json:"id"`
	GroupID         string `json:"group_id"`
	Chain           string `json:"chain"`
	Address         string `json:"address"`       // 原始链格式（TRON Base58 或 EVM 0x）
	CanonicalHex    string `json:"canonical_hex"` // 统一 20-byte 小写 0x hex，供统一日志匹配
	Label           string `json:"label"`
	Weight          int    `json:"weight"`
	DailyLimitMicro int64  `json:"daily_limit_micro"` // 0 表示不限额
	MaxConcurrent   int    `json:"max_concurrent"`    // 0 表示不限制同时挂单数
	Enabled         bool   `json:"enabled"`
	LastAssignedAt  int64  `json:"last_assigned_at"`
	CreatedAt       int64  `json:"created_at"`
}

// Order 表示一笔收 U 支付订单。
type Order struct {
	OrderID             string `json:"order_id"`
	AppID               string `json:"app_id"`
	MerchantOrderID     string `json:"merchant_order_id"`
	Chain               string `json:"chain"`
	Token               string `json:"token"`
	ReceiveAddress      string `json:"receive_address"`
	CanonicalHex        string `json:"canonical_hex"`
	Fiat                string `json:"fiat"`              // 计价法币：USD / USDT / CNY（默认 USD）
	FiatAmountMicro     int64  `json:"fiat_amount_micro"` // 原法币金额（micro 单位，纯 U 订单等于 BaseAmountMicro）
	BaseAmountMicro     int64  `json:"base_amount_micro"`
	ExpectedAmountMicro int64  `json:"expected_amount_micro"`
	PaidAmountMicro     int64  `json:"paid_amount_micro"`
	Status              string `json:"status"`
	StatusToken         string `json:"status_token,omitempty"` // 公开查单与收银台访问令牌
	NotifyURL           string `json:"notify_url"`
	RedirectURL         string `json:"redirect_url"`
	WebhookProtocol     string `json:"webhook_protocol"`
	TxHash              string `json:"tx_hash"`
	LogIndex            int64  `json:"log_index"`
	Confirmations       int64  `json:"confirmations"`
	RequiredConfs       int64  `json:"required_confirmations"`
	ExpiresAt           int64  `json:"expires_at"`
	GraceUntil          int64  `json:"grace_until"`
	PaidAt              int64  `json:"paid_at"`
	CreatedAt           int64  `json:"created_at"`
	UpdatedAt           int64  `json:"updated_at"`
}

// ChainTransfer 表示从链上捕获的一条已确认/成功执行的代币转入事件。
type ChainTransfer struct {
	ID             int64  `json:"id"`
	Chain          string `json:"chain"`
	Token          string `json:"token"`
	ContractHex    string `json:"contract_hex"`
	TxHash         string `json:"tx_hash"`
	LogIndex       int64  `json:"log_index"`
	BlockNumber    int64  `json:"block_number"`
	BlockTimestamp int64  `json:"block_timestamp"`
	FromHex        string `json:"from_hex"`
	ToHex          string `json:"to_hex"`
	AmountMicro    int64  `json:"amount_micro"`
	MatchedOrderID string `json:"matched_order_id"`
	CreatedAt      int64  `json:"created_at"`
}

// WebhookDelivery 表示持久化在 SQLite 中的 Webhook 投递任务。
type WebhookDelivery struct {
	ID             int64  `json:"id"`
	OrderID        string `json:"order_id"`
	AppID          string `json:"app_id"`
	TargetURL      string `json:"target_url"`
	Protocol       string `json:"protocol"`
	PayloadJSON    string `json:"payload_json"`
	Attempt        int    `json:"attempt"`
	MaxAttempts    int    `json:"max_attempts"`
	NextRetryAt    int64  `json:"next_retry_at"`
	Status         string `json:"status"`
	LastStatusCode int    `json:"last_status_code"`
	LastError      string `json:"last_error"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// ParseAmountMicro 将十进制金额字符串精确解析为 micro 单位整数（严禁使用 float 避免精度丢失）。
func ParseAmountMicro(s string) (int64, error) {
	clean := strings.TrimSpace(s)
	if clean == "" {
		return 0, fmt.Errorf("金额不能为空")
	}
	if strings.HasPrefix(clean, "-") {
		return 0, fmt.Errorf("金额不能为负数: %s", s)
	}
	clean = strings.TrimPrefix(clean, "+")

	parts := strings.Split(clean, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("金额格式非法: %s", s)
	}

	intPartStr := parts[0]
	if intPartStr == "" {
		intPartStr = "0"
	}
	var intPart int64
	for i := 0; i < len(intPartStr); i++ {
		c := intPartStr[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("金额整数部分包含非法字符: %s", s)
		}
		if intPart > (1<<62)/10 {
			return 0, fmt.Errorf("金额超出范围: %s", s)
		}
		intPart = intPart*10 + int64(c-'0')
	}

	var fracPart int64
	if len(parts) == 2 {
		fracStr := parts[1]
		if len(fracStr) > 6 {
			// 检查第 6 位之后是否全为 0，非 0 则拒绝避免静默截断
			for i := 6; i < len(fracStr); i++ {
				if fracStr[i] != '0' {
					return 0, fmt.Errorf("金额最多支持 6 位小数: %s", s)
				}
			}
			fracStr = fracStr[:6]
		}
		for i := 0; i < len(fracStr); i++ {
			c := fracStr[i]
			if c < '0' || c > '9' {
				return 0, fmt.Errorf("金额小数部分包含非法字符: %s", s)
			}
			fracPart = fracPart*10 + int64(c-'0')
		}
		for i := len(fracStr); i < 6; i++ {
			fracPart *= 10
		}
	}

	if intPart > (1<<62)/AmountScale {
		return 0, fmt.Errorf("金额溢出: %s", s)
	}
	total := intPart*AmountScale + fracPart
	if total <= 0 {
		return 0, fmt.Errorf("金额必须大于 0: %s", s)
	}
	return total, nil
}

// FormatAmountMicro 将 micro 整数格式化为紧凑十进制字符串（例如 10000000 -> "10", 10010000 -> "10.01"）。
func FormatAmountMicro(micro int64) string {
	neg := micro < 0
	if neg {
		micro = -micro
	}
	intPart := micro / AmountScale
	fracPart := micro % AmountScale
	if fracPart == 0 {
		if neg {
			return fmt.Sprintf("-%d", intPart)
		}
		return fmt.Sprintf("%d", intPart)
	}
	fracStr := strings.TrimRight(fmt.Sprintf("%06d", fracPart), "0")
	if neg {
		return fmt.Sprintf("-%d.%s", intPart, fracStr)
	}
	return fmt.Sprintf("%d.%s", intPart, fracStr)
}

// FormatAmountFixed 将 micro 整数格式化为至少 minDecimals 位小数的字符串（如 2 位用于支付展示）。
func FormatAmountFixed(micro int64, minDecimals int) string {
	s := FormatAmountMicro(micro)
	if minDecimals <= 0 {
		return s
	}
	if !strings.Contains(s, ".") {
		return s + "." + strings.Repeat("0", minDecimals)
	}
	parts := strings.SplitN(s, ".", 2)
	if len(parts[1]) < minDecimals {
		return parts[0] + "." + parts[1] + strings.Repeat("0", minDecimals-len(parts[1]))
	}
	return s
}

// RawBigIntToMicro 将链上原始 uint256 代币数额按合约 decimals 精确换算到 micro (10^6) 单位。
// 例如 BSC USDT (18 decimals) 会除以 10^12；TRON/Arbitrum/Polygon/Base USDT (6 decimals) 原值返回。
func RawBigIntToMicro(raw *big.Int, decimals int) (int64, error) {
	if raw == nil || raw.Sign() < 0 {
		return 0, fmt.Errorf("链上原始金额非法")
	}
	val := new(big.Int).Set(raw)
	if decimals > 6 {
		div := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals-6)), nil)
		// 四舍五入到最近的 micro 单位，避免 18 位精度尾部极小尘埃导致匹配偏差
		half := new(big.Int).Rsh(div, 1)
		val.Add(val, half)
		val.Div(val, div)
	} else if decimals < 6 {
		mul := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(6-decimals)), nil)
		val.Mul(val, mul)
	}
	if !val.IsInt64() {
		return 0, fmt.Errorf("换算后的金额超出 int64 范围")
	}
	return val.Int64(), nil
}
