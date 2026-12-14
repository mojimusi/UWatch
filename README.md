# UWatch — 轻量、永不乱撞 429 的多链收 U 支付引擎（Go）

> **零私钥（Watch-Only）· SQLite 单文件 · $O(1)$ 批量预检省 99.5% 额度 · 多平台多地址池轮询 · 多 RPC 账号防 429 熔断 · TRON + 全系 EVM**

UWatch 是用纯 Go 编写的开源自托管 USDT / USDC 收款底座，编译后仅一个 **~11MB 单二进制文件**（`CGO_ENABLED=0`，零 MySQL / Redis 依赖），专门解决传统开源收 U 网关/Bot（`epusdt`、`TokenPay` 及各类脚本）**不支持多平台多地址轮询、空转烧额度、动辄触发 `429 Too Many Requests` 以及漏验失败回执导致假充值**等痛点。

---

## 文档导航

- **[全量配置手册（docs/configuration.md）](docs/configuration.md)**：逐字段说明 `config.yaml` 全部配置项、环境变量覆盖、多账号 RPC 池防 429 配置与 3 套可直接复制的场景模板。
- **[开发对接与运维手册（docs/integration.md）](docs/integration.md)**：现代 REST API（含 Python / Go / Node.js 签名与 Webhook 验签代码）、无头前端集成、白标收银台自定义、BEpusdt 零代码迁移、管理员 API 与 Telegram Bot 完整指令。

---

## 核心优势对比

| 维度 | 传统开源收 U 网关 / Bot | **UWatch** |
| :--- | :--- | :--- |
| **链上监听复杂度** | $O(N)$ 按地址死循环轮询（10 地址 5s 查一次不到 2 小时打穿 TronGrid 免费日额度） | **$O(1)$ 批量监听**：无单 0 请求休眠；有单先用免费节点 `Multicall3` 合并查余额，99% 周期 0 次 `eth_getLogs`；仅变动地址触发定向日志 |
| **防 429 容灾** | 单节点 / 单 Key 硬怼，限流后死循环重试或掉单 | **三层多账号 RPC 池**（`balance` / `log` / `wide_log`），每账号独立 Header 与 Token Bucket，命中 429 毫秒级熔断切备用账号 + TG 节流告警 |
| **多平台 & 多地址池** | 单地址强加小数尾数，或 HD 钱包一单一址归集烧掉大量 TRX | **多平台（`apps`）× 地址分组（`wallet_groups`）解耦**：支持多平台共享或专属隔离，空闲地址独占免加小数，支持单地址日限额与平滑下线 |
| **链上安全边界** | 部分脚本漏验 `contractRet == SUCCESS` 遭假充值白嫖；只扫 `transfer()` 导致交易所批量提币漏单 | 仅采信白名单合约且执行成功的 `Transfer` Event Log，天然免疫 `OUT_OF_ENERGY`/`REVERT` 假充值并兼容批量合约；全整数 `micro-USDT` 记账，自动适配 BSC 18 位与 TRON/EVM 6 位小数 |
| **前端页面形态** | 要么写死丑页面、要么完全无页面 | **无头 API + 白标托管收银台双模并存**：想自己画 UI 拿全量 JSON + `/qr.svg` + `/verify-tx`；懒得画直接跳 `/pay/{id}`，还支持外部 HTML 模板覆盖 |
| **部署重量** | 常依赖 MySQL + Redis 或 .NET / Python 运行时 | **单二进制 ~11MB + SQLite WAL 单文件**，常驻内存 < 25MB |

---

## 支持链与内置官方合约白名单

无需手写合约地址，内置 5 条主流链官方合约白名单（也支持在 `config.yaml` 扩展任意 EVM 链与代币）：

| 链 | `chain` 参数 | 支持 `token` | 小数精度（自动处理） |
| :--- | :--- | :--- | :--- |
| **TRON (TRC20)** | `tron` | `USDT`, `USDC` | 6 decimals |
| **BNB Smart Chain (BEP20)** | `bsc` | `USDT`, `USDC` | **18 decimals** |
| **Arbitrum One** | `arbitrum` | `USDT`, `USDC` | 6 decimals |
| **Polygon PoS** | `polygon` | `USDT`, `USDC` | 6 decimals |
| **Base Mainnet** | `base` | `USDC`, `USDT` | 6 decimals |

---

## 5 分钟快速上手

### 第一步：编译或使用 Docker

**方式 A：源码编译单二进制（需 Go 1.21+）**

```bash
git clone https://github.com/mojimusi/UWatch.git
cd UWatch
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o uwatch ./cmd/server
```

**方式 B：Docker Compose**

```bash
git clone https://github.com/mojimusi/UWatch.git
cd UWatch
cp config.example.yaml config.yaml
# 修改 config.yaml 后启动
docker compose up -d
```

### 第二步：最小可用配置（`config.yaml`）

复制 `config.example.yaml` 为 `config.yaml`，哪怕只改下面 4 处就能立刻跑起来：

