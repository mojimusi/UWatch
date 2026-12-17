package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mojimusi/UWatch/internal/model"
)

// Multicall3Address 是全系主流 EVM 链的确定性 Multicall3 官方合约地址。
const Multicall3Address = "0xcA11bde05977b3631167028862bE2a173976CA11"

// SimpleConfig 是面向用户的极简扁平 YAML 配置（单站 10 行即可运行，多平台按需加 apps）。
type SimpleConfig struct {
	Listen      string              `yaml:"listen"`        // 默认 ":8088"
	PublicURL   string              `yaml:"public_url"`    // 对外域名，用于拼收银台与二维码链接
	Secret      string              `yaml:"secret"`        // 全局主密钥（单站模式下同时用于 API / Webhook / BEpusdt / Admin）
	AdminToken  string              `yaml:"admin_token"`   // 可选独立管理密钥（留空自动复用 secret）
	DBPath      string              `yaml:"db_path"`       // 默认 "./data/uwatch.db"
	NotifyURL   string              `yaml:"notify_url"`    // 可选：单站默认 Webhook 回调地址
	RedirectURL string              `yaml:"redirect_url"`  // 可选：支付成功跳转地址
	TTL            int64               `yaml:"ttl"`             // 可选：订单超时秒数，默认 900（15 分钟）
	CNYRate        string              `yaml:"cny_rate"`        // 可选：USDT/CNY 固定汇率（如 "6.8"）；留空则自动拉取实时汇率并缓存 10 分钟
	Tolerance      string              `yaml:"tolerance"`       // 可选：差不多金额容差如 "0.05"（[应付-0.05, 应付+0.05) 自动算成功），留空为精确匹配
	AcceptOverpaid bool                `yaml:"accept_overpaid"` // 可选：多付超出容差时是否直接算支付成功（默认 false，推 TG 人工点确认）
	Checkout       *bool               `yaml:"checkout"`        // 可选：是否开启内置收银台，默认 true
	CheckoutDir string              `yaml:"checkout_dir"`  // 可选：外部目录含 checkout.html 覆盖内置模板
	Brand       string              `yaml:"brand"`         // 可选：收银台名称，默认 "UWatch Pay"
	Theme       string              `yaml:"theme"`         // 可选：light / dark / auto
	BEpusdt     *bool               `yaml:"bepusdt"`       // 可选：是否开启 BEpusdt/Epusdt 兼容路由，默认 true

	// 多地址轮询池：按链直接写地址列表即可（tron / bsc / arbitrum / polygon / base）
	Wallets map[string][]string `yaml:"wallets"`

	// Telegram 通知与管理 Bot：只需填这两行即可生效！
	TGToken  string `yaml:"tg_token"`
	TGChatID string `yaml:"tg_chat_id"` // 单个 ID 或逗号分隔多个管理员 ID（第一个同时作为默认通知目标）

	// 多账号防 429 极简加速：直接填多个免费 Key 或 RPC URL，底层自动编排进三层防 429 池
	TronGridKeys []string            `yaml:"trongrid_keys"` // 例：["key1", "key2"]
	RPCs         map[string][]string `yaml:"rpcs"`          // 例：{ bsc: ["https://bsc-mainnet.nodereal.io/v1/..."] }

	// 可选：多平台接入（单站完全不用写，自动生成 default 平台）
	Apps map[string]SimpleAppConfig `yaml:"apps"`
}

