# UWatch 配置说明

UWatch 的配置哲学是 **“零废话、能省全省”**：内置了 5 条主流链官方合约白名单与免费公共节点，普通场景只需 10~15 行即可运行。

---

## 1. 全部配置项一览（扁平 YAML）

| 配置项 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `listen` | `":8088"` | HTTP 监听地址（反代后可改为 `"127.0.0.1:8088"`） |
| `public_url` | `"http://127.0.0.1:8088"` | 对外访问根域名（用于生成收银台与二维码 URL） |
| `secret` | `""` | **全局主密钥**（单站模式下同时用于下单签名、Webhook 验签、BEpusdt 兼容及管理接口） |
| `wallets` | `{}` | **多地址轮询池**：按链写数组即可（支持 `tron` / `bsc` / `arbitrum` / `polygon` / `base`），严禁填私钥 |
| `notify_url` | `""` | 单站默认 Webhook 回调地址（也可下单时按单传入） |
| `redirect_url` | `""` | 托管收银台支付成功后的默认跳转地址 |
| `tg_token` | `""` | Telegram Bot Token（填了自动启用，无需额外开关） |
| `tg_chat_id` | `""` | 管理员与通知目标 Chat ID（多个用逗号隔开，如 `"123456,789012"`） |
| `trongrid_keys` | `[]` | **多账号 TRON Key 列表**（如 `["key1", "key2"]`），底层自动轮转 + 429 熔断切换 |
| `rpcs` | `{}` | 可选给任意链追加私有 RPC（如 `{ bsc: ["https://bsc-mainnet.nodereal.io/v1/xxx"] }`），自动做大跨度与兜底池 |
| `tolerance` | `""` | **差不多金额自动算成功容差**：留空为严格精确匹配；写 `"0.05"` 则实收在 **`[应付-0.05, 应付+0.05)`** 内直接算支付成功（并发同价自动按 `0.1` 错开不串单） |
| `accept_overpaid` | `false` | **多付自动放行**：设为 `true` 时，用户多付超出容差也直接算支付成功；默认 `false` 标为 `overpaid` 并推 TG 按钮人工点确认 |
| `cny_rate` | `""`（自动实时） | **USDT/CNY 汇率**：传 `fiat: "USD"/"USDT"` 时 1:1 不拉汇率；传 `fiat: "CNY"` 时留空自动从 `CoinGecko -> OpenER-API -> OKX C2C` 拉取并缓存 10 分钟；填数字（如 `"6.8"`）则固定按该汇率折算、0 外网请求 |
| `ttl` | `900` | 订单待支付超时秒数（默认 15 分钟） |
| `checkout` | `true` | 是否启用 `/pay/{order_id}` 托管收银台（纯 API 可设为 `false`） |
| `checkout_dir` | `""` | 可选外部目录含 `checkout.html` 覆盖内置收银台 |
| `brand` / `theme` | `"UWatch Pay"` / `"auto"` | 默认收银台抬头名称与深浅主题（`light` / `dark` / `auto`） |
| `bepusdt` | `true` | 是否启用 `BEpusdt/Epusdt` 兼容路由（`/api/v1/order/create-transaction`） |
| `db_path` | `"./data/uwatch.db"` | SQLite WAL 单文件路径 |
| `admin_token` | 复用 `secret` | 仅当你想把管理接口密钥和业务密钥拆开时才需要填 |
| `apps` | 自动生成 `default` | **多平台接入时才需要写**（见下方） |

---

## 2. 多平台怎么配？（共享地址 vs 独立隔离）

单站使用时**完全不用写 `apps`**（系统自动创建一个 `app_id = "default"` 的平台）。

当你有多个网站/发卡站/项目共用同一个 UWatch 实例时，加上 `apps` 即可：

```yaml
# 全局共享地址池
wallets:
  tron: ["TAddr1...", "TAddr2..."]
  bsc:  ["0xAddr1...", "0xAddr2..."]

apps:
  # 平台 1：不写 wallets -> 自动共享上面全局地址池，靠活跃槽位严格隔离回调不串单
  eastflow:
    secret: "eastflow-token"
    notify_url: "http://127.0.0.1:8095/api/v1/webhooks/bepusdt"
    tolerance: "0.05"
    brand: "EastFlow"
    theme: "dark"

  # 平台 2：同样共享全局地址池
  cardshop:
    secret: "cardshop-token"
    notify_url: "https://card.example.com/pay/callback"
    brand: "CardShop"

  # 平台 3：单独写了 wallets -> 自动与全局池隔离，只收自己的地址！
  partner:
    secret: "partner-token"
    notify_url: "https://partner.example.com/webhook"
    tg_chat_id: "-1001234567890" # 可选：该平台到账单独推到这个群
    wallets:
      bsc: ["0xPartnerOnlyAddress..."]
```

---

## 3. 多地址防撞单是如何自动工作的？

你什么额外参数都不用配，底层自动执行两级调度：
1. **空闲地址优先独占**：只要池子里有当前没有待支付订单的地址，优先分给它且**不加任何随机小数尾数**（10 U 就是 10 U）。
2. **全忙自动步长防撞单**：如果所有地址都有待付订单，金额不冲突仍免尾数；同地址同金额冲突时自动叠加步长（精确模式 `+0.01`，开启 `tolerance: "0.05"` 时自动按 `+0.1` 步长确保区间零重叠）。

---

## 4. 纯环境变量启动（不写 YAML 也能跑）

Docker / Railway / Fly.io 一键部署最省事，支持以下环境变量（优先级高于 YAML）：

| 环境变量 | 说明 |
| :--- | :--- |
| `UWATCH_CONFIG` | YAML 配置文件路径（可选） |
| `UWATCH_LISTEN` | 监听地址，如 `:8088` |
| `UWATCH_PUBLIC_URL` | 对外域名 |
| `UWATCH_SECRET` | 全局主密钥 |
| `UWATCH_ADMIN_TOKEN` | 可选独立管理密钥 |
| `UWATCH_DB_PATH` | SQLite 文件路径 |
| `UWATCH_NOTIFY_URL` | 默认回调地址 |
| `UWATCH_TOLERANCE` | 金额容差（如 `0.05`） |
| `UWATCH_ACCEPT_OVERPAID` | 设为 `true` / `1` 开启多付自动算成功 |
| `UWATCH_CNY_RATE` | 固定 USDT/CNY 汇率（如 `6.8`），不设则自动实时拉取 |
| `UWATCH_TRON_WALLETS` | TRON 多地址（逗号分隔：`T1,T2,T3`） |
| `UWATCH_BSC_WALLETS` | BSC 多地址（逗号分隔：`0x1,0x2`） |
| `UWATCH_ARBITRUM_WALLETS` | Arbitrum 多地址（逗号分隔） |
| `UWATCH_POLYGON_WALLETS` | Polygon 多地址（逗号分隔） |
| `UWATCH_BASE_WALLETS` | Base 多地址（逗号分隔） |
| `UWATCH_TRONGRID_KEYS` | 多账号 TronGrid API Key（逗号分隔：`key1,key2`） |
| `UWATCH_TG_TOKEN` | Telegram Bot Token |
| `UWATCH_TG_CHAT_ID` | Telegram 管理员/通知 Chat ID（多个用逗号分隔） |

示例（一行命令启动）：

```bash
UWATCH_SECRET="my-secret" \
UWATCH_TRON_WALLETS="TAddr1...,TAddr2..." \
UWATCH_BSC_WALLETS="0xAddr1...,0xAddr2..." \
UWATCH_TRONGRID_KEYS="key1,key2" \
./uwatch
```
