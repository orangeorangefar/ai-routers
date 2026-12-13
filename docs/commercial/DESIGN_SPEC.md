# Commercial AI API Gateway — Architecture & Design Spec

## 1. Overview & Goals

This repository builds an autonomous-brand, production-grade, bilingual (**zh-CN / en**) commercial AI API aggregation platform on top of **`looplj/axonhub`** (Apache-2.0).

Core design objectives:
1. **Upgrade-Safe Upstream Isolation**: Keep >95% of commercial code in isolated backend (`internal/commercial/`) and frontend (`frontend/src/features/commercial/`, `frontend/src/locales/*/commercial.json`) packages with minimal, surgical hook seams into AxonHub core.
2. **Preserve AxonHub Performance Core**: Retain AxonHub's 6-layer adaptive latency-aware load balancer (TTFT/TPS), three-state circuit breaker, native protocol routing (OpenAI Chat/Responses, Anthropic Messages, Gemini, Realtime), and S3 large-body offload without adding synchronous DB bottlenecks on the hot path.
3. **Zero-Overdraw High-Concurrency Commercial Billing**:
   - Integer micro-USD accounting (`1 USD = 1,000,000 microUSD`) eliminating floating-point drift.
   - Immutable double-entry ledger (`commercial_ledger_entries`).
   - Atomic inflight balance reservation (`RedisReservationStore` via Lua script for multi-node production; `MemoryReservationStore` fallback for standalone local dev).
   - Hybrid billing: active subscription quota window first, automatic spillover to pay-as-you-go wallet balance.
   - Real-time gross profit reconciliation: revenue (usage paid from wallets plus plan sales) vs known upstream cost.
4. **Domestic China + Global Payment Readiness**:
   - Order state machine (`pending -> paid | expired | failed | refunded`) with DB-level idempotency preventing double-crediting.
   - Native pluggable gateways: **EasyPay (易支付)**, **Alipay Official (支付宝 RSA2)**, **WeChat Pay Official (微信支付 APIv3)**, **Stripe**, and an opt-in **Sandbox** gateway for local/CI verification.
5. **Growth & Self-Service Operations**:
   - Public self-registration auto-provisioning AxonHub User + personal Project + Owner project role + Commercial Wallet + welcome credit + personal invite code.
   - Batch redeem codes with atomic claim enforcement.
   - Referral/invite recharge rebates (percentage or fixed micro-USD).
6. **White-Label Bilingual Experience**:
   - Single-source-of-truth configurable brand (`AI Routers` default; configurable via YAML, env vars, and Admin Console) while preserving Apache-2.0 `NOTICE` compliance in source.
   - Public bilingual Portal (`/portal`) with live retail model pricing table and copy-paste quickstart examples (OpenAI SDK, Anthropic SDK, Claude Code, Codex, Gemini CLI, cURL).

---

## 2. Backend Architecture (`internal/commercial/`)

```
internal/commercial/
├── config.go            # YAML/Env config (brand defaults, billing rules, payment defaults)
├── money.go             # int64 micro-USD precision helpers & formatting
├── models.go            # Domain structs & DTOs
├── store.go             # Cross-dialect SQL store (SQLite / PostgreSQL / MySQL) + DDL migrations
├── reservation.go       # Atomic Inflight Balance Reservation (Redis Lua + In-Memory fallback)
├── billing.go           # Gin pre-request billing middleware & post-usage settlement hook
├── service.go           # Commercial business logic (register, wallet, plans, orders, redeem, invites, profit)
├── handlers.go          # Public, User, and Admin REST endpoints
├── fx_module.go         # Uber Fx module wiring
└── payment/
    ├── provider.go      # Gateway interface & shared crypto helpers
    ├── easypay.go       # EasyPay MD5 sign & verify
    ├── alipay.go        # Alipay Official RSA2 sign & verify
    ├── wechat.go        # WeChat Pay APIv3 RSA + AEAD_AES_256_GCM decrypt
    ├── stripe.go        # Stripe Checkout Session & HMAC-SHA256 webhook verify
    └── sandbox.go       # Local/CI test gateway (opt-in)
```

