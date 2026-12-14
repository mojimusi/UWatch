# UWatch 开发对接、收银台定制与运维手册

本文档覆盖 UWatch 的全部接入方式：**现代 v1 REST API（含多语言签名/验签代码）**、**无头前端集成**、**白标托管收银台定制**、**BEpusdt 兼容协议**、**管理员 API** 以及 **Telegram Bot 运维**。

---

## 1. 现代 v1 REST API 接入

### 1.1 请求签名规则（防篡改 & 300s 防重放）

调用 `/api/v1/orders*` 商户接口时，在 HTTP Header 中附加 3 个字段：

| Header | 说明 |
| :--- | :--- |
| `X-App-Id` | 平台 `app_id`（对应 `config.yaml` 中的 `apps[].app_id`） |
| `X-Timestamp` | 当前 Unix 秒时间戳（字符串，与服务端偏差须在 ±300 秒内） |
| `X-Signature` | 小写 hex：`HMAC_SHA256(api_secret, timestamp + "\n" + METHOD + "\n" + PATH + "\n" + sha256_hex(raw_body))` |

> 注意：`METHOD` 为大写（`POST` / `GET`），`PATH` 为不含域名的路径（如 `/api/v1/orders`），`GET` 请求的 `raw_body` 为空字节 `""`（其 SHA-256 为 `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`）。

### 1.2 创建收款订单 `POST /api/v1/orders`

**请求体 JSON**：

```json
{
  "merchant_order_id": "ORDER_20261215_001",
  "chain": "tron",
  "token": "USDT",
  "amount": "19.9",
  "notify_url": "https://your-site.com/api/uwatch/webhook",
  "redirect_url": "https://your-site.com/pay/success",
  "ttl_seconds": 900,
  "wallet_group_id": ""
}
```

- `merchant_order_id`（必填）：业务系统唯一订单号，**同平台同单号重复调用具备幂等性**（直接返回原订单，不会重复占地址）。
- `chain`（必填）：`tron` / `bsc` / `arbitrum` / `polygon` / `base`。
- `token`（选填，默认 `USDT`）：`USDT` 或 `USDC`。
- `amount`（必填）：**字符串格式十进制金额**（严禁浮点误差，最多 6 位小数）。
- `notify_url` / `redirect_url` / `ttl_seconds` / `wallet_group_id`（均选填，留空自动继承该平台默认配置）。

**响应示例**：

```json
{
  "ok": true,
  "idempotent": false,
  "order": {
    "order_id": "ord_31cf862971a7305d81053c1d",
    "app_id": "my_shop",
    "merchant_order_id": "ORDER_20261215_001",
    "chain": "tron",
    "chain_name": "TRON (TRC20)",
    "token": "USDT",
    "receive_address": "TYourTronAddress1...",
    "base_amount": "19.9",
    "expected_amount": "19.9",
    "paid_amount": "0",
    "status": "pending",
    "required_confirmations": 1,
    "expires_at": 1765739500,
    "status_token": "st_88a1bc...",
    "checkout_url": "https://pay.yourdomain.com/pay/ord_31cf862971a7305d81053c1d?token=st_88a1bc...",
    "status_url": "https://pay.yourdomain.com/api/v1/public/orders/ord_31cf862971a7305d81053c1d/status?token=st_88a1bc...",
    "qr_svg_url": "https://pay.yourdomain.com/api/v1/public/orders/ord_31cf862971a7305d81053c1d/qr.svg?token=st_88a1bc...",
    "verify_tx_url": "https://pay.yourdomain.com/api/v1/public/orders/ord_31cf862971a7305d81053c1d/verify-tx?token=st_88a1bc..."
  }
}
```

### 1.3 其他商户订单接口

- **查询订单**：`GET /api/v1/orders/{order_id}`（需 `X-App-Id` + 签名）
- **取消订单（立即释放地址金额槽位）**：`POST /api/v1/orders/{order_id}/cancel`
- **服务端代提交 TxHash 秒核销**：`POST /api/v1/orders/{order_id}/verify-tx`，Body：`{"tx_hash": "..."}`

---

## 2. 多语言签名下单 & Webhook 验签代码示例

### Python 3 示例（`httpx` / `requests`）

