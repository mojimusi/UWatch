# UWatch 全量配置手册（Configuration Reference）

UWatch 采用 **单 YAML 文件 + 环境变量覆盖** 的配置方式，启动命令：

```bash
./uwatch -config config.yaml
# 或通过环境变量指定路径
UWATCH_CONFIG=./config.yaml ./uwatch
```

> [!NOTE]
> 启动时，YAML 中声明的 `wallet_groups`、`addresses` 和 `apps` 会以幂等 `UPSERT` 方式同步到 SQLite 数据库。运行中通过 Telegram Bot 或 Admin API 动态新增/停用的地址也会持久化在 SQLite 中。

---

## 1. 环境变量覆盖清单

环境变量优先级高于 `config.yaml`，适合 Docker / Kubernetes / systemd 注入敏感密钥：

| 环境变量 | 对应 YAML 字段 | 说明 |
| :--- | :--- | :--- |
| `UWATCH_CONFIG` | `-config` 命令行参数 | 配置文件路径 |
| `UWATCH_LISTEN` | `server.listen` | HTTP 监听地址，如 `:8088` 或 `127.0.0.1:8088` |
| `UWATCH_PUBLIC_BASE_URL` | `server.public_base_url` | 对外可访问根地址（用于拼接 `checkout_url`、`qr_svg_url`） |
| `UWATCH_ADMIN_TOKEN` | `server.admin_token` | 管理员 API Bearer Token |
| `UWATCH_DB_PATH` | `database.path` | SQLite 数据库文件路径 |
| `UWATCH_TG_BOT_TOKEN` | `telegram.bot_token` | 设置后会自动将 `telegram.enabled` 置为 `true` |
| `UWATCH_TG_NOTIFY_CHAT_ID` | `telegram.default_notify_chat_id` | 默认 Telegram 到账与 429 告警通知目标 |

---

## 2. `server` 与 `database`（基础服务与存储）

| 配置项 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `server.listen` | string | `":8088"` | HTTP 服务监听地址。生产建议反代 Nginx/Caddy 后绑定 `127.0.0.1:8088` |
| `server.public_base_url` | string | `"http://127.0.0.1:8088"` | 外部访问域名（不含末尾 `/`），例如 `https://pay.yourdomain.com` |
| `server.admin_token` | string | `""` | `/api/v1/admin/*` 接口鉴权密钥（留空则管理员接口全部拒绝访问） |
| `server.enable_bepusdt_compat` | bool | `true` | 是否开启 `/api/v1/order/create-transaction` 与 `cancel-transaction` 兼容路由 |
| `database.path` | string | `"./data/uwatch.db"` | SQLite WAL 单文件路径，目录不存在时会自动创建 |

---

## 3. `order`（订单超时、宽限期与大额风控）

| 配置项 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `order.ttl_seconds` | int | `900` | 默认待支付有效期（秒，最低 60s，推荐 900~1800s） |
| `order.grace_seconds` | int | `900` | **超时宽限期（秒）**。订单超时后地址槽位立即释放，但在宽限期内若收到用户卡点/延迟到账的转账，仍会被捕获并标为 `late_paid` 推 TG 一键补单 |
| `order.clock_skew_seconds` | int | `120` | 允许链上区块时间早于下单时间的时钟偏差（秒），防止节点时间微漂漏单 |
| `order.large_amount_threshold_usd` | string | `"500"` | 大额门槛（USDT/USDC）。订单金额 $\ge$ 该值时，自动要求等待链配置的 `large_amount_confirmations` 块确认才放行 |
| `order.auto_accept_overpaid` | bool | `false` | 用户多付时是否自动视为 `paid`；默认 `false`（标为 `overpaid` 交由管理员 TG 确认） |

---

## 4. `checkout`（托管白标收银台）

| 配置项 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `checkout.enabled` | bool | `true` | 是否开启 `/pay/{order_id}` 托管收银台。纯无头 API 用户可设为 `false` |
| `checkout.custom_dir` | string | `""` | 可选外部模板目录。若该目录下存在 `checkout.html`，优先读取它覆盖内置页面（支持热改，免重新编译） |
| `checkout.default_brand` | string | `"UWatch Pay"` | 平台未单独配置 `brand_name` 时的默认抬头名称 |
| `checkout.default_theme` | string | `"auto"` | 默认主题：`light` / `dark` / `auto`（跟随系统） |
| `checkout.default_accent` | string | `"#10b981"` | 默认主题强调色（CSS Hex） |

---

## 5. `telegram`（管理指令与异常审批 Bot）

