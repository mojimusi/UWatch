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

# 可选：CNY/USDT 汇率（传 USD/USDT 时 1:1 不拉汇率；传 CNY 时默认自动拉实时汇率并缓存 10 分钟）
# cny_rate: "6.8"        # 想固定汇率才填，留空自动实时拉取（CoinGecko -> OpenER-API -> OKX 三源容灾）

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

## 单地址 vs 多地址：怎么分配？怎么监听？为什么不 429？

不管是只配 **1 个地址**，还是配 **10 / 50 个地址**，在 `config.yaml` 里都只是往 `wallets.<链>` 列表里写 1 行还是写多行的区别，底层自动采用最省量的策略：

| 维度 | 配置 1 个收款地址 | 配置多个收款地址（如 3~50 个） |
| :--- | :--- | :--- |
| **怎么配置** | `wallets: { tron: ["T1..."] }` | `wallets: { tron: ["T1...", "T2...", "T3..."] }` |
| **并发下单怎么防串单** | • 第 1 笔 `10 U` 直接付整额 `10`<br>• 不同金额（如 `19 U`）也直接付整额<br>• 同时来第 2 笔同价 `10 U` 时，自动叠加步长变 `10.01`（或容差模式 `10.10`）防撞单 | • **空闲地址优先轮询**：同时来 3 笔 `10 U`，分别分给 T1 / T2 / T3，**全部直接付整额 `10 U`，不用加难看的随机小数**<br>• 超过地址数（第 4 笔 `10 U`）时才自动在最空闲地址叠加步长<br>• 多平台共享同一地址池时，靠活跃唯一索引锁死 `(链, 币, 地址, 金额)`，回调精准打回各平台不串单 |
| **链上监听怎么防 429** | • 无单时 **0 请求休眠**<br>• 有单时每 5s 打免费节点 1 次 `balanceOf(该地址)`，余额没变跳过 `eth_getLogs`（付费/高配节点 **0 消耗**）；余额一变立刻查 1 次定向日志（外加 90s 低频兜底） | • **绝不按地址逐个轮询！**<br>• **EVM 链**：用 `Multicall3.aggregate3` 把全部活跃地址合并成 **1 次免费 `eth_call`** 批量预检；比如 20 个地址里只有第 7 个余额变了，**只针对第 7 个发 1 次 `eth_getLogs`**<br>• **TRON**：≤5 地址先免费预检；>5 地址直接走 `/jsonrpc` 1 次 `eth_getLogs` 批查最多 1,000 地址，**永远 $O(1)$ 固定开销** |
| **换地址 / 停用地址** | 加新地址后把旧地址 `/addr disable` | 平滑停用后**不再分配新单，在途旧单继续监听直到核销或过期**，绝不掉单 |

---

## 手动填入 TxHash 秒级核销（4 个入口）

用户转账后如果不想等几秒轮询，或极少数节点延迟时，可直接提交交易哈希（**TRON 64 位哈希 / EVM `0x...` 均支持**），UWatch 实时查链上回执并严格校验 `status == 0x1` / `receipt.result == SUCCESS`、官方合约白名单、区块时间与防重放，1 秒核销并触发 Webhook：

1. **内置收银台网页（开箱自带）**：打开 `/pay/{order_id}?token=...`，页面底部直接自带「粘贴 TxHash 秒核销」输入框。
2. **自画前端公开接口（带 CORS，无需密钥）**：调用下单 JSON 返回的 `verify_tx_url`（`POST /api/v1/public/orders/{id}/verify-tx?token=...`，Body：`{"tx_hash": "..."}`）。
3. **商户后端签名接口**：`POST /api/v1/orders/{id}/verify-tx`（Body：`{"tx_hash": "..."}`）。
4. **Telegram 管理员指令**：直接向 Bot 发 `/verify <order_id> <tx_hash>`，先去链上验真伪再核销。

---

## 汇率支持（CNY / USD / USDT）

UWatch 同时原生支持 **纯 U 计价** 与 **人民币（CNY）自动折算 USDT**（现代 v1 API 与 BEpusdt / `dujiao-next` 兼容接口全支持）：

| 下单传的 `fiat` | 计价与换算行为 | 适用场景 |
| :--- | :--- | :--- |
| **`USD` / `USDT` / `USDC` / 留空（默认）** | **1:1 直接按 U 计价**（0 外网请求） | 本身就是美元/U 标价的海外站、工具站、API 站 |
| **`CNY`（或 `RMB`）** | 自动按 **USDT/CNY 实时汇率** 折算为 2 位小数 USDT（例如 `107.66 CNY ÷ 6.70 = 16.07 USDT`），链上按 `16.07 USDT` 监听，回调时原样回填 `amount: 107.66` 与 `actual_amount: 16.07` | 人民币标价的独角数卡（`dujiao-next`）、发卡站、国内 SaaS 无缝替换 BEpusdt |

**免费实时汇率来源与防故障机制**（零配置开箱生效）：
- 按优先级自动拉取免 Key 公开数据源：**CoinGecko** $\rightarrow$ **OpenER-API** $\rightarrow$ **OKX C2C**，命中即**内存缓存 10 分钟**（没单不拉、绝不 429）；三源同时异常时自动沿用上次缓存汇率，下单永不中断。
- 如希望固定汇率（0 外网请求），只需在 `config.yaml` 加一行 `cny_rate: "6.8"`（或环境变量 `UWATCH_CNY_RATE=6.8`）。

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
- `/apps` · `/order <id>` · `/verify <id> <tx_hash>` · `/confirm <id>` · `/pay <app_id> <chain> <token> <amount>`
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
