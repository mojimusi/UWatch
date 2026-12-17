# UWatch 对接与使用指南

支持三种零门槛接入方式：
1. **现代 REST API（Headless 无头 / 白标收银台）**
2. **BEpusdt / Epusdt 兼容协议（老项目 0 改代码迁移）**
3. **Telegram Bot 快捷收款与日常运维**

---

## 1. 现代 REST API 接入

> 单站模式（未写 `apps`）下，`X-App-Id` 填 `"default"`，密钥填 `config.yaml` 里的 `secret`。

### 1.1 签名规则
- `X-App-Id`: 平台 ID（单站填 `"default"`）
- `X-Timestamp`: 当前 Unix 秒时间戳（允许 ±300s）
- `X-Signature`: 小写 hex `HMAC_SHA256(secret, timestamp + "\n" + METHOD + "\n" + PATH + "\n" + sha256_hex(raw_body))`

### 1.2 核心接口

| 接口 | 用途 |
| :--- | :--- |
| `POST /api/v1/orders` | 创建订单（同平台同 `merchant_order_id` 幂等） |
| `GET /api/v1/orders/{order_id}` | 查询订单状态 |
| `POST /api/v1/orders/{order_id}/cancel` | 取消订单并立即释放地址槽位 |
| `POST /api/v1/orders/{order_id}/verify-tx` | 提交 `{"tx_hash": "..."}` 秒级链上回执核销 |

**下单请求体**：
```json
{
  "merchant_order_id": "ORDER_1001",
  "chain": "tron",
  "token": "USDT",
  "fiat": "USD",
  "amount": "19.9",
  "notify_url": "https://your-site.com/webhook",
  "redirect_url": "https://your-site.com/done"
}
```
> `fiat` 支持 `"USD"` / `"USDT"`（默认，1:1 按 U 收款）与 **`"CNY"`**（自动按 USDT/CNY 实时汇率或 `cny_rate` 折算成 2 位小数 USDT 监听，响应与回调同时返回 `fiat`、`fiat_amount` 与 `expected_amount`）。

**下单返回（同时给齐无头前端与托管收银台全部链接）**：
```json
{
  "ok": true,
  "order": {
    "order_id": "ord_31cf862971a7305d81053c1d",
    "chain": "tron",
    "token": "USDT",
    "receive_address": "TYourTronAddr1...",
    "expected_amount": "19.9",
    "status": "pending",
    "expires_at": 1765739500,
    "checkout_url": "https://pay.example.com/pay/ord_31cf...?token=st_...",
    "status_url": "https://pay.example.com/api/v1/public/orders/ord_31cf.../status?token=st_...",
    "qr_svg_url": "https://pay.example.com/api/v1/public/orders/ord_31cf.../qr.svg?token=st_...",
    "verify_tx_url": "https://pay.example.com/api/v1/public/orders/ord_31cf.../verify-tx?token=st_..."
  }
}
```

### 1.3 Python / Node.js 下单与 Webhook 验签代码

**Python 3（零外部依赖）：**
```python
import hashlib, hmac, json, time, urllib.request

BASE = "http://127.0.0.1:8088"
APP_ID = "default"
SECRET = "your-secret"

def create_order(merchant_order_id: str, chain: str, amount: str) -> dict:
    path = "/api/v1/orders"
    body = json.dumps({"merchant_order_id": merchant_order_id, "chain": chain, "token": "USDT", "amount": amount}).encode()
    ts = str(int(time.time()))
    canonical = f"{ts}\nPOST\n{path}\n{hashlib.sha256(body).hexdigest()}".encode()
    sig = hmac.new(SECRET.encode(), canonical, hashlib.sha256).hexdigest()
    req = urllib.request.Request(BASE + path, data=body, method="POST", headers={
        "Content-Type": "application/json", "X-App-Id": APP_ID, "X-Timestamp": ts, "X-Signature": sig,
    })
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read().decode())

def verify_webhook(raw_body: bytes, ts: str, sig_header: str) -> bool:
    expected = "sha256=" + hmac.new(SECRET.encode(), ts.encode() + b"." + raw_body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, (sig_header or "").strip())
```