### Upstream Touchpoints (Minimal Hook Surface)
1. `conf/conf.go`: Add `Commercial commercial.Config` field + defaults.
2. `internal/server/db/ent.go`: Export `OpenSQLDB(cfg Config)` so `commercial.Store` reuses the exact same SQL dialect and pool helpers.
3. `internal/server/biz/usage_log.go`: Add `OnUsageLogRecorded func(ctx context.Context, ul *ent.UsageLog)` hook invoked right after a `UsageLog` row is saved.
4. `internal/server/server.go`: Register `commercial.Module` in `fx.New(...)` and connect `OnUsageLogRecorded`.
5. `internal/server/routes.go`: Mount commercial routes + attach `commercial.BillingMiddleware` to billable API groups (`/v1`, `/anthropic/v1`, `/jina/v1`, `/doubao/v3`, `/typesafe/v1`, `/gemini/:ver`, `/v1beta`).
6. `internal/server/static/embed.go`: Add `"/commercial"` to `apiPrefixes` so unknown commercial API paths return JSON 404.

---

## 3. Concurrency & Accounting Invariants

1. **No Float Money**: All persisted balances, charges, costs, plan prices, and rebates use `int64` micro-USD (`1_000_000 = $1.00`).
2. **Atomic Inflight Reservation**:
   - Before forwarding a billable request, `ReservationStore.Reserve(ctx, userID, reqID, reserveMicro, availableMicro, ttl)` atomically prunes expired reservations, checks `availableMicro - activeSum >= reserveMicro`, and records the reservation.
   - Under 50+ concurrent requests for the same user with balance equal to 3× `reserveMicro`, at most 3 concurrent requests can pass simultaneously; the rest receive HTTP `402 Payment Required` immediately before hitting upstream providers.
   - `defer Release(userID, reqID)` always cleans up even on upstream error, timeout, or client disconnect.
3. **Idempotent Settlement & Order Fulfillment**:
   - `commercial_usage_settlements` has a `UNIQUE(usage_log_id)` constraint so a usage record is never charged twice.
   - `commercial_orders` transitions `pending -> paid` via `UPDATE ... WHERE order_no = ? AND status = 'pending'`; checking `RowsAffected() == 1` guarantees duplicate payment webhooks can never double-credit a wallet or trigger duplicate referral rebates.
4. **Atomic Redeem Claims**:
   - `commercial_redeem_codes` updates with `WHERE id = ? AND enabled = 1 AND used_count < max_uses` plus `UNIQUE(redeem_code_id, user_id)` in `commercial_redeem_claims`.

---

## 4. Frontend Architecture

- `frontend/src/config/brand.ts` — Default brand config + `usePublicBrand()` hook pulling live runtime brand settings from `GET /commercial/public/brand`.
- `frontend/src/locales/en/commercial.json` & `frontend/src/locales/zh-CN/commercial.json` — Complete bilingual translation namespaces auto-loaded by `frontend/src/lib/i18n.ts`.
- `frontend/src/features/commercial/` — Isolated commercial UI:
  - `portal/` — Public bilingual landing page, live retail model pricing table, and developer integration docs (`/portal`).
  - `billing/` — User Wallet, Top-Up Checkout (Alipay / WeChat / EasyPay / Stripe / Sandbox), Ledger, Subscriptions, Redeem Codes, Invite & Rebates (`/billing`).
  - `admin/` — Gross Profit & Revenue Dashboard, Orders, Payment & Brand Settings, Plan Manager, Redeem Batch Generator, User Wallet Manager (`/commercial`).
- Auth integration:
  - `/sign-up` supports both commercial public self-registration (with optional `?ref=` invite code) and upstream `?invite=` invitation registration.
  - `/sign-in` links cleanly to `/sign-up` and `/portal` and includes a quick zh/en language switcher.

---

## 5. Production Deployment (`deploy/commercial/`)

- `docker-compose.prod.yml`: gateway (pinned GHCR image tag) + PostgreSQL 16 + Redis 7 + nginx, plus certbot (certificate renewal) and backup (scheduled `pg_dump`) services; log rotation, memory limits and healthchecks on every service; only nginx publishes ports.
- `nginx.conf`: HTTPS with Let's Encrypt (port 80 redirects), HSTS, CSP and other security headers, runtime DNS re-resolution of the gateway, SSE streaming (`proxy_buffering off`, long read timeout), WebSocket upgrade (`/v1/realtime`, `/v1/responses`), `underscores_in_headers on`, and edge rate limiting.
- `init-letsencrypt.sh` (first certificate) and `backup.sh` (dumps, healthcheck, restore steps).
- `config.commercial.example.yml` & `.env.commercial.example`: production configuration template with Redis cache/in-flight reservation, commercial defaults and required secrets; OTLP metrics stay off until an exporter is configured.
- Operating procedures: [DEPLOYMENT.md](DEPLOYMENT.md).