| 配置项 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `telegram.enabled` | bool | `false` | 是否启用 Telegram Bot |
| `telegram.bot_token` | string | `""` | 在 Telegram 搜索 `@BotFather` 执行 `/newbot` 获取 |
| `telegram.admin_chat_ids` | `int64[]` | `[]` | 管理员数字 ID 列表（可向 `@userinfobot` 发消息获取）。只有列表内的账号能执行管理指令和点击补单按钮 |
| `telegram.default_notify_chat_id` | string | `""` | 默认接收全站到账播报、异常单与 429 节点熔断告警的私聊 ID 或群 ID（如 `"-1001234567890"`） |
| `telegram.api_base` | string | `"https://api.telegram.org"` | 如服务器无法直连 Telegram，可填自建反代地址 |
| `telegram.alert_throttle_seconds` | int | `300` | 同一个 RPC 节点连续 429 时的告警节流间隔，防止刷屏 |

---

## 6. `wallet_groups`、`addresses` 与 `apps`（多平台 × 多地址池核心模型）

UWatch 把 **平台（`apps`）**、**地址分组（`wallet_groups`）** 和 **收款地址（`addresses`）** 拆成三层：
- **多个平台共享一组地址**：让多个 `app` 的 `wallet_group_id` 指向同一个 `group_id`（例如 `"shared-main"`）。活跃槽位唯一索引确保互不串单，回调精准打回各自平台。
- **某平台独立财务隔离**：新建一个 `group_id`（例如 `"partner-vip"`），给它配专属地址，再绑定到对应 `app`。

### 6.1 `wallet_groups[]`

| 字段 | 类型 | 必填 | 说明 |
| :--- | :--- | :---: | :--- |
| `group_id` | string | 是 | 分组唯一 ID（系统内置 `"default"` 分组） |
| `name` | string | 否 | 显示名称 |
| `strategy` | string | 否 | 地址分配策略：<br>• `idle_first`（默认推荐）：优先分配当前完全空闲的地址（**免加小数尾数**），全忙后再复用最空闲地址加步长<br>• `round_robin`：严格按最近使用时间均匀轮询每个地址<br>• `weighted`：按地址 `weight` 权重分流 |
| `description` | string | 否 | 备注说明 |

### 6.2 `addresses[]`（纯 Watch-Only 公钥地址）

| 字段 | 类型 | 必填 | 说明 |
| :--- | :--- | :---: | :--- |
| `group_id` | string | 否 | 所属分组 ID，默认 `"default"` |
| `chain` | string | 是 | 所属链：`tron` / `bsc` / `arbitrum` / `polygon` / `base` |
| `address` | string | 是 | 收款地址（TRON 为 `T` 开头 Base58Check；EVM 为 `0x` 开头 42 位 Hex，启动时自动严格校验） |
| `label` | string | 否 | 便于在 TG 里辨认的标签，如 `"币安冷钱包-1"` |
| `weight` | int | 否 | 权重（默认 `1`，仅 `weighted` 策略生效） |
| `daily_limit_usd` | string | 否 | **单地址每日收款上限**（如 `"5000"`，留空或 `"0"` 不限）。达到上限后新单自动切到同池其他地址 |
| `max_concurrent` | int | 否 | 单地址最大同时挂单数（默认 `0` 不限） |
| `enabled` | bool | 否 | 是否参与新订单分配，默认 `true` |

### 6.3 `apps[]`（接入平台/商户）

| 字段 | 类型 | 必填 | 说明 |
| :--- | :--- | :---: | :--- |
| `app_id` | string | 是 | 平台唯一标识（请求头 `X-App-Id` 的值） |
| `name` | string | 是 | 平台名称 |
| `api_secret` | string | 推荐 | 现代 v1 REST API 与 Webhook 的 HMAC-SHA256 密钥（强烈建议 32 位以上随机字符串） |
| `bepusdt_token` | string | 否 | 若需兼容 `BEpusdt/Epusdt` 协议则填写此 Token（不同平台须使用不同 Token 以便兼容路由区分归属平台） |
| `wallet_group_id` | string | 否 | 绑定的地址池分组 ID，默认 `"default"` |
| `default_notify_url` | string | 否 | 默认异步回调 URL（下单未传 `notify_url` 时自动使用） |
| `default_redirect_url` | string | 否 | 托管收银台支付成功后的默认回跳页面 |
| `tg_chat_id` | string | 否 | 该平台专属的 TG 到账通知群/私聊 ID（留空则走 `telegram.default_notify_chat_id`） |
| `match_mode` | string | 否 | `exact`（默认精确匹配）或 `tolerance`（左闭右开容差匹配 `[expected - tol, expected + tol)`） |
| `tolerance_usd` | string | 否 | 容差模式下的允许偏差，例如 `"0.05"`（防交易所提币扣微额手续费变死单） |
| `amount_step_usd` | string | 否 | 同地址金额冲突时的递增步长：精确模式默认 `"0.01"`；容差模式下自动至少为 `2 * tolerance_usd`（如 `"0.1"`）保证区间零重叠 |
| `brand_name` / `logo_url` / `theme` / `accent_hex` | string | 否 | 该平台专属的白标收银台展示样式 |
| `enabled` | bool | 否 | 是否启用该平台，默认 `true` |