```python
import hashlib
import hmac
import json
import time
import urllib.request

UWATCH_BASE = "http://127.0.0.1:8088"
APP_ID = "my_shop"
API_SECRET = "replace-with-hmac-secret"


def sign_request(method: str, path: str, body: bytes, ts: str) -> str:
    body_hash = hashlib.sha256(body).hexdigest()
    canonical = f"{ts}\n{method.upper()}\n{path}\n{body_hash}".encode("utf-8")
    return hmac.new(API_SECRET.encode("utf-8"), canonical, hashlib.sha256).hexdigest()


def create_order(merchant_order_id: str, chain: str, amount: str) -> dict:
    path = "/api/v1/orders"
    body = json.dumps({
        "merchant_order_id": merchant_order_id,
        "chain": chain,
        "token": "USDT",
        "amount": amount,
    }).encode("utf-8")
    ts = str(int(time.time()))
    req = urllib.request.Request(
        UWATCH_BASE + path,
        data=body,
        method="POST",
        headers={
            "Content-Type": "application/json",
            "X-App-Id": APP_ID,
            "X-Timestamp": ts,
            "X-Signature": sign_request("POST", path, body, ts),
        },
    )
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read().decode("utf-8"))


def verify_webhook(raw_body: bytes, timestamp: str, signature_header: str) -> bool:
    """校验 UWatch v1 Webhook 回调签名（FastAPI / Flask / Django 通用）。"""
    mac = hmac.new(
        API_SECRET.encode("utf-8"),
        timestamp.encode("utf-8") + b"." + raw_body,
        hashlib.sha256,
    ).hexdigest()
    expected = "sha256=" + mac
    return hmac.compare_digest(expected, (signature_header or "").strip())
```

### Node.js / TypeScript 示例

```ts
import crypto from "node:crypto";

const UWATCH_BASE = "http://127.0.0.1:8088";
const APP_ID = "my_shop";
const API_SECRET = "replace-with-hmac-secret";

export async function createOrder(merchantOrderId: string, chain: string, amount: string) {
  const path = "/api/v1/orders";
  const body = JSON.stringify({ merchant_order_id: merchantOrderId, chain, token: "USDT", amount });
  const ts = String(Math.floor(Date.now() / 1000));
  const bodyHash = crypto.createHash("sha256").update(body).digest("hex");
  const sig = crypto
    .createHmac("sha256", API_SECRET)
    .update(`${ts}\nPOST\n${path}\n${bodyHash}`)
    .digest("hex");

  const res = await fetch(UWATCH_BASE + path, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-App-Id": APP_ID,
      "X-Timestamp": ts,
      "X-Signature": sig,
    },
    body,
  });
  return res.json();
}

export function verifyWebhook(rawBody: Buffer, ts: string, sigHeader: string): boolean {
  const expected =
    "sha256=" +
    crypto.createHmac("sha256", API_SECRET).update(`${ts}.`).update(rawBody).digest("hex");
  return crypto.timingSafeEqual(Buffer.from(expected), Buffer.from(sigHeader || ""));
}
```

### Go 示例

可直接复用 `github.com/mojimusi/UWatch/internal/service` 中的签名规范（`SignV1Request` / `SignV1Webhook`），使用标准库 `crypto/hmac` + `crypto/sha256`，无需任何第三方库。

---

## 3. Webhook 异步回调协议与重试机制

订单变为 `paid`（无论是链上自动监听、用户自助 `verify-tx` 还是管理员 TG 一键补单）都会自动写入 SQLite 持久化回调队列并投递：

- **v1 协议 Header**：
  - `X-UWatch-App`: 平台 `app_id`
  - `X-UWatch-Timestamp`: Unix 秒时间戳
  - `X-UWatch-Signature`: `sha256=<HMAC_SHA256(api_secret, ts + "." + raw_body)>`
- **v1 回调 JSON**：
  ```json
  {
    "event": "order.paid",
    "order_id": "ord_31cf862971a7305d81053c1d",
    "app_id": "my_shop",
    "merchant_order_id": "ORDER_20261215_001",
    "chain": "tron",
    "token": "USDT",
    "receive_address": "TYourTronAddress1...",
    "base_amount": "19.9",
    "expected_amount": "19.9",
    "paid_amount": "19.9",
    "status": "paid",
    "tx_hash": "9a8b7c...",
    "log_index": 0,
    "paid_at": 1765738812
  }
  ```
- **确认与重试规则**：业务后端处理幂等发货后返回任意 **HTTP `2xx`** 即视为投递成功；若超时或返回非 2xx，UWatch 自动按 **`5s → 15s → 60s → 5m → 15m → 1h`** 阶梯重试；6 次均失败后标为死信并给管理员推送带 **🔁 重新投递回调** 按钮的 Telegram 告警。

---