// SimpleAppConfig 多平台模式下的极简单平台配置（3~4 行搞定，无需分组概念）。
type SimpleAppConfig struct {
	Name        string              `yaml:"name"`         // 可选，默认同 map key
	Secret      string              `yaml:"secret"`       // 该平台 API / Webhook / BEpusdt 密钥
	NotifyURL   string              `yaml:"notify_url"`   // 该平台回调 URL
	RedirectURL string              `yaml:"redirect_url"` // 可选
	TGChatID    string              `yaml:"tg_chat_id"`   // 可选：该平台专属通知群/私聊
	Tolerance   string              `yaml:"tolerance"`    // 可选：如 "0.05"
	Brand       string              `yaml:"brand"`        // 可选：白标收银台名称
	LogoURL     string              `yaml:"logo_url"`     // 可选
	Theme       string              `yaml:"theme"`        // 可选：light / dark / auto
	Accent      string              `yaml:"accent"`       // 可选：主色如 #10b981
	Wallets     map[string][]string `yaml:"wallets"`      // 可选：不写自动共享全局 wallets；写了则该平台独占这套地址！
}

// ===== 以下为内部运行期标准化结构（由 SimpleConfig 自动展开，用户无需关心） =====

type Config struct {
	Server       ServerConfig              `yaml:"-"`
	Database     DatabaseConfig            `yaml:"-"`
	Order        OrderDefaultsConfig       `yaml:"-"`
	Checkout     CheckoutConfig            `yaml:"-"`
	Telegram     TelegramConfig            `yaml:"-"`
	Chains       map[string]*ChainConfig   `yaml:"-"`
	WalletGroups []WalletGroupSeedConfig   `yaml:"-"`
	Addresses    []WalletAddressSeedConfig `yaml:"-"`
	Apps         []AppSeedConfig           `yaml:"-"`
}

type ServerConfig struct {
	Listen        string
	PublicBaseURL string
	AdminToken    string
	EnableBEpusdt bool
}

type DatabaseConfig struct {
	Path string
}

type OrderDefaultsConfig struct {
	TTLSeconds              int64
	GraceSeconds            int64
	ClockSkewSeconds        int64
	LargeAmountThresholdUSD string
	AutoAcceptOverpaid      bool
	CNYRate                 float64 // >0 表示固定 USDT/CNY 汇率，0 表示自动三源实时拉取并缓存 10 分钟
}

type CheckoutConfig struct {
	Enabled       bool
	CustomDir     string
	DefaultBrand  string
	DefaultTheme  string
	DefaultAccent string
}

type TelegramConfig struct {
	Enabled             bool
	BotToken            string
	AdminChatIDs        []int64
	DefaultNotifyChatID string
	APIBase             string
	AlertThrottleSec    int64
}

type RPCProviderConfig struct {
	Name            string
	URL             string
	Headers         map[string]string
	RPSLimit        float64
	MaxBlockRange   int64
	CooldownSeconds int64
	TimeoutSeconds  int64
	Weight          int
}

type TokenConfig struct {
	Symbol      string
	Contract    string
	ContractHex string
	Decimals    int
}

type ChainConfig struct {
	Enabled          bool
	Type             string
	DisplayName      string
	ExplorerTxURL    string
	Multicall3       string
	BlockTimeMS      int64
	PollIntervalSec  int64
	FallbackLogSec   int64
	RequiredConfs    int64
	LargeAmountConfs int64
	UseFinalizedTag  bool
	Tokens           map[string]TokenConfig
	BalanceRPCs      []RPCProviderConfig
	LogRPCs          []RPCProviderConfig
	WideLogRPCs      []RPCProviderConfig
	TronFullNodeRPCs []RPCProviderConfig
}

type WalletGroupSeedConfig struct {
	GroupID     string
	Name        string
	Strategy    string
	Description string
}

type WalletAddressSeedConfig struct {
	GroupID       string
	Chain         string
	Address       string
	Label         string
	Weight        int
	DailyLimitUSD string
	MaxConcurrent int
	Enabled       *bool
}

type AppSeedConfig struct {
	AppID           string
	Name            string
	APISecret       string
	BEpusdtToken    string
	WalletGroupID   string
	DefaultNotify   string
	DefaultRedirect string
	TGChatID        string
	MatchMode       string
	ToleranceUSD    string
	AmountStepUSD   string
	BrandName       string
	LogoURL         string
	Theme           string
	AccentHex       string
	Enabled         *bool
}

