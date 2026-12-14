# UWatch — 极轻量、永不乱撞 429 的多链收 U 支付引擎（Go）

> **零私钥（Watch-Only）· SQLite 单文件 · $O(1)$ 批量预检省 99.5% 额度 · 多平台多地址池轮询 · 多 RPC 账号防 429 熔断 · TRON + 全系 EVM**

## 为什么重写一个开源收 U 引擎？

市面上多数开源收 U Bot / 支付网关（`epusdt`、`TokenPay` 及各类脚本）存在四大通病：
1. **$O(N)$ 按地址死循环轮询**：TronGrid 单地址查 TRC20 流水消耗 200 Credits/次，挂 10 个地址每 5 秒查一次不到 2 小时就打穿 300 万/天免费额度，立刻 `429 Too Many Requests`。
2. **无订单 24h 空转 + 单节点硬怼**：没订单也在烧配额；遇到 429 不冷却、不切节点，直接 Retry Storm 或掉单。
3. **不支持多平台多地址优雅轮询**：要么只能单地址强加小数尾数，要么用 HD 钱包一单一址导致 TRON 归集单笔烧掉 13~27 TRX 手续费。
4. **安全盲区**：漏校验 `contractRet == "SUCCESS"` 遭 `OUT_OF_ENERGY`/`REVERT` 假充值白嫖；只解析直接 `transfer` 导致交易所批量提币合约漏单。

## UWatch 核心特性

- **省 99.5%+ RPC 额度的三段式 $O(1)$ 监听引擎**
  - **零空转休眠**：无待支付/宽限期订单时 **0 RPC 请求**。
  - **Multicall3 批量 `balanceOf` 预检**：全系 EVM 通过确定性合约 `Multicall3.aggregate3` 把当前所有活跃地址合并为 **1 次免费公共节点 `eth_call`**；99% 周期余额不变直接跳过 `eth_getLogs`（付费/日志节点消耗 = 0）；仅对余额变动的精准地址发 **1 次**定向 `eth_getLogs`；每 90 秒低频兜底防“同周期一进一出抵消”。
  - **TRON 原生 `/jsonrpc` 统一抽象 + 整块回执降级**：利用 `java-tron` 原生 `eth_getLogs`（`topics[2]` 最多批查 1,000 地址），节点异常时自动降级 `/wallet/gettransactioninfobyblocknum`（同样 $O(1)$ 且严验 `receipt.result == "SUCCESS"`）。
- **三层多账号防 429 RPC 池**
  - 每条链独立配置 `balance_rpcs`（免费轮询）、`log_rpcs`（小跨度优先级）、`wide_log_rpcs`（大跨度补扫）。
  - 支持配置多个不同账号的 TronGrid / Alchemy / NodeReal Key，每个账号独立 Header、本地 Token Bucket 限流、命中 429 毫秒级熔断切换 + 指数退避 + TG 节流告警。
- **多平台（Multi-App）× 多地址池（Wallet Groups）解耦**
  - 多业务平台既可**共享主地址池**（SQLite 部分唯一索引锁死活跃槽位互不串单，回调精准路由回各自 `notify_url`），也可绑定**专属隔离池**。
  - **空闲地址独占优先**（免加小数尾数，直接付整额）$\rightarrow$ 池满溢出自动步长降级；支持单地址每日限额与平滑下线（停用不丢旧单）。
- **双模接入 + 双协议兼容**
  - **纯 Headless API**：下单直接返回完整 JSON + 公开状态轮询 + 纯 Go 生成矢量 SVG 二维码（`/qr.svg`）+ **自助粘贴 `TxHash` 秒级核销**。
  - **白标托管收银台（Go `embed`）**：开箱即用，按平台注入名称/Logo/主色/深浅主题，支持 `checkout.custom_dir` 外部 HTML 覆盖定制。
  - **BEpusdt / Epusdt 兼容层**：内置 `/api/v1/order/create-transaction` 与 MD5 验签，老项目与发卡网 0 改代码即可迁移。
- **Telegram 管理与异常审批 Bot**
  - 指令：`/apps`、`/addr list|add|enable|disable`、`/rpc`、`/order <id>`、`/confirm <id>`、`/pay`。
  - 异常单（少付 `underpaid` / 多付 `overpaid` / 超时宽限期迟付 `late_paid`）与 Webhook 死信自动推送 **Inline 按钮一键补单/重发**。
- **极简部署**
  - 纯 Go 零 CGO 编译（`CGO_ENABLED=0`），SQLite WAL 单文件，单二进制运行常驻内存 < 25MB。

## 支持链与内置官方合约白名单

| 链 | 标识符 | 内置白名单代币 | 默认精度处理 |
| :--- | :--- | :--- | :--- |
| TRON (TRC20) | `tron` | `USDT`, `USDC` | 6 decimals |
| BNB Smart Chain (BEP20) | `bsc` | `USDT`, `USDC` | **18 decimals**（自动精确归一） |
| Arbitrum One | `arbitrum` | `USDT`, `USDC` | 6 decimals |
| Polygon PoS | `polygon` | `USDT`, `USDC` | 6 decimals |
| Base Mainnet | `base` | `USDC`, `USDT` | 6 decimals |

## 快速启动

```bash
cp config.example.yaml config.yaml
# 编辑 config.yaml 填入你的收款地址与平台密钥

# 纯 Go 编译单二进制
CGO_ENABLED=0 go build -o uwatch ./cmd/server
./uwatch -config config.yaml
```

或使用 Docker Compose：

```bash
docker compose up -d
```

## 现代 REST API 鉴权规则

所有 `/api/v1/orders*` 商户接口使用 HMAC-SHA256 签名防篡改与 300s 防重放：
- `X-App-Id`: 平台 ID
- `X-Timestamp`: 当前 Unix 秒时间戳
- `X-Signature`: `HMAC_SHA256(api_secret, timestamp + "\n" + METHOD + "\n" + PATH + "\n" + sha256_hex(body))`

Webhook 回调 Header：
- `X-UWatch-App`: 平台 ID
- `X-UWatch-Timestamp`: Unix 秒时间戳
- `X-UWatch-Signature`: `sha256=` + `HMAC_SHA256(api_secret, timestamp + "." + raw_body)`

## 监控与健康检查

- `GET /health`：返回活跃订单数与每条链三层 RPC 池各账号实时健康度、冷却剩余秒数。
- `GET /metrics`：Prometheus 格式指标（`uwatch_active_orders`、`uwatch_rpc_requests_total`、`uwatch_rpc_429_total`、`uwatch_rpc_healthy`）。