**Node.js / TypeScript：**
```ts
import crypto from "node:crypto";

const BASE = "http://127.0.0.1:8088", APP_ID = "default", SECRET = "your-secret";

export async function createOrder(merchantOrderId: string, chain: string, amount: string) {
  const path = "/api/v1/orders";
  const body = JSON.stringify({ merchant_order_id: merchantOrderId, chain, token: "USDT", amount });
  const ts = String(Math.floor(Date.now() / 1000));
  const bodyHash = crypto.createHash("sha256").update(body).digest("hex");
  const sig = crypto.createHmac("sha256", SECRET).update(`${ts}\nPOST\n${path}\n${bodyHash}`).digest("hex");
  const res = await fetch(BASE + path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-App-Id": APP_ID, "X-Timestamp": ts, "X-Signature": sig },
    body,
  });
  return res.json();
}

export function verifyWebhook(rawBody: Buffer, ts: string, sigHeader: string): boolean {
  const expected = "sha256=" + crypto.createHmac("sha256", SECRET).update(`${ts}.`).update(rawBody).digest("hex");
  return crypto.timingSafeEqual(Buffer.from(expected), Buffer.from(sigHeader || ""));
}
```

---

## 2. Webhook 回调说明

到账后 UWatch 立即向 `notify_url` 发送 HTTP POST：
- Header：`X-UWatch-App`、`X-UWatch-Timestamp`、`X-UWatch-Signature`（`sha256=...`）
- Body：包含 `order_id`、`merchant_order_id`、`chain`、`token`、`receive_address`、`expected_amount`、`paid_amount`、`tx_hash`、`paid_at`
- 业务端返回任意 **HTTP `2xx`** 即确认成功；失败按 **`5s → 15s → 1m → 5m → 15m → 1h`** 自动重试，6 次失败推送 TG 一键重发按钮。

---

## 3. 前端收银台（自己画 vs 用内置）

- **自己画页面（Headless）**：前端直接使用下单返回的 `receive_address`、`expected_amount`，二维码直接 `<img src="{qr_svg_url}" />`，轮询 `GET {status_url}`，自助核销提交 `POST {verify_tx_url}`（全公开 CORS 接口，无需暴露密钥）。
- **直接用内置收银台**：1 行跳转到 `checkout_url` 即可（带倒计时、二维码、复制、粘贴 TxHash 秒核销）。想改样式就在 `config.yaml` 配 `checkout_dir: "./my_theme"` 并把 `internal/api/static/checkout.html` 复制进去自由修改。

---

## 4. BEpusdt / Epusdt / Dujiao-Next 无缝兼容（零代码迁移）

默认开启 `/api/v1/order/create-transaction` 与 `/api/v1/order/cancel-transaction`，已逐字段对齐 `v03413/BEpusdt` 与 **`dujiao-next v1.6.1`**：
- 把原系统的网关 URL 改为 UWatch 地址、Token 填入对应 `secret` 即可直接切换。
- 支持 `fiat: "CNY"` 自动实时折算 USDT（或 `cny_rate` 固定汇率）与 `fiat: "USD"` 1:1 计价；响应 `data.fiat`、`data.amount`、`data.actual_amount` 均为标准 `string`，回调原样回填法币 `amount` 与实收 `actual_amount`。
- 支持 `trade_type`：`usdt.trc20` / `usdc.trc20` / `usdt.bep20` / `usdc.bep20` / `usdt.arbitrum` / `usdc.arbitrum` / `usdt.polygon` / `usdc.polygon` / `usdt.base` / `usdc.base`。

---

## 5. 运维与监控

- **热管理接口**（Header `Authorization: Bearer <secret>`）：
  - `GET /api/v1/admin/addresses` · `POST /api/v1/admin/addresses`（热加地址）
  - `POST /api/v1/admin/addresses/{id}/toggle`（`{"enabled": false}` 平滑停用不丢旧单）
  - `POST /api/v1/admin/orders/{order_id}/confirm`（人工补单）
- **健康检查与指标**：
  - `GET /health`：查看活跃订单数、各链扫描状态与每个 RPC 账号的 429 计数及冷却倒计时
  - `GET /metrics`：标准 Prometheus 指标