## 4. 两种前端接入模式（自己画 vs 用内置收银台）

### 模式 A：纯无头 Headless（自己画支付弹窗，100% 自由）

下单后把 `order` JSON 中的以下字段传给你自己的前端即可（**全程不暴露 `api_secret`**，已开启跨域 CORS）：

1. 展示 `receive_address` 和 `expected_amount`（注意用 `expected_amount`，而非 `base_amount`，防止并发溢出的微调尾数没展示给用户）。
2. 二维码图片直接 `<img src="{qr_svg_url}" />`（UWatch 纯 Go 实时渲染高清矢量 SVG）。
3. 每 4~5 秒轮询 `GET {status_url}`，一旦 `order.status === "paid"` 即刷新界面。
4. 可在自己页面放一个“粘贴 TxHash 秒确认”输入框，提交 `POST {verify_tx_url}`（Body `{"tx_hash": "..."}`）。

### 模式 B：白标托管收银台（0 前端代码，1 行跳转）

直接让用户跳转 `order.checkout_url`（或嵌入 `<iframe>`）：
- 每个平台可在 `config.yaml` 中单独配置 `brand_name`、`logo_url`、`theme`（`light`/`dark`/`auto`）、`accent_hex`。
- **深度魔改收银台 UI**：在 `config.yaml` 设置 `checkout.custom_dir: "./my_checkout"`，将 [internal/api/static/checkout.html](../internal/api/static/checkout.html) 复制进去自由修改即可，刷新浏览器实时生效，无需重新编译二进制。

---

## 5. BEpusdt / Epusdt 兼容层（零代码迁移）

当 `server.enable_bepusdt_compat: true` 时，UWatch 自动暴露以下兼容路由（MD5 签名算法与 `v03413/BEpusdt` 完全一致）：

- `POST /api/v1/order/create-transaction`
- `POST /api/v1/order/cancel-transaction`

支持的 `trade_type` 映射表：

| `trade_type` | 对应链与代币 |
| :--- | :--- |
| `usdt.trc20` / `trc20`（默认） | `tron` / `USDT` |
| `usdc.trc20` | `tron` / `USDC` |
| `usdt.bep20` / `usdt.bsc` / `bep20` | `bsc` / `USDT` |
| `usdc.bep20` / `usdc.bsc` | `bsc` / `USDC` |
| `usdt.arbitrum` / `usdc.arbitrum` | `arbitrum` / `USDT`, `USDC` |
| `usdt.polygon` / `usdc.polygon` | `polygon` / `USDT`, `USDC` |
| `usdt.base` / `usdc.base` | `base` / `USDT`, `USDC` |

回调时自动按 BEpusdt 格式推送（包含 `trade_id`、`order_id`、`amount`、`actual_amount`、`token`、`block_transaction_id`、`status: 2`、`signature`），原有业务后端无需任何改动。

---

## 6. 管理员 HTTP API（热运维地址池与平台）

所有 `/api/v1/admin/*` 接口需在 Header 中携带 `Authorization: Bearer <server.admin_token>`：

```bash
# 1. 查看所有收款地址池
curl -H "Authorization: Bearer $ADMIN_TOKEN" \
  "http://127.0.0.1:8088/api/v1/admin/addresses"

# 2. 热添加一个 TRON 收款地址（支持设置每日限额）
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"group_id":"default","chain":"tron","address":"TNewAddr...","label":"新钱包","daily_limit_usd":"5000"}' \
  "http://127.0.0.1:8088/api/v1/admin/addresses"

# 3. 平滑停用地址 ID=1（不再分配新单，在途旧单继续监听）
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"enabled":false}' \
  "http://127.0.0.1:8088/api/v1/admin/addresses/1/toggle"

# 4. 人工确认补单（并自动触发 Webhook 回调）
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "http://127.0.0.1:8088/api/v1/admin/orders/ord_xxx/confirm"
```

---

## 7. 监控与可观测性

- **`GET /health`**：返回服务运行时长、当前活跃待支付单数、以及每条链的最近一轮扫描状态（如 `idle_zero_rpc` / `balance_unchanged` / `balance_changed`）和三层 RPC 池各账号的健康状态、429 次数与冷却剩余秒数。
- **`GET /metrics`**：标准 Prometheus 文本指标，可直接接入 Grafana 监控：
  - `uwatch_active_orders`
  - `uwatch_rpc_requests_total{chain,pool,provider}`
  - `uwatch_rpc_429_total{chain,pool,provider}`
  - `uwatch_rpc_healthy{chain,pool,provider}`
