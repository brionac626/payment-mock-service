# Payment Mock Service (`payment-mock-service`)

獨立、可重複使用且可擴充的 Mock 金流微服務（**Go `1.27.5` + Echo v4**），由 [`commerce-backend`](https://github.com/brionac626/commerce-backend) 的 `payment-mock` 模組抽離升級而成，讓後續所有 Demo 專案都能直接共用。

## 核心特色

- **100% 向後相容 `commerce-backend` v1 契約**：完全相容 `payment-mock.openapi.yaml` 端點、Headers（`X-Merchant-Api-Key`、`X-Payment-Event-Id`、`X-Payment-Signature`）、HMAC-SHA256 格式（`t=<unix>,v1=<hex>`）、RFC 7807 錯誤格式與環境變數（`PORT`、`PUBLIC_BASE_URL`、`MERCHANT_API_KEY`、`WEBHOOK_SECRET`、`DATABASE_URL`）。
- **可插拔儲存層（`memory` / `sqlite` / `postgres`）**：
  - 未指定 `STORAGE_DRIVER` 時自動偵測：`postgres://` URL → PostgreSQL；設定 `SQLITE_PATH` → 純 Go SQLite（免 CGO）；否則預設 `memory` 零依賴啟動。
- **Multi-Merchant 多商戶隔離**：支援 `MERCHANTS_CONFIG` YAML 宣告多組商戶或透過 Console 動態建立，各自擁有獨立 API Key、Webhook Secret、品牌樣式、預設回呼 URL、幣別與故障注入設定。
- **完整交易生命週期與故障注入**：
  - 支援 `PENDING` / `AWAITING_ACTION` / `AUTHORIZED` / `SUCCEEDED` / `PARTIALLY_REFUNDED` / `REFUNDED` / `FAILED` / `EXPIRED` / `VOIDED`。
  - 支援信用卡 3DS、預授權／請款／取消授權（Auth / Capture / Void）、部分與全額退款、ATM 虛擬帳號與超商代碼非同步繳費流程。
  - **支援雙向出金（Payouts）**：獨立 `/api/v1/payouts` API、`PENDING → PROCESSING → SUCCEEDED / FAILED` 狀態機、Outbox Webhook、故障注入與 `pkg/mockpay` SDK 方法，維持既有 Pay-in v1 100% 相容。
  - 支援 `webhookDelayMs`、`corruptSignature`、`duplicateDeliveryCount`、`autoOutcome` 與背景逾期掃描（Expiry Sweeper）。
- **持久化 Webhook Outbox 與即時重簽**：重試與手動 Replay 會在派發當下以最新時間戳重算簽章，同時維持相同 `eventId` 與 `payload` 供消費端驗證冪等性。
- **可擴充 `ProviderProfile` 協定層**：內建 `standard`（v1）與 `stripe-compat` 示範轉接器，詳見 [docs/extending-providers.md](docs/extending-providers.md)。
- **內嵌雙 UI（零 Node 建置）**：品牌化結帳模擬頁 `/checkout/:sessionId` 與開發者控制台 `/console`。
- **零外部依賴 Go SDK**：`github.com/brionac626/payment-mock-service/pkg/mockpay` 僅依賴 Go 標準函式庫。

## 快速啟動

### 1. 零依賴直接啟動（Memory）
```bash
go run ./cmd/server
# Console: http://localhost:8081/console
```

### 2. 單檔持久化啟動（純 Go SQLite）
```bash
STORAGE_DRIVER=sqlite SQLITE_PATH=./data/payment-mock.db go run ./cmd/server
```

### 3. Docker Compose
```bash
# 預設單容器（SQLite 持久化）
docker compose up -d --build

# 切換至 PostgreSQL 16
docker compose --profile postgres up -d --build
```

## Go SDK 使用範例（`pkg/mockpay`）

```go
import "github.com/brionac626/payment-mock-service/pkg/mockpay"

client := mockpay.NewClient("http://localhost:8081", "dev-merchant-api-key", "dev-webhook-hmac-secret")

sess, err := client.CreateSession(ctx, mockpay.CreateSessionRequest{
    OrderID:     "ord_1001", // 支援 UUID、ULID、數字或自訂字串
    OrderNumber: "ORD-20261230-0001",
    Amount:      mockpay.Money{AmountMinor: 1280, Currency: "TWD"},
    WebhookURL:  "http://localhost:8080/api/v1/webhooks/payment",
    ReturnURL:   "http://localhost:3000/checkout/result",
}, mockpay.WithIdempotencyKey("idem-ord-1001"))

// Webhook handler 驗章與解析
evt, err := client.VerifyAndParseWebhook(rawBody, headers)
```

## API 契約與擴充文件

- OpenAPI 3.1.0 規格：[api/openapi.yaml](api/openapi.yaml)
- 擴充金流協定指南：[docs/extending-providers.md](docs/extending-providers.md)
- 多商戶範例設定：[configs/merchants.example.yaml](configs/merchants.example.yaml)

## 驗證指令

```bash
go vet ./...
go list -f '{{.Imports}}' ./pkg/mockpay
go test -race -v ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/payment-mock-service ./cmd/server
```