---

## 7. `chains`（链与三层多账号 RPC 池，核心防 429）

UWatch 已内置 `tron`、`bsc`、`arbitrum`、`polygon`、`base` 5 条链的官方 USDT/USDC 合约与免费公共 RPC。你只需在 `chains.<chain_name>` 下覆盖你想调整的字段（未写的字段自动继承内置默认值）。

### 7.1 单链参数

| 字段 | 默认值（以 TRON / BSC 为例） | 说明 |
| :--- | :--- | :--- |
| `enabled` | `true` | 是否启用该链监听器 |
| `poll_interval_seconds` | TRON `6` / BSC `5` | 有活跃订单时的 `balanceOf` 预检间隔（秒）。无订单时完全休眠 0 请求 |
| `fallback_log_seconds` | `90` | 兜底执行 1 次全活跃地址 `eth_getLogs` 的周期（防止同 5 秒内一进一出余额抵消） |
| `required_confirmations` | TRON `1` / BSC `3` | 普通小额订单所需区块确认数 |
| `large_amount_confirmations` | TRON `19` / BSC `15` | 金额 $\ge$ `large_amount_threshold_usd` 时强制等待的确认数 |
| `multicall3` | `0xcA11bde05977b3631167028862bE2a173976CA11` | EVM 批量余额预检合约地址（清空则自动降级 JSON-RPC Batch） |
| `tokens` | 内置官方 USDT/USDC | 可按需追加同链其他 ERC20/TRC20 稳定币白名单（需填 `symbol`、`contract`、`contract_hex`、`decimals`） |

### 7.2 三层 RPC 池（如何配置多账号彻底告别 429）

每条链支持独立配置三层节点池（TRON 额外多一个 `tron_fullnode_rpcs` 整块回执降级池）：

1. **`balance_rpcs`（轮询模式 `round-robin`）**：专跑高频、最轻量的 `Multicall3 / eth_call(balanceOf)` 与 `eth_blockNumber`，把免费公共节点全放这里均摊流量。
2. **`log_rpcs`（优先级模式 `priority`）**：余额变动时才触发，专跑小跨度 `eth_getLogs`。**把免费节点放前面，自己注册的多账号 TronGrid / Alchemy / Ankr Key 放后面兜底**，前一个 429 瞬间切下一个。
3. **`wide_log_rpcs`（优先级模式 `priority`）**：仅在新订单首次回溯或每 90s 大跨度补扫时触发，放支持 500~1000 块大跨度的节点（如 NodeReal / PublicNode / TronGrid Key）。
4. **`tron_fullnode_rpcs`（TRON 专用降级池）**：当所有 TRON `/jsonrpc` 节点不可用时，自动切到 `/wallet/gettransactioninfobyblocknum` 整块回执扫描，永不退回 200 Credits 的按地址查询。

**单个 RPC 账号节点字段说明**：

| 字段 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `name` | string | `url` | 节点别名（会在 `/health`、`/metrics` 和 TG `/rpc` 中显示，建议写 `trongrid-acc-1` 这类易辨认名字） |
| `url` | string | 必填 | RPC 地址（TRON JSON-RPC 为 `https://api.trongrid.io/jsonrpc`） |
| `headers` | map | `{}` | 自定义 HTTP Header，**多账号 TronGrid 在此分别填不同账号的 `TRON-PRO-API-KEY`** |
| `rps_limit` | float | `5` | 本地 Token Bucket 每秒请求上限（先在本地限流，不硬撞上游 429） |
| `max_block_range` | int | `10` | 该节点单次 `eth_getLogs` 允许的最大块跨度（如 BSC 免费节点 `10`，PublicNode `500`，NodeReal `1000`） |
| `cooldown_seconds` | int | `45` | 触发 429/报错后的基础冷却时间（连续失败会指数退避至最高 5 分钟） |
| `timeout_seconds` | int | `8` | 单次请求超时秒数 |

---

## 8. 三套可直接复制的场景配置配方

### 场景 A：单站点个人极简收 U（只开 TRON + BSC）

