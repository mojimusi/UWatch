package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mojimusi/UWatch/internal/model"
)

// Multicall3Address 是全系主流 EVM 链的确定性 Multicall3 官方合约地址。
const Multicall3Address = "0xcA11bde05977b3631167028862bE2a173976CA11"

// Config 是 uwatch 服务总配置。
type Config struct {
	Server       ServerConfig               `yaml:"server"`
	Database     DatabaseConfig             `yaml:"database"`
	Order        OrderDefaultsConfig        `yaml:"order"`
	Checkout     CheckoutConfig             `yaml:"checkout"`
	Telegram     TelegramConfig             `yaml:"telegram"`
	Chains       map[string]*ChainConfig    `yaml:"chains"`
	WalletGroups []WalletGroupSeedConfig    `yaml:"wallet_groups"`
	Addresses    []WalletAddressSeedConfig  `yaml:"addresses"`
	Apps         []AppSeedConfig            `yaml:"apps"`
}

// ServerConfig HTTP 服务配置。
type ServerConfig struct {
	Listen        string `yaml:"listen"`
	PublicBaseURL string `yaml:"public_base_url"`
	AdminToken    string `yaml:"admin_token"` // 管理接口 Bearer Token
	EnableBEpusdt bool   `yaml:"enable_bepusdt_compat"`
}

// DatabaseConfig SQLite 存储配置。
type DatabaseConfig struct {
	Path string `yaml:"path"`
}

// OrderDefaultsConfig 订单全局默认参数。
type OrderDefaultsConfig struct {
	TTLSeconds              int64  `yaml:"ttl_seconds"`                // 订单待支付超时时间（默认 900s = 15m）
	GraceSeconds            int64  `yaml:"grace_seconds"`              // 超时宽限期（默认 900s，迟付仍捕获并通知人工补单）
	ClockSkewSeconds        int64  `yaml:"clock_skew_seconds"`         // 链上时间戳早于下单时间的允许偏差（默认 120s）
	LargeAmountThresholdUSD string `yaml:"large_amount_threshold_usd"` // 大额自动强校验确认数门槛（默认 "500"）
	AutoAcceptOverpaid      bool   `yaml:"auto_accept_overpaid"`       // 多付时是否自动视为已支付（默认 false，交由人工审批）
}

// CheckoutConfig 托管收银台配置（可选开关，支持自定义目录覆盖内置模板）。
type CheckoutConfig struct {
	Enabled         bool   `yaml:"enabled"`
	CustomDir       string `yaml:"custom_dir"` // 若配置，优先从该目录加载 checkout.html 方便深度定制
	DefaultBrand    string `yaml:"default_brand"`
	DefaultTheme    string `yaml:"default_theme"` // light / dark / auto
	DefaultAccent   string `yaml:"default_accent"`
}

// TelegramConfig Telegram Bot 管理与告警配置。
type TelegramConfig struct {
	Enabled             bool    `yaml:"enabled"`
	BotToken            string  `yaml:"bot_token"`
	AdminChatIDs        []int64 `yaml:"admin_chat_ids"`         // 允许执行管理命令与一键补单的管理员 chat_id
	DefaultNotifyChatID string  `yaml:"default_notify_chat_id"` // 默认到账/告警通知目标
	APIBase             string  `yaml:"api_base"`               // 默认 https://api.telegram.org，可配反代
	AlertThrottleSec    int64   `yaml:"alert_throttle_seconds"` // 节点 429 告警节流周期（默认 300s）
}

// RPCProviderConfig 单个上游 RPC 账号/节点配置（支持独立 Key、独立限流与独立跨度限制）。
type RPCProviderConfig struct {
	Name            string            `yaml:"name"`
	URL             string            `yaml:"url"`
	Headers         map[string]string `yaml:"headers"`           // 例如 TRON-PRO-API-KEY
	RPSLimit        float64           `yaml:"rps_limit"`         // 本地 Token Bucket 限流（0 表示默认 5 req/s）
	MaxBlockRange   int64             `yaml:"max_block_range"`   // 单次 eth_getLogs 最大块跨度（0 表示默认 10）
	CooldownSeconds int64             `yaml:"cooldown_seconds"`  // 命中 429/报错后的基础冷却秒数（默认 45s）
	TimeoutSeconds  int64             `yaml:"timeout_seconds"`   // 单请求超时秒数（默认 8s）
	Weight          int               `yaml:"weight"`
}