// BuiltinChains 返回内置 5 条主流公链官方合约白名单与免费公共节点模板。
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
				"USDT": {Symbol: "USDT", Contract: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", ContractHex: "0xa614f803b6fd780986a42c78ec9c7f77e6ded13c", Decimals: 6},
				"USDC": {Symbol: "USDC", Contract: "TEkxiTehnzSmSe2XqrBj4w32RUN966rdz8", ContractHex: "0x3487b63d30b5b2c87fb7ffa8bcfade38eaac1abe", Decimals: 6},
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
				"USDT": {Symbol: "USDT", Contract: "0x55d398326f99059ff775485246999027b3197955", ContractHex: "0x55d398326f99059ff775485246999027b3197955", Decimals: 18},
				"USDC": {Symbol: "USDC", Contract: "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d", ContractHex: "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d", Decimals: 18},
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
				"USDT": {Symbol: "USDT", Contract: "0xfd086bc7cd5c481dcc9c85ebe478a1c0b69fcbb9", ContractHex: "0xfd086bc7cd5c481dcc9c85ebe478a1c0b69fcbb9", Decimals: 6},
				"USDC": {Symbol: "USDC", Contract: "0xaf88d065e77c8cc2239327c5edb3a432268e5831", ContractHex: "0xaf88d065e77c8cc2239327c5edb3a432268e5831", Decimals: 6},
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
				"USDT": {Symbol: "USDT", Contract: "0xc2132d05d31c914a87c6611c10748aeb04b58e8f", ContractHex: "0xc2132d05d31c914a87c6611c10748aeb04b58e8f", Decimals: 6},
				"USDC": {Symbol: "USDC", Contract: "0x3c499c542cef5e3811e1192ce70d8cc03d5c3359", ContractHex: "0x3c499c542cef5e3811e1192ce70d8cc03d5c3359", Decimals: 6},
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
				"USDC": {Symbol: "USDC", Contract: "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913", ContractHex: "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913", Decimals: 6},
				"USDT": {Symbol: "USDT", Contract: "0xfde4c96c8593536e31f229ea8f37b2ada2699bb2", ContractHex: "0xfde4c96c8593536e31f229ea8f37b2ada2699bb2", Decimals: 6},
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

// DefaultConfig 返回开箱即用的内部默认配置。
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

// Load 加载极简 YAML 配置与环境变量，并自动展开为完整的三层 RPC 池、多地址池与多平台内部模型。
func Load(path string) (*Config, error) {
	var simple SimpleConfig
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取配置文件失败 (%s): %w", path, err)
		}
		if err := yaml.Unmarshal(raw, &simple); err != nil {
			return nil, fmt.Errorf("解析 YAML 配置失败: %w", err)
		}
	}
	applyEnvToSimple(&simple)
	return BuildFromSimple(&simple)
}