```yaml
server:
  listen: "127.0.0.1:8088"
  public_base_url: "https://pay.mysite.com"
  admin_token: "my-admin-token-change-me"
  enable_bepusdt_compat: false

database:
  path: "./data/uwatch.db"

telegram:
  enabled: true
  bot_token: "123456:ABC-DEF..."
  admin_chat_ids: [123456789]
  default_notify_chat_id: "123456789"

addresses:
  - { chain: "tron", address: "TYourTronAddr1...", label: "TRON-1" }
  - { chain: "tron", address: "TYourTronAddr2...", label: "TRON-2" }
  - { chain: "bsc",  address: "0xYourBscAddr1...", label: "BSC-1" }

apps:
  - app_id: "mysite"
    name: "MySite"
    api_secret: "my-32-char-random-secret"
    default_notify_url: "https://mysite.com/api/uwatch/webhook"
    default_redirect_url: "https://mysite.com/orders"
    brand_name: "MySite Pay"
    theme: "auto"

chains:
  arbitrum: { enabled: false }
  polygon:  { enabled: false }
  base:     { enabled: false }
```

### 场景 B：多平台共享 + 专属隔离 + 多账号 TronGrid / NodeReal 防 429

```yaml
wallet_groups:
  - { group_id: "shared", name: "自营多站共享池", strategy: "idle_first" }
  - { group_id: "client_x", name: "合作方 X 专属池", strategy: "round_robin" }

addresses:
  - { group_id: "shared",   chain: "tron", address: "TShared1...", daily_limit_usd: "3000" }
  - { group_id: "shared",   chain: "tron", address: "TShared2...", daily_limit_usd: "3000" }
  - { group_id: "shared",   chain: "bsc",  address: "0xShared1...", daily_limit_usd: "5000" }
  - { group_id: "shared",   chain: "bsc",  address: "0xShared2...", daily_limit_usd: "5000" }
  - { group_id: "client_x", chain: "bsc",  address: "0xClientX1...", daily_limit_usd: "10000" }

apps:
  - app_id: "site_a"
    name: "Site A"
    api_secret: "secret-a"
    wallet_group_id: "shared"
    default_notify_url: "https://a.com/webhook"
    match_mode: "tolerance"
    tolerance_usd: "0.05"
    amount_step_usd: "0.1"
    brand_name: "Site A"
    theme: "dark"
    accent_hex: "#10b981"

  - app_id: "site_b"
    name: "Site B"
    api_secret: "secret-b"
    wallet_group_id: "shared"
    default_notify_url: "https://b.com/webhook"
    brand_name: "Site B"
    theme: "light"
    accent_hex: "#2563eb"

  - app_id: "partner_x"
    name: "Partner X"
    api_secret: "secret-x"
    wallet_group_id: "client_x"
    default_notify_url: "https://x.com/webhook"
    tg_chat_id: "-1009876543210"

chains:
  tron:
    enabled: true
    log_rpcs:
      - name: "tron-publicnode"
        url: "https://tron-rpc.publicnode.com/jsonrpc"
        rps_limit: 3
        max_block_range: 50
      - name: "trongrid-acc-1"
        url: "https://api.trongrid.io/jsonrpc"
        headers: { TRON-PRO-API-KEY: "key-from-account-1" }
        rps_limit: 4
        max_block_range: 100
      - name: "trongrid-acc-2"
        url: "https://api.trongrid.io/jsonrpc"
        headers: { TRON-PRO-API-KEY: "key-from-account-2" }
        rps_limit: 4
        max_block_range: 100
  bsc:
    enabled: true
    wide_log_rpcs:
      - name: "nodereal-acc-1"
        url: "https://bsc-mainnet.nodereal.io/v1/your-nodereal-key-1"
        rps_limit: 5
        max_block_range: 1000
      - name: "bsc-publicnode"
        url: "https://bsc-rpc.publicnode.com"
        rps_limit: 3
        max_block_range: 500
```

### 场景 C：无缝替换现有 `BEpusdt` / `Epusdt`（含独角数卡 / 易支付 / EastFlow）

只需在 `server` 保持 `enable_bepusdt_compat: true`，并在对应 `app` 里填入你原系统的 `bepusdt_token`，把原系统的网关地址指向 `http://127.0.0.1:8088` 即可**零代码迁移**：

```yaml
server:
  listen: "127.0.0.1:8088"
  public_base_url: "https://pay.eastflow.win"
  enable_bepusdt_compat: true

apps:
  - app_id: "eastflow"
    name: "EastFlow"
    bepusdt_token: "填入原来 EASTFLOW_BEPUSDT_API_TOKEN 的值"
    wallet_group_id: "default"
    match_mode: "tolerance"
    tolerance_usd: "0.05"
    amount_step_usd: "0.1"
```