// TokenConfig 链上受信任代币白名单定义。
type TokenConfig struct {
	Symbol      string `yaml:"symbol"`
	Contract    string `yaml:"contract"`     // 原始合约地址（TRON Base58 或 EVM 0x）
	ContractHex string `yaml:"contract_hex"` // 标准化 20-byte 0x hex（加载时自动补齐）
	Decimals    int    `yaml:"decimals"`
}

// ChainConfig 单条链监听与三层节点池配置。
type ChainConfig struct {
	Enabled             bool                  `yaml:"enabled"`
	Type                string                `yaml:"type"` // evm / tron
	DisplayName         string                `yaml:"display_name"`
	ExplorerTxURL       string                `yaml:"explorer_tx_url"`
	Multicall3          string                `yaml:"multicall3"`
	BlockTimeMS         int64                 `yaml:"block_time_ms"`           // 出块毫秒数，用于首次回溯估算
	PollIntervalSec     int64                 `yaml:"poll_interval_seconds"`   // 有单时 balanceOf 预检周期（默认 5s）
	FallbackLogSec      int64                 `yaml:"fallback_log_seconds"`    // 兜底定向 eth_getLogs 周期（默认 90s）
	RequiredConfs       int64                 `yaml:"required_confirmations"`  // 默认确认块数
	LargeAmountConfs    int64                 `yaml:"large_amount_confirmations"`
	UseFinalizedTag     bool                  `yaml:"use_finalized_tag"`       // 大额或严格模式使用 finalized 标签
	Tokens              map[string]TokenConfig `yaml:"tokens"`
	BalanceRPCs         []RPCProviderConfig   `yaml:"balance_rpcs"`          // 第 1 层：免费公共节点轮询池（balanceOf/Multicall3）
	LogRPCs             []RPCProviderConfig   `yaml:"log_rpcs"`              // 第 2 层：小跨度定向 eth_getLogs 优先级池
	WideLogRPCs         []RPCProviderConfig   `yaml:"wide_log_rpcs"`         // 第 3 层：大跨度补扫池（如 NodeReal / TronGrid Pro）
	TronFullNodeRPCs    []RPCProviderConfig   `yaml:"tron_fullnode_rpcs"`    // TRON 专用：当 /jsonrpc 不可用时降级 /wallet/gettransactioninfobyblocknum
}

// WalletGroupSeedConfig 配置文件中的初始地址池分组。
type WalletGroupSeedConfig struct {
	GroupID     string `yaml:"group_id"`
	Name        string `yaml:"name"`
	Strategy    string `yaml:"strategy"`
	Description string `yaml:"description"`
}

// WalletAddressSeedConfig 配置文件中的初始收款地址。
type WalletAddressSeedConfig struct {
	GroupID       string `yaml:"group_id"`
	Chain         string `yaml:"chain"`
	Address       string `yaml:"address"`
	Label         string `yaml:"label"`
	Weight        int    `yaml:"weight"`
	DailyLimitUSD string `yaml:"daily_limit_usd"`
	MaxConcurrent int    `yaml:"max_concurrent"`
	Enabled       *bool  `yaml:"enabled"`
}