// BuildFromSimple 将极简配置无损展开为运行期完整 Config（供测试与启动入口共用）。
func BuildFromSimple(s *SimpleConfig) (*Config, error) {
	cfg := DefaultConfig()

	if strings.TrimSpace(s.Listen) != "" {
		cfg.Server.Listen = strings.TrimSpace(s.Listen)
	}
	if strings.TrimSpace(s.PublicURL) != "" {
		cfg.Server.PublicBaseURL = strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
	}
	if strings.TrimSpace(s.AdminToken) != "" {
		cfg.Server.AdminToken = strings.TrimSpace(s.AdminToken)
	} else if strings.TrimSpace(s.Secret) != "" {
		// 极简原则：未单独配 admin_token 时直接复用主 secret
		cfg.Server.AdminToken = strings.TrimSpace(s.Secret)
	}
	if s.BEpusdt != nil {
		cfg.Server.EnableBEpusdt = *s.BEpusdt
	}
	if strings.TrimSpace(s.DBPath) != "" {
		cfg.Database.Path = strings.TrimSpace(s.DBPath)
	}
	if s.TTL > 0 {
		cfg.Order.TTLSeconds = s.TTL
	}
	if strings.TrimSpace(s.CNYRate) != "" {
		r, err := strconv.ParseFloat(strings.TrimSpace(s.CNYRate), 64)
		if err != nil || r <= 0 {
			return nil, fmt.Errorf("cny_rate 配置非法（须为正数，如 6.8）: %s", s.CNYRate)
		}
		cfg.Order.CNYRate = r
	}
	cfg.Order.AutoAcceptOverpaid = s.AcceptOverpaid
	if s.Checkout != nil {
		cfg.Checkout.Enabled = *s.Checkout
	}
	if strings.TrimSpace(s.CheckoutDir) != "" {
		cfg.Checkout.CustomDir = strings.TrimSpace(s.CheckoutDir)
	}
	if strings.TrimSpace(s.Brand) != "" {
		cfg.Checkout.DefaultBrand = strings.TrimSpace(s.Brand)
	}
	if strings.TrimSpace(s.Theme) != "" {
		cfg.Checkout.DefaultTheme = strings.TrimSpace(s.Theme)
	}

	// Telegram 极简展开：填了 tg_token 自动启用，tg_chat_id 自动同时作为管理员与默认通知目标
	if strings.TrimSpace(s.TGToken) != "" {
		cfg.Telegram.Enabled = true
		cfg.Telegram.BotToken = strings.TrimSpace(s.TGToken)
		for _, part := range splitCSV(s.TGChatID) {
			if cfg.Telegram.DefaultNotifyChatID == "" {
				cfg.Telegram.DefaultNotifyChatID = part
			}
			if id, err := strconv.ParseInt(part, 10, 64); err == nil {
				cfg.Telegram.AdminChatIDs = append(cfg.Telegram.AdminChatIDs, id)
			}
		}
	}

	// 自动把用户填写的 trongrid_keys 注入 TRON 三层节点池 + FullNode 降级池（多账号防 429）
	if tronCfg, ok := cfg.Chains["tron"]; ok && len(s.TronGridKeys) > 0 {
		var keyLogNodes, keyWideNodes, keyFullNodes []RPCProviderConfig
		for idx, rawKey := range s.TronGridKeys {
			k := strings.TrimSpace(rawKey)
			if k == "" {
				continue
			}
			name := fmt.Sprintf("trongrid-key-%d", idx+1)
			hdr := map[string]string{"TRON-PRO-API-KEY": k}
			keyLogNodes = append(keyLogNodes, RPCProviderConfig{
				Name: name, URL: "https://api.trongrid.io/jsonrpc", Headers: hdr,
				RPSLimit: 4, MaxBlockRange: 100, CooldownSeconds: 45, TimeoutSeconds: 10,
			})
			keyWideNodes = append(keyWideNodes, RPCProviderConfig{
				Name: name + "-wide", URL: "https://api.trongrid.io/jsonrpc", Headers: hdr,
				RPSLimit: 2, MaxBlockRange: 1000, CooldownSeconds: 60, TimeoutSeconds: 12,
			})
			keyFullNodes = append(keyFullNodes, RPCProviderConfig{
				Name: name + "-fullnode", URL: "https://api.trongrid.io", Headers: hdr,
				RPSLimit: 4, MaxBlockRange: 25, CooldownSeconds: 45, TimeoutSeconds: 10,
			})
		}
		if len(keyLogNodes) > 0 {
			// 免费 PublicNode 优先，多账号 TronGrid Key 紧随其后轮转兜底
			tronCfg.BalanceRPCs = append([]RPCProviderConfig{tronCfg.BalanceRPCs[0]}, keyLogNodes...)
			tronCfg.LogRPCs = append([]RPCProviderConfig{tronCfg.LogRPCs[0]}, keyLogNodes...)
			tronCfg.WideLogRPCs = append(keyWideNodes, tronCfg.WideLogRPCs...)
			tronCfg.TronFullNodeRPCs = append(keyFullNodes, tronCfg.TronFullNodeRPCs...)
		}
	}

	// 自动把用户追加的 rpcs.<chain> 注入对应链节点池（免费公共节点优先，用户付费/专属节点自动作为日志与大跨度主力兜底）
	for chainName, urls := range s.RPCs {
		key := strings.ToLower(strings.TrimSpace(chainName))
		ch, ok := cfg.Chains[key]
		if !ok {
			continue
		}
		for idx, rawURL := range urls {
			u := strings.TrimSpace(rawURL)
			if u == "" {
				continue
			}
			node := RPCProviderConfig{
				Name:            fmt.Sprintf("%s-custom-%d", key, idx+1),
				URL:             u,
				RPSLimit:        8,
				MaxBlockRange:   500,
				CooldownSeconds: 45,
				TimeoutSeconds:  10,
			}
			ch.BalanceRPCs = append(ch.BalanceRPCs, node)
			ch.LogRPCs = append(ch.LogRPCs, node)
			// 专属节点支持大跨度，排在 wide_log_pool 最前
			wideNode := node
			wideNode.MaxBlockRange = 1000
			ch.WideLogRPCs = append([]RPCProviderConfig{wideNode}, ch.WideLogRPCs...)
		}
	}

	// 展开全局共享地址池（"default"）
	trueVal := true
	for chainName, list := range s.Wallets {
		ck := strings.ToLower(strings.TrimSpace(chainName))
		for idx, addr := range list {
			clean := strings.TrimSpace(addr)
			if clean == "" {
				continue
			}
			cfg.Addresses = append(cfg.Addresses, WalletAddressSeedConfig{
				GroupID: "default",
				Chain:   ck,
				Address: clean,
				Label:   fmt.Sprintf("%s-%d", strings.ToUpper(ck), idx+1),
				Weight:  1,
				Enabled: &trueVal,
			})
		}
	}

	// 展开平台列表：如果用户没写 apps，自动创建一个极简 "default" 平台，零门槛开跑！
	if len(s.Apps) == 0 {
		matchMode := model.MatchModeExact
		if strings.TrimSpace(s.Tolerance) != "" {
			matchMode = model.MatchModeTolerance
		}
		cfg.Apps = append(cfg.Apps, AppSeedConfig{
			AppID:           "default",
			Name:            cfg.Checkout.DefaultBrand,
			APISecret:       strings.TrimSpace(s.Secret),
			BEpusdtToken:    strings.TrimSpace(s.Secret),
			WalletGroupID:   "default",
			DefaultNotify:   strings.TrimSpace(s.NotifyURL),
			DefaultRedirect: strings.TrimSpace(s.RedirectURL),
			MatchMode:       matchMode,
			ToleranceUSD:    strings.TrimSpace(s.Tolerance),
			BrandName:       cfg.Checkout.DefaultBrand,
			Theme:           cfg.Checkout.DefaultTheme,
			AccentHex:       cfg.Checkout.DefaultAccent,
			Enabled:         &trueVal,
		})
	} else {
		for appID, a := range s.Apps {
			id := strings.TrimSpace(appID)
			if id == "" {
				continue
			}
			// 若该平台单独写了 wallets，自动为它建一个内部隔离地址池；否则共享全局 "default" 池！
			groupID := "default"
			if len(a.Wallets) > 0 {
				groupID = "app_" + id
				cfg.WalletGroups = append(cfg.WalletGroups, WalletGroupSeedConfig{
					GroupID:  groupID,
					Name:     id + " 专属地址池",
					Strategy: model.StrategyIdleFirst,
				})
				for chainName, list := range a.Wallets {
					ck := strings.ToLower(strings.TrimSpace(chainName))
					for idx, addr := range list {
						clean := strings.TrimSpace(addr)
						if clean == "" {
							continue
						}
						cfg.Addresses = append(cfg.Addresses, WalletAddressSeedConfig{
							GroupID: groupID,
							Chain:   ck,
							Address: clean,
							Label:   fmt.Sprintf("%s-%s-%d", id, strings.ToUpper(ck), idx+1),
							Weight:  1,
							Enabled: &trueVal,
						})
					}
				}
			}

			sec := strings.TrimSpace(a.Secret)
			if sec == "" {
				sec = strings.TrimSpace(s.Secret)
			}
			tol := strings.TrimSpace(a.Tolerance)
			if tol == "" {
				tol = strings.TrimSpace(s.Tolerance)
			}
			matchMode := model.MatchModeExact
			if tol != "" {
				matchMode = model.MatchModeTolerance
			}
			name := strings.TrimSpace(a.Name)
			if name == "" {
				name = id
			}
			brand := strings.TrimSpace(a.Brand)
			if brand == "" {
				brand = name
			}
			notifyURL := strings.TrimSpace(a.NotifyURL)
			if notifyURL == "" {
				notifyURL = strings.TrimSpace(s.NotifyURL)
			}
			redirectURL := strings.TrimSpace(a.RedirectURL)
			if redirectURL == "" {
				redirectURL = strings.TrimSpace(s.RedirectURL)
			}

			cfg.Apps = append(cfg.Apps, AppSeedConfig{
				AppID:           id,
				Name:            name,
				APISecret:       sec,
				BEpusdtToken:    sec,
				WalletGroupID:   groupID,
				DefaultNotify:   notifyURL,
				DefaultRedirect: redirectURL,
				TGChatID:        strings.TrimSpace(a.TGChatID),
				MatchMode:       matchMode,
				ToleranceUSD:    tol,
				BrandName:       brand,
				LogoURL:         strings.TrimSpace(a.LogoURL),
				Theme:           strings.TrimSpace(a.Theme),
				AccentHex:       strings.TrimSpace(a.Accent),
				Enabled:         &trueVal,
			})
		}
	}

	if err := cfg.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func applyEnvToSimple(s *SimpleConfig) {
	if v := strings.TrimSpace(os.Getenv("UWATCH_LISTEN")); v != "" {
		s.Listen = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_PUBLIC_URL")); v != "" {
		s.PublicURL = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_SECRET")); v != "" {
		s.Secret = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_ADMIN_TOKEN")); v != "" {
		s.AdminToken = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_DB_PATH")); v != "" {
		s.DBPath = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_NOTIFY_URL")); v != "" {
		s.NotifyURL = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_TOLERANCE")); v != "" {
		s.Tolerance = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_CNY_RATE")); v != "" {
		s.CNYRate = v
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("UWATCH_ACCEPT_OVERPAID"))); v == "1" || v == "true" || v == "yes" {
		s.AcceptOverpaid = true
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_TG_TOKEN")); v != "" {
		s.TGToken = v
	}
	if v := strings.TrimSpace(os.Getenv("UWATCH_TG_CHAT_ID")); v != "" {
		s.TGChatID = v
	}
	if keys := splitCSV(os.Getenv("UWATCH_TRONGRID_KEYS")); len(keys) > 0 {
		s.TronGridKeys = append(s.TronGridKeys, keys...)
	}
	// 支持纯环境变量快速传入多地址，无需写 YAML！
	envWallets := map[string]string{
		"tron":     "UWATCH_TRON_WALLETS",
		"bsc":      "UWATCH_BSC_WALLETS",
		"arbitrum": "UWATCH_ARBITRUM_WALLETS",
		"polygon":  "UWATCH_POLYGON_WALLETS",
		"base":     "UWATCH_BASE_WALLETS",
	}
	for ch, envKey := range envWallets {
		if addrs := splitCSV(os.Getenv(envKey)); len(addrs) > 0 {
			if s.Wallets == nil {
				s.Wallets = make(map[string][]string)
			}
			s.Wallets[ch] = append(s.Wallets[ch], addrs...)
		}
	}
}

func splitCSV(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(item); v != "" {
			out = append(out, v)
		}
	}
	return out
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