```yaml
server:
  listen: ":8088"
  public_base_url: "http://127.0.0.1:8088"   # 线上改为你的反代域名如 https://pay.example.com
  admin_token: "replace-with-strong-admin-token"
  enable_bepusdt_compat: true

database:
  path: "./data/uwatch.db"

# 1. 配置你的纯 Watch-Only 收款地址池（严禁放私钥！）
addresses:
  - group_id: "default"
    chain: "tron"
    address: "TYourTronAddress1..."
    label: "TRON-1"
  - group_id: "default"
    chain: "bsc"
    address: "0xYourBscAddress1..."
    label: "BSC-1"

# 2. 注册接入平台（可配置任意多个平台）
apps:
  - app_id: "my_shop"
    name: "我的站点"
    api_secret: "replace-with-hmac-secret"
    bepusdt_token: "replace-with-bepusdt-token" # 若需兼容 BEpusdt/Epusdt 则填
    wallet_group_id: "default"
    default_notify_url: "https://your-site.com/api/pay/webhook"
    default_redirect_url: "https://your-site.com/pay/done"
    match_mode: "exact"                         # exact(精确) 或 tolerance(容差防扣手续费)
    amount_step_usd: "0.01"
```

> 所有链均内置了开箱可用的免费公共 RPC；生产环境建议在 `chains.tron` / `chains.bsc` 下追加 1~2 个免费申请的 TronGrid / Alchemy / NodeReal Key 组成多账号轮询池，详见 [配置手册](docs/configuration.md#7-chains链与三层多账号-rpc-池核心防-429)。

### 第三步：启动并验证健康状态

```bash
./uwatch -config config.yaml
```

新开一个终端检查服务与节点池状态：

```bash
curl -s http://127.0.0.1:8088/health | jq .
```

### 第四步：发起第一笔测试收款单

- **无前端代码（直接用托管收银台）**：调用 `POST /api/v1/orders`（或兼容接口 `POST /api/v1/order/create-transaction`），直接把返回的 `checkout_url` 在浏览器打开即可看到二维码、倒计时和自助 `TxHash` 秒核销框。
- **自己画支付页（Headless 无头模式）**：下单返回的 JSON 直接提供 `receive_address`、`expected_amount`、`qr_svg_url`、`status_url` 与 `verify_tx_url`，前端零束缚自由集成。

完整带签名示例（Python / Go / Node.js / curl）请看 [开发对接手册](docs/integration.md)。

---

## Telegram Bot 管理速览

在 `config.yaml` 开启 `telegram` 后，管理员私聊或群内即可用指令运维（无需 SSH 登服务器）：

| 指令 | 作用 |
| :--- | :--- |
| `/apps` | 查看所有接入平台、绑定地址池与匹配模式 |
| `/addr list [group]` | 查看收款地址池列表及启停状态 |
| `/addr add <chain> <address> [group] [label]` | 热添加新收款地址（自动校验 Base58 / Hex 格式） |
| `/addr enable <id>` / `/addr disable <id>` | **平滑启停地址**（停用后不再分新单，在途旧单继续监听不掉单） |
| `/rpc` | 查看每条链三层 RPC 账号池的请求数、429 次数与冷却倒计时 |
| `/order <order_id>` | 查询订单实收金额、状态与交易哈希 |
| `/confirm <order_id>` | 人工补单并触发 Webhook 回调 |
| `/pay <app_id> <chain> <token> <amount>` | 在 TG 内快捷生成一笔收款单与收银台链接 |

当发生**少付（`underpaid`）、多付（`overpaid`）、超时宽限期迟付（`late_paid`）或 Webhook 死信**时，Bot 会自动发送带 **Inline 按钮（✅ 确认补单 / 🔁 重新投递回调 / ❌ 忽略）** 的审批卡片，手机一点即闭环处理。

---

## 常见问题（FAQ）

1. **换收款地址会不会导致正在付款的旧订单掉单？**
   不会。通过 `/addr disable <id>` 或 Admin API 停用旧地址后，系统只停止向它分配**新订单**；已分配给该地址且未过期的旧订单会继续被监听器扫描直至到账或超时。
2. **为什么不做成 HD 钱包一单一地址自动归集？**
   UWatch 坚持 **Watch-Only 零私钥安全边界**（服务器被黑也绝无丢币风险）；且在 TRON 上每归集一笔新地址 TRC20 需烧掉约 13~27 TRX 手续费，小额收 U 得不偿失。用**多地址池 + 空闲独占优先（0 尾数）+ 溢出步长降级**即可兼顾体验、安全与零归集损耗。
3. **如果用户从交易所提币被扣了 0.01~0.04 U 手续费导致金额少了一点怎么办？**
   在对应 `app` 配置中开启 `match_mode: "tolerance"`、`tolerance_usd: "0.05"`、`amount_step_usd: "0.1"`，系统采用数学零重叠的左闭右开区间 `[expected - 0.05, expected + 0.05)` 自动核销；即使未开启容差，也会自动标记为 `underpaid` 并推 TG 卡片让你一键补单。
4. **怎么确认没有在空转浪费 RPC 额度？**
   访问 `GET /health` 或在 TG 发 `/rpc`，无待支付订单时各链状态显示 `idle_zero_rpc`，`total_requests` 不会增长。

---

## License

[MIT](LICENSE)