// AppSeedConfig 配置文件中的初始接入平台。
type AppSeedConfig struct {
	AppID           string `yaml:"app_id"`
	Name            string `yaml:"name"`
	APISecret       string `yaml:"api_secret"`
	BEpusdtToken    string `yaml:"bepusdt_token"`
	WalletGroupID   string `yaml:"wallet_group_id"`
	DefaultNotify   string `yaml:"default_notify_url"`
	DefaultRedirect string `yaml:"default_redirect_url"`
	TGChatID        string `yaml:"tg_chat_id"`
	MatchMode       string `yaml:"match_mode"`
	ToleranceUSD    string `yaml:"tolerance_usd"`
	AmountStepUSD   string `yaml:"amount_step_usd"`
	BrandName       string `yaml:"brand_name"`
	LogoURL         string `yaml:"logo_url"`
	Theme           string `yaml:"theme"`
	AccentHex       string `yaml:"accent_hex"`
	Enabled         *bool  `yaml:"enabled"`
}

// BuiltinChains 返回内置的 5 条主流公链官方 USDT/USDC 合约白名单与免费公共节点模板。
func BuiltinChains() map[string]*ChainConfig {
	return map[string]*ChainConfig{
		"tron": {
			Enabled:          true,
			Type:             "tron",
			DisplayName:      "TRON (TRC20)",
			ExplorerTxURL:    "https://tronscan.org/#/transaction/{tx}",
			BlockTimeMS:      3000,
			PollIntervalSec:  6,
			FallbackLogSec:   90,
			RequiredConfs:    1,
			LargeAmountConfs: 19,
			Tokens: map[string]TokenConfig{
				"USDT": {
					Symbol:      "USDT",
					Contract:    "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t",
					ContractHex: "0xa614f803b6fd780986a42c78ec9c7f77e6ded13c",
					Decimals:    6,
				},
				"USDC": {
					Symbol:      "USDC",
					Contract:    "TEkxiTehnzSmSe2XqrBj4w32RUN966rdz8",
					ContractHex: "0x3487b63d30b5b2c87fb7ffa8bcfade38eaac1abe",
					Decimals:    6,
				},
			},
			BalanceRPCs: []RPCProviderConfig{
				{Name: "tron-publicnode", URL: "https://tron-rpc.publicnode.com/jsonrpc", RPSLimit: 5, MaxBlockRange: 50, CooldownSeconds: 45, TimeoutSeconds: 8},
				{Name: "trongrid-public", URL: "https://api.trongrid.io/jsonrpc", RPSLimit: 2, MaxBlockRange: 50, CooldownSeconds: 60, TimeoutSeconds: 8},
			},
			LogRPCs: []RPCProviderConfig{
				{Name: "tron-publicnode", URL: "https://tron-rpc.publicnode.com/jsonrpc", RPSLimit: 3, MaxBlockRange: 50, CooldownSeconds: 45, TimeoutSeconds: 10},
				{Name: "trongrid-public", URL: "https://api.trongrid.io/jsonrpc", RPSLimit: 2, MaxBlockRange: 50, CooldownSeconds: 60, TimeoutSeconds: 10},
			},
			WideLogRPCs: []RPCProviderConfig{
				{Name: "trongrid-wide", URL: "https://api.trongrid.io/jsonrpc", RPSLimit: 1, MaxBlockRange: 500, CooldownSeconds: 60, TimeoutSeconds: 12},
			},
			TronFullNodeRPCs: []RPCProviderConfig{
				{Name: "trongrid-fullnode", URL: "https://api.trongrid.io", RPSLimit: 2, MaxBlockRange: 20, CooldownSeconds: 60, TimeoutSeconds: 10},
				{Name: "tron-publicnode-http", URL: "https://tron-rpc.publicnode.com", RPSLimit: 3, MaxBlockRange: 20, CooldownSeconds: 45, TimeoutSeconds: 10},
			},
		},
		"bsc": {
			Enabled:          true,
			Type:             "evm",
			DisplayName:      "BNB Smart Chain (BEP20)",
			ExplorerTxURL:    "https://bscscan.com/tx/{tx}",
			Multicall3:       Multicall3Address,
			BlockTimeMS:      750,
			PollIntervalSec:  5,
			FallbackLogSec:   90,
			RequiredConfs:    3,
			LargeAmountConfs: 15,
			Tokens: map[string]TokenConfig{
				"USDT": {
					Symbol:      "USDT",
					Contract:    "0x55d398326f99059ff775485246999027b3197955",
					ContractHex: "0x55d398326f99059ff775485246999027b3197955",
					Decimals:    18,
				},
				"USDC": {
					Symbol:      "USDC",
					Contract:    "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d",
					ContractHex: "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d",
					Decimals:    18,
				},
			},
			BalanceRPCs: []RPCProviderConfig{
				{Name: "bsc-blockrazor", URL: "https://bsc.blockrazor.xyz", RPSLimit: 8, MaxBlockRange: 10, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "bsc-bnbchain", URL: "https://bsc-dataseed.bnbchain.org", RPSLimit: 8, MaxBlockRange: 10, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "bsc-defibit", URL: "https://bsc-dataseed1.defibit.io", RPSLimit: 8, MaxBlockRange: 10, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "bsc-1rpc", URL: "https://1rpc.io/bnb", RPSLimit: 5, MaxBlockRange: 10, CooldownSeconds: 45, TimeoutSeconds: 6},
			},
			LogRPCs: []RPCProviderConfig{
				{Name: "bsc-blockrazor", URL: "https://bsc.blockrazor.xyz", RPSLimit: 5, MaxBlockRange: 10, CooldownSeconds: 45, TimeoutSeconds: 8},
				{Name: "bsc-1rpc", URL: "https://1rpc.io/bnb", RPSLimit: 4, MaxBlockRange: 10, CooldownSeconds: 45, TimeoutSeconds: 8},
			},
			WideLogRPCs: []RPCProviderConfig{
				{Name: "bsc-publicnode", URL: "https://bsc-rpc.publicnode.com", RPSLimit: 3, MaxBlockRange: 500, CooldownSeconds: 60, TimeoutSeconds: 10},
			},
		},
		"arbitrum": {
			Enabled:          true,
			Type:             "evm",
			DisplayName:      "Arbitrum One",
			ExplorerTxURL:    "https://arbiscan.io/tx/{tx}",
			Multicall3:       Multicall3Address,
			BlockTimeMS:      250,
			PollIntervalSec:  5,
			FallbackLogSec:   90,
			RequiredConfs:    4,
			LargeAmountConfs: 20,
			Tokens: map[string]TokenConfig{
				"USDT": {
					Symbol:      "USDT",
					Contract:    "0xfd086bc7cd5c481dcc9c85ebe478a1c0b69fcbb9",
					ContractHex: "0xfd086bc7cd5c481dcc9c85ebe478a1c0b69fcbb9",
					Decimals:    6,
				},
				"USDC": {
					Symbol:      "USDC",
					Contract:    "0xaf88d065e77c8cc2239327c5edb3a432268e5831",
					ContractHex: "0xaf88d065e77c8cc2239327c5edb3a432268e5831",
					Decimals:    6,
				},
			},
			BalanceRPCs: []RPCProviderConfig{
				{Name: "arb-official", URL: "https://arb1.arbitrum.io/rpc", RPSLimit: 8, MaxBlockRange: 200, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "arb-publicnode", URL: "https://arbitrum-one-rpc.publicnode.com", RPSLimit: 8, MaxBlockRange: 500, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "arb-1rpc", URL: "https://1rpc.io/arb", RPSLimit: 5, MaxBlockRange: 100, CooldownSeconds: 45, TimeoutSeconds: 6},
			},
			LogRPCs: []RPCProviderConfig{
				{Name: "arb-publicnode", URL: "https://arbitrum-one-rpc.publicnode.com", RPSLimit: 5, MaxBlockRange: 500, CooldownSeconds: 45, TimeoutSeconds: 8},
				{Name: "arb-official", URL: "https://arb1.arbitrum.io/rpc", RPSLimit: 4, MaxBlockRange: 200, CooldownSeconds: 45, TimeoutSeconds: 8},
			},
			WideLogRPCs: []RPCProviderConfig{
				{Name: "arb-publicnode-wide", URL: "https://arbitrum-one-rpc.publicnode.com", RPSLimit: 3, MaxBlockRange: 1000, CooldownSeconds: 60, TimeoutSeconds: 10},
			},
		},
		"polygon": {
			Enabled:          true,
			Type:             "evm",
			DisplayName:      "Polygon PoS",
			ExplorerTxURL:    "https://polygonscan.com/tx/{tx}",
			Multicall3:       Multicall3Address,
			BlockTimeMS:      2000,
			PollIntervalSec:  6,
			FallbackLogSec:   90,
			RequiredConfs:    5,
			LargeAmountConfs: 32,
			Tokens: map[string]TokenConfig{
				"USDT": {
					Symbol:      "USDT",
					Contract:    "0xc2132d05d31c914a87c6611c10748aeb04b58e8f",
					ContractHex: "0xc2132d05d31c914a87c6611c10748aeb04b58e8f",
					Decimals:    6,
				},
				"USDC": {
					Symbol:      "USDC",
					Contract:    "0x3c499c542cef5e3811e1192ce70d8cc03d5c3359",
					ContractHex: "0x3c499c542cef5e3811e1192ce70d8cc03d5c3359",
					Decimals:    6,
				},
			},
			BalanceRPCs: []RPCProviderConfig{
				{Name: "polygon-publicnode", URL: "https://polygon-bor-rpc.publicnode.com", RPSLimit: 8, MaxBlockRange: 500, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "polygon-1rpc", URL: "https://1rpc.io/matic", RPSLimit: 5, MaxBlockRange: 100, CooldownSeconds: 45, TimeoutSeconds: 6},
			},
			LogRPCs: []RPCProviderConfig{
				{Name: "polygon-publicnode", URL: "https://polygon-bor-rpc.publicnode.com", RPSLimit: 5, MaxBlockRange: 500, CooldownSeconds: 45, TimeoutSeconds: 8},
				{Name: "polygon-1rpc", URL: "https://1rpc.io/matic", RPSLimit: 4, MaxBlockRange: 100, CooldownSeconds: 45, TimeoutSeconds: 8},
			},
			WideLogRPCs: []RPCProviderConfig{
				{Name: "polygon-publicnode-wide", URL: "https://polygon-bor-rpc.publicnode.com", RPSLimit: 3, MaxBlockRange: 1000, CooldownSeconds: 60, TimeoutSeconds: 10},
			},
		},
		"base": {
			Enabled:          true,
			Type:             "evm",
			DisplayName:      "Base Mainnet",
			ExplorerTxURL:    "https://basescan.org/tx/{tx}",
			Multicall3:       Multicall3Address,
			BlockTimeMS:      2000,
			PollIntervalSec:  6,
			FallbackLogSec:   90,
			RequiredConfs:    3,
			LargeAmountConfs: 15,
			Tokens: map[string]TokenConfig{
				"USDC": {
					Symbol:      "USDC",
					Contract:    "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
					ContractHex: "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
					Decimals:    6,
				},
				"USDT": {
					Symbol:      "USDT",
					Contract:    "0xfde4c96c8593536e31f229ea8f37b2ada2699bb2",
					ContractHex: "0xfde4c96c8593536e31f229ea8f37b2ada2699bb2",
					Decimals:    6,
				},
			},
			BalanceRPCs: []RPCProviderConfig{
				{Name: "base-official", URL: "https://mainnet.base.org", RPSLimit: 8, MaxBlockRange: 200, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "base-publicnode", URL: "https://base-rpc.publicnode.com", RPSLimit: 8, MaxBlockRange: 500, CooldownSeconds: 45, TimeoutSeconds: 6},
				{Name: "base-1rpc", URL: "https://1rpc.io/base", RPSLimit: 5, MaxBlockRange: 100, CooldownSeconds: 45, TimeoutSeconds: 6},
			},
			LogRPCs: []RPCProviderConfig{
				{Name: "base-publicnode", URL: "https://base-rpc.publicnode.com", RPSLimit: 5, MaxBlockRange: 500, CooldownSeconds: 45, TimeoutSeconds: 8},
				{Name: "base-official", URL: "https://mainnet.base.org", RPSLimit: 4, MaxBlockRange: 200, CooldownSeconds: 45, TimeoutSeconds: 8},
			},
			WideLogRPCs: []RPCProviderConfig{
				{Name: "base-publicnode-wide", URL: "https://base-rpc.publicnode.com", RPSLimit: 3, MaxBlockRange: 1000, CooldownSeconds: 60, TimeoutSeconds: 10},
			},
		},
	}
}

