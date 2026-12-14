# UWatch — 极轻量、永不 429 的多链收 U 引擎（Go）

> **10 行配置开跑 · 单二进制 11MB · SQLite 单文件 · 多地址轮询不撞单 · $O(1)$ 预检省 99.5% 额度 · TRON + BSC / Arbitrum / Polygon / Base**

专门治传统开源收 U 工具（`epusdt`、`TokenPay` 及各类脚本）的毛病：
- **不再 429**：无订单时 **0 请求休眠**；有订单时先用免费节点 `Multicall3` 1 次批量查余额，99% 周期 **0 次 `eth_getLogs`**，余额变了才精准查日志；多账号 Key 命中 429 毫秒级自动切换。
- **真正的多地址轮询**：直接把收款地址写成列表就行。空闲地址优先独占（**不用加随机小数**），全忙了再自动递增步长防撞单；纯 Watch-Only **不碰私钥、不用花 TRX 归集**。
- **多平台轻松共存**：单站 0 额外配置；接多个站只需加几行 `apps`，默认共享地址池且回调互不串单，想隔离就给该平台单写 `wallets`。
- **自带双模前端 + BEpusdt 兼容 + TG Bot**：想自己画页面直接调无头 API（自带 `/qr.svg` 与 `TxHash` 秒核销）；懒得画直接跳内置白标收银台；老站无缝替换 `BEpusdt/Epusdt`。

---

## 30 秒跑起来

### 1. 编译或 Docker 启动

```bash
git clone https://github.com/mojimusi/UWatch.git
cd UWatch
cp config.example.yaml config.yaml
```

编译运行（Go 1.21+，纯 Go 零依赖）：
```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o uwatch ./cmd/server
./uwatch -config config.yaml
```
或直接 Docker：`docker compose up -d`。

### 2. 最小配置（`config.yaml`）

不需要配什么分组、三层节点对象，**就填地址和密钥**，其余全部自动零配置生效：

```yaml
listen: ":8088"
public_url: "https://pay.example.com"
secret: "your-secret"

# 多地址轮询：按链写列表，支持 tron / bsc / arbitrum / polygon / base
wallets:
  tron:
    - "TYourTronAddr1..."
    - "TYourTronAddr2..."
  bsc:
    - "0xYourBscAddr1..."
    - "0xYourBscAddr2..."

# 可选：回调地址
notify_url: "https://your-site.com/api/pay/webhook"

# 可选：金额容差（防交易所提币扣手续费变死单）
tolerance: "0.05"        # 实收在 [应付-0.05, 应付+0.05) 内直接算支付成功；留空则严格精确匹配
accept_overpaid: false   # 改为 true 则用户多付也直接算成功；默认 false 会推 TG 人工确认

# 可选：Telegram 到账通知 & 管理 Bot（只填这两行！）
tg_token: ""
tg_chat_id: ""

# 可选：多账号防 429（有几个免费 TronGrid Key 就填几个，不填默认用内置免费节点）
trongrid_keys: []
```

> 甚至**不写配置文件**、纯环境变量也能直接跑：`UWATCH_SECRET=xxx UWATCH_TRON_WALLETS="T1,T2" UWATCH_BSC_WALLETS="0x1,0x2" ./uwatch`

### 3. 要接多个平台？加个 `apps` 就行

```yaml
apps:
  eastflow:
    secret: "eastflow-secret"
    notify_url: "https://eastflow.win/api/v1/webhooks/bepusdt"
    tolerance: "0.05" # 可选：防交易所提币扣微额手续费
  shop_b:
    secret: "shop-b-secret"
    notify_url: "https://shop-b.com/webhook"
    # 不写 wallets 默认共享全局 wallets；想独立财务隔离才给它单写 wallets！
```

---

## 金额匹配规则（精确 / 差不多金额容差 / 多付少付）

现实收 U 时用户常从交易所提币被扣几分钱手续费，或手抖少输/多输一点，UWatch 全部帮你兜住：

| 场景 | 怎么配置 | 实际效果（以应付 `10.00 U` 为例） |
| :--- | :--- | :--- |
| **严格精确匹配（默认）** | 不写 `tolerance` | 必须严格实收 `10.00 U` 才自动成功 |
| **差不多金额自动算成功** | `tolerance: "0.05"` | 实收在左闭右开区间 **`[9.95, 10.05)`** 内**直接算支付成功并发回调**；并发同价订单自动按 `2 × tolerance = 0.1` 错开（`10.00`、`10.10`），数学上零重叠绝不串单 |
| **多付超出容差** | `accept_overpaid: true`（默认 `false`） | `true` 时多付（如转 `12 U`）直接算成功；`false` 时标为 `overpaid` 并推 TG 一键确认按钮 |
| **少付超出容差** | 无需配置（自动兜底） | 如只转了 `9.5 U`，标为 `underpaid` 不误发货，自动推 TG 带 **【✅ 确认补单 / ❌ 忽略】** 按钮 |
| **超时卡点转账（迟付）** | 无需配置（默认宽限 15 分钟） | 超过支付有效期但在宽限期内到账，自动捕获标为 `late_paid` 并推 TG 按钮一键补单 |

> 多平台模式下，`tolerance` 既可以在顶层全局配，也可以单独写在某个 `apps.<平台名>` 下按平台差异化开启。

---

## 详细文档

- **[配置说明（docs/configuration.md）](docs/configuration.md)**：全部配置项、环境变量、多平台共享/隔离与多 Key 加速写法。
- **[对接与使用指南（docs/integration.md）](docs/integration.md)**：Python / Node.js / Go 下单与 Webhook 验签代码、无头前端与收银台定制、BEpusdt 零代码迁移、TG Bot 指令大全。

---

## Telegram 管理指令速查

填好 `tg_token` 和 `tg_chat_id` 后，私聊 Bot 即可直接运维：

- `/addr list` · `/addr add <chain> <address>` · `/addr disable <id>`（停用不丢旧单）
- `/rpc`（看各节点请求数、429 次数与冷却状态）
- `/apps` · `/order <id>` · `/confirm <id>` · `/pay <app_id> <chain> <token> <amount>`
- 发生少付 / 多付 / 超时迟付 / 回调失败时，Bot 自动发带 **✅ 一键补单 / 🔁 重发回调** 按钮的消息。

---

## 支持链（内置官方合约白名单）

| 链 | 参数 | 支持代币 | 自动处理精度 |
| :--- | :--- | :--- | :--- |
| TRON (TRC20) | `tron` | `USDT`, `USDC` | 6 decimals |
| BSC (BEP20) | `bsc` | `USDT`, `USDC` | **18 decimals** |
| Arbitrum One | `arbitrum` | `USDT`, `USDC` | 6 decimals |
| Polygon PoS | `polygon` | `USDT`, `USDC` | 6 decimals |
| Base | `base` | `USDC`, `USDT` | 6 decimals |

## License

[MIT](LICENSE)
