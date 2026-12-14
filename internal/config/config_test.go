package config

import (
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/mojimusi/UWatch/internal/model"
)

func TestSimpleConfigSingleAndMultiPlatform(t *testing.T) {
	// 1. 极简单站 YAML（无 apps、无分组、无复杂 RPC 对象）
	singleYAML := `
listen: ":8088"
secret: "my-one-secret"
notify_url: "https://shop.test/cb"
tolerance: "0.05"
accept_overpaid: true
tg_token: "123:ABC"
tg_chat_id: "10001,10002"
trongrid_keys:
  - "tg-key-1"
  - "tg-key-2"
rpcs:
  bsc:
    - "https://bsc-custom.example.com"
wallets:
  tron:
    - "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
    - "TEkxiTehnzSmSe2XqrBj4w32RUN966rdz8"
  bsc:
    - "0x1111111111111111111111111111111111111111"
`
	var sc SimpleConfig
	if err := yaml.Unmarshal([]byte(singleYAML), &sc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cfg, err := BuildFromSimple(&sc)
	if err != nil {
		t.Fatalf("BuildFromSimple 失败: %v", err)
	}
	if cfg.Server.AdminToken != "my-one-secret" {
		t.Fatalf("未自动复用 secret 作为 admin_token")
	}
	if !cfg.Order.AutoAcceptOverpaid || cfg.Apps[0].MatchMode != model.MatchModeTolerance || cfg.Apps[0].ToleranceUSD != "0.05" {
		t.Fatalf("金额容差与多付放行配置未正确生效: order=%+v app=%+v", cfg.Order, cfg.Apps[0])
	}
	if !cfg.Telegram.Enabled || len(cfg.Telegram.AdminChatIDs) != 2 || cfg.Telegram.DefaultNotifyChatID != "10001" {
		t.Fatalf("TG 极简展开异常: %+v", cfg.Telegram)
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0].AppID != "default" || cfg.Apps[0].BEpusdtToken != "my-one-secret" {
		t.Fatalf("单站模式未自动创建 default 平台: %+v", cfg.Apps)
	}
	if len(cfg.Addresses) != 3 {
		t.Fatalf("期望展开 3 个地址，实际 %d", len(cfg.Addresses))
	}
	// 验证 2 个 TronGrid Key 已自动注入 TRON 日志池（publicnode + 2 keys = 3）
	if len(cfg.Chains["tron"].LogRPCs) != 3 {
		t.Fatalf("TronGrid 多账号 Key 未正确注入 log_rpcs: %+v", cfg.Chains["tron"].LogRPCs)
	}
	// 验证自定义 BSC RPC 已优先注入 wide_log_pool
	if cfg.Chains["bsc"].WideLogRPCs[0].URL != "https://bsc-custom.example.com" {
		t.Fatalf("自定义 BSC RPC 未注入 wide_log_rpcs")
	}

	// 2. 多平台模式：site_a 共享全局地址，partner_b 自带独立地址自动隔离
	multiYAML := `
secret: "global-admin"
wallets:
  bsc:
    - "0x1111111111111111111111111111111111111111"
apps:
  site_a:
    secret: "sec-a"
    notify_url: "https://a.test/cb"
    tolerance: "0.05"
  partner_b:
    secret: "sec-b"
    notify_url: "https://b.test/cb"
    wallets:
      bsc:
        - "0x9999999999999999999999999999999999999999"
`
	var sc2 SimpleConfig
	_ = yaml.Unmarshal([]byte(multiYAML), &sc2)
	cfg2, err := BuildFromSimple(&sc2)
	if err != nil {
		t.Fatalf("多平台展开失败: %v", err)
	}
	byID := make(map[string]AppSeedConfig)
	for _, a := range cfg2.Apps {
		byID[a.AppID] = a
	}
	if byID["site_a"].WalletGroupID != "default" || byID["site_a"].MatchMode != model.MatchModeTolerance {
		t.Fatalf("site_a 应共享全局池并启用容差: %+v", byID["site_a"])
	}
	if byID["partner_b"].WalletGroupID != "app_partner_b" {
		t.Fatalf("partner_b 自带 wallets 应自动隔离: %+v", byID["partner_b"])
	}
}