// DefaultConfig 返回开箱即用的默认配置。
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Listen:        ":8088",
			PublicBaseURL: "http://127.0.0.1:8088",
			EnableBEpusdt: true,
		},
		Database: DatabaseConfig{
			Path: "./data/uwatch.db",
		},
		Order: OrderDefaultsConfig{
			TTLSeconds:              900,
			GraceSeconds:            900,
			ClockSkewSeconds:        120,
			LargeAmountThresholdUSD: "500",
			AutoAcceptOverpaid:      false,
		},
		Checkout: CheckoutConfig{
			Enabled:       true,
			DefaultBrand:  "UWatch Pay",
			DefaultTheme:  "auto",
			DefaultAccent: "#10b981",
		},
		Telegram: TelegramConfig{
			Enabled:          false,
			APIBase:          "https://api.telegram.org",
			AlertThrottleSec: 300,
		},
		Chains: BuiltinChains(),
	}
}

// Load 从 YAML 文件加载配置并合并内置默认链、环境变量覆盖与基础合法性检查。
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取配置文件失败 (%s): %w", path, err)
		}
		var userCfg Config
		if err := yaml.Unmarshal(raw, &userCfg); err != nil {
			return nil, fmt.Errorf("解析 YAML 配置失败: %w", err)
		}
		mergeConfig(cfg, &userCfg)
	}

	applyEnvOverrides(cfg)
	if err := cfg.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func mergeConfig(dst, src *Config) {
	if src.Server.Listen != "" {
		dst.Server.Listen = src.Server.Listen
	}
	if src.Server.PublicBaseURL != "" {
		dst.Server.PublicBaseURL = src.Server.PublicBaseURL
	}
	if src.Server.AdminToken != "" {
		dst.Server.AdminToken = src.Server.AdminToken
	}
	// EnableBEpusdt 允许显式配置（默认 true，如果 YAML 里提供了 server 字段按需覆盖）
	if src.Server.Listen != "" || src.Server.AdminToken != "" || src.Server.PublicBaseURL != "" {
		dst.Server.EnableBEpusdt = src.Server.EnableBEpusdt
	}

	if src.Database.Path != "" {
		dst.Database.Path = src.Database.Path
	}

	if src.Order.TTLSeconds > 0 {
		dst.Order.TTLSeconds = src.Order.TTLSeconds
	}
	if src.Order.GraceSeconds > 0 {
		dst.Order.GraceSeconds = src.Order.GraceSeconds
	}
	if src.Order.ClockSkewSeconds > 0 {
		dst.Order.ClockSkewSeconds = src.Order.ClockSkewSeconds
	}
	if src.Order.LargeAmountThresholdUSD != "" {
		dst.Order.LargeAmountThresholdUSD = src.Order.LargeAmountThresholdUSD
	}
	dst.Order.AutoAcceptOverpaid = src.Order.AutoAcceptOverpaid

	if src.Checkout.CustomDir != "" {
		dst.Checkout.CustomDir = src.Checkout.CustomDir
	}
	if src.Checkout.DefaultBrand != "" {
		dst.Checkout.DefaultBrand = src.Checkout.DefaultBrand
	}
	if src.Checkout.DefaultTheme != "" {
		dst.Checkout.DefaultTheme = src.Checkout.DefaultTheme
	}
	if src.Checkout.DefaultAccent != "" {
		dst.Checkout.DefaultAccent = src.Checkout.DefaultAccent
	}
	// 若用户配置了 checkout 段落，遵循其开关
	if src.Checkout.DefaultBrand != "" || src.Checkout.CustomDir != "" || src.Checkout.DefaultTheme != "" {
		dst.Checkout.Enabled = src.Checkout.Enabled
	}

	if src.Telegram.BotToken != "" || len(src.Telegram.AdminChatIDs) > 0 || src.Telegram.Enabled {
		dst.Telegram.Enabled = src.Telegram.Enabled
		if src.Telegram.BotToken != "" {
			dst.Telegram.BotToken = src.Telegram.BotToken
		}
		if len(src.Telegram.AdminChatIDs) > 0 {
			dst.Telegram.AdminChatIDs = src.Telegram.AdminChatIDs
		}
		if src.Telegram.DefaultNotifyChatID != "" {
			dst.Telegram.DefaultNotifyChatID = src.Telegram.DefaultNotifyChatID
		}
		if src.Telegram.APIBase != "" {
			dst.Telegram.APIBase = src.Telegram.APIBase
		}
		if src.Telegram.AlertThrottleSec > 0 {
			dst.Telegram.AlertThrottleSec = src.Telegram.AlertThrottleSec
		}
	}

	for name, chainSrc := range src.Chains {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || chainSrc == nil {
			continue
		}
		base, exists := dst.Chains[key]
		if !exists {
			dst.Chains[key] = chainSrc
			continue
		}
		base.Enabled = chainSrc.Enabled
		if chainSrc.Type != "" {
			base.Type = chainSrc.Type
		}
		if chainSrc.DisplayName != "" {
			base.DisplayName = chainSrc.DisplayName
		}
		if chainSrc.ExplorerTxURL != "" {
			base.ExplorerTxURL = chainSrc.ExplorerTxURL
		}
		if chainSrc.Multicall3 != "" {
			base.Multicall3 = chainSrc.Multicall3
		}
		if chainSrc.BlockTimeMS > 0 {
			base.BlockTimeMS = chainSrc.BlockTimeMS
		}
		if chainSrc.PollIntervalSec > 0 {
			base.PollIntervalSec = chainSrc.PollIntervalSec
		}
		if chainSrc.FallbackLogSec > 0 {
			base.FallbackLogSec = chainSrc.FallbackLogSec
		}
		if chainSrc.RequiredConfs > 0 {
			base.RequiredConfs = chainSrc.RequiredConfs
		}
		if chainSrc.LargeAmountConfs > 0 {
			base.LargeAmountConfs = chainSrc.LargeAmountConfs
		}
		if chainSrc.UseFinalizedTag {
			base.UseFinalizedTag = true
		}
		if len(chainSrc.Tokens) > 0 {
			if base.Tokens == nil {
				base.Tokens = map[string]TokenConfig{}
			}
			for sym, tok := range chainSrc.Tokens {
				base.Tokens[strings.ToUpper(sym)] = tok
			}
		}
		if len(chainSrc.BalanceRPCs) > 0 {
			base.BalanceRPCs = chainSrc.BalanceRPCs
		}
		if len(chainSrc.LogRPCs) > 0 {
			base.LogRPCs = chainSrc.LogRPCs
		}
		if len(chainSrc.WideLogRPCs) > 0 {
			base.WideLogRPCs = chainSrc.WideLogRPCs
		}
		if len(chainSrc.TronFullNodeRPCs) > 0 {
			base.TronFullNodeRPCs = chainSrc.TronFullNodeRPCs
		}
	}

	if len(src.WalletGroups) > 0 {
		dst.WalletGroups = src.WalletGroups
	}
	if len(src.Addresses) > 0 {
		dst.Addresses = src.Addresses
	}
	if len(src.Apps) > 0 {
		dst.Apps = src.Apps
	}
}

func applyEnvOverrides(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("UWATCH_LISTEN")); v != "" {
		cfg.Server.Listen = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_PUBLIC_BASE_URL")); v != "" {
		cfg.Server.PublicBaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_ADMIN_TOKEN")); v != "" {
		cfg.Server.AdminToken = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_DB_PATH")); v != "" {
		cfg.Database.Path = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_TG_BOT_TOKEN")); v != "" {
		cfg.Telegram.BotToken = v
		cfg.Telegram.Enabled = true
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_TG_NOTIFY_CHAT_ID")); v != "" {
		cfg.Telegram.DefaultNotifyChatID = v
	}
}

// NormalizeAndValidate 规范化配置并检查基础错误。
func (c *Config) NormalizeAndValidate() error {
	c.Server.PublicBaseURL = strings.TrimRight(strings.TrimSpace(c.Server.PublicBaseURL), "/")
	if c.Server.Listen == "" {
		c.Server.Listen = ":8088"
	}
	if c.Order.TTLSeconds < 60 {
		c.Order.TTLSeconds = 900
	}
	if c.Order.GraceSeconds < 0 {
		c.Order.GraceSeconds = 0
	}
	if c.Order.ClockSkewSeconds <= 0 {
		c.Order.ClockSkewSeconds = 120
	}
	if c.Telegram.APIBase == "" {
		c.Telegram.APIBase = "https://api.telegram.org"
	}
	c.Telegram.APIBase = strings.TrimRight(c.Telegram.APIBase, "/")
	if c.Telegram.AlertThrottleSec <= 0 {
		c.Telegram.AlertThrottleSec = 300
	}

	if _, err := c.LargeAmountThresholdMicro(); err != nil {
		return fmt.Errorf("large_amount_threshold_usd 配置非法: %w", err)
	}

	for name, ch := range c.Chains {
		ch.Type = strings.ToLower(strings.TrimSpace(ch.Type))
		if ch.Type == "" {
			if name == "tron" {
				ch.Type = "tron"
			} else {
				ch.Type = "evm"
			}
		}
		if ch.PollIntervalSec <= 0 {
			ch.PollIntervalSec = 5
		}
		if ch.FallbackLogSec <= 0 {
			ch.FallbackLogSec = 90
		}
		if ch.BlockTimeMS <= 0 {
			ch.BlockTimeMS = 1000
		}
		if ch.RequiredConfs <= 0 {
			ch.RequiredConfs = 1
		}
		if ch.LargeAmountConfs < ch.RequiredConfs {
			ch.LargeAmountConfs = ch.RequiredConfs
		}
		if len(ch.LogRPCs) == 0 {
			ch.LogRPCs = ch.BalanceRPCs
		}
		if len(ch.WideLogRPCs) == 0 {
			ch.WideLogRPCs = ch.LogRPCs
		}
		for sym, tok := range ch.Tokens {
			tok.Symbol = strings.ToUpper(strings.TrimSpace(sym))
			if tok.ContractHex == "" && strings.HasPrefix(strings.ToLower(tok.Contract), "0x") {
				tok.ContractHex = strings.ToLower(strings.TrimSpace(tok.Contract))
			} else {
				tok.ContractHex = strings.ToLower(strings.TrimSpace(tok.ContractHex))
			}
			ch.Tokens[tok.Symbol] = tok
		}
	}
	return nil
}

// LargeAmountThresholdMicro 返回大额确认门槛（micro 单位）。
func (c *Config) LargeAmountThresholdMicro() (int64, error) {
	if strings.TrimSpace(c.Order.LargeAmountThresholdUSD) == "" {
		return 500 * model.AmountScale, nil
	}
	return model.ParseAmountMicro(c.Order.LargeAmountThresholdUSD)
}

// FindToken 按链名与代币符号查询白名单代币规格。
func (c *Config) FindToken(chainName, symbol string) (*ChainConfig, TokenConfig, bool) {
	ch, ok := c.Chains[strings.ToLower(strings.TrimSpace(chainName))]
	if !ok || !ch.Enabled {
		return nil, TokenConfig{}, false
	}
	tok, ok := ch.Tokens[strings.ToUpper(strings.TrimSpace(symbol))]
	if !ok {
		return ch, TokenConfig{}, false
	}
	return ch, tok, true
}
