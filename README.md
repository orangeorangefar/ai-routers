# AI Routers

**Route every AI model on one unified cloud.** · **统一路由全球大模型，毫秒级生产交付。**

AI Routers is an open-source, commercial-ready **AI API Aggregation & Adaptive Routing Gateway** engineered in **Go + React 19 + TypeScript**. It exposes native **OpenAI Chat / Responses / Realtime / Images / Videos**, **Anthropic Messages (Claude Code)**, **Codex CLI**, and **Google Gemini** protocols behind a single API key, paired with a Vercel-inspired Geist design system and a hardened double-entry commercial billing engine.

---

## Key Capabilities / 核心能力

- **Adaptive Latency & TPS Routing（自适应延迟评分路由）**: Continuous 6-layer scoring on TTFT, output TPS, error rate, and 429 cooldowns with sub-100ms automatic failover and three-state circuit breaking.
- **Zero-Rewrite Multi-Protocol Passthrough（多协议原生透传）**: Drop-in compatibility for OpenAI SDK, Anthropic SDK, Claude Code, Codex CLI, Cursor, Gemini CLI, and Realtime WebSocket streams.
- **Zero-Overdraw Commercial Billing Engine（并发防刷穿商业计费）**:
  - Integer `int64` micro-USD (`1 USD = 1,000,000 microUSD`) double-entry ledger.
  - Redis Lua / in-memory atomic in-flight reservation preventing concurrent balance drain & subscription double-spend.
  - Enforced across **all** inference paths (`/v1/*`, `/anthropic/*`, `/gemini/*`, `/v1beta/*`, `/v1/realtime*`, `/codex/*`, `/admin/playground/chat`) with dynamic high-cost reserves (`/videos`, `/images`, `/realtime`).
  - Day-based subscription plans (e.g. 30 days) with daily and whole-period quotas, a per-plan `allowed_models` whitelist (supports prefix globs like `deepseek-*`), and automatic wallet spillover.
- **Multi-Gateway Domestic & Global Payments（海内外多渠道支付）**:
  - EasyPay (易支付 MD5), Alipay Official (支付宝 RSA2), WeChat Pay APIv3 Native (AEAD_AES_256_GCM + mandatory RSA verification + ±5m anti-replay), Stripe Checkout (HMAC-SHA256), and authenticated dev Sandbox.
  - Strict webhook verification of signature, merchant/app ID, currency, exact payable cents, and idempotent fulfillment.
- **Growth & Commercial Operations（增长与毛利对账后台）**:
  - Public bilingual portal (`/portal`) with live model pricing, interactive token cost calculator, live routing simulator, and 5-minute quickstart snippets.
  - Public self-registration (`/sign-up`) with IP sliding-window rate limiting, atomic personal workspace provisioning, welcome bonus, prepaid redeem voucher batches, and referral recharge rebates.
  - Owner-only Commercial Ops console (`/commercial`) with daily gross profit reconciliation by quota-time-zone day (revenue from wallet-paid usage and plan sales vs known upstream cost, with unknown-cost and estimated charges listed apart) and a full CSV export, wallet auditing, plan CRUD, and white-label runtime brand/payment settings.

---

## Architecture & Upstream Isolation

All commercial billing, payment adapters, rate limiting, and portal/console surfaces are cleanly isolated under `internal/commercial/`, `frontend/src/features/commercial/`, and `deploy/commercial/` with minimal upstream hooks. See [docs/commercial/DESIGN_SPEC.md](docs/commercial/DESIGN_SPEC.md) and [docs/commercial/UPSTREAM_SYNC.md](docs/commercial/UPSTREAM_SYNC.md).

---

## Quick Start / 快速启动

### 1. Build Single Embedded Binary (SQLite Zero-Dependency)

```bash
cd frontend && pnpm install --frozen-lockfile && pnpm vite build && cd ..
rm -rf internal/server/static/dist && mkdir -p internal/server/static/dist
cp -R frontend/dist/. internal/server/static/dist/
touch internal/server/static/dist/.gitkeep

GOTOOLCHAIN=auto go build -ldflags "-s -w" -tags=nomsgpack -o ai-routers ./cmd/axonhub
./ai-routers
```

Open **http://localhost:8090/portal** (public portal) or **http://localhost:8090/sign-in** (console).

### 2. Production Deployment (PostgreSQL + Redis + Nginx)

```bash
cd deploy/commercial
cp .env.commercial.example .env
cp config.commercial.example.yml config.commercial.yml
# Edit .env with strong POSTGRES_PASSWORD, REDIS_PASSWORD, and PUBLIC_URL
docker compose -f docker-compose.prod.yml up -d --build
```

See [docs/commercial/COMMERCIAL_GUIDE.md](docs/commercial/COMMERCIAL_GUIDE.md) for payment gateway setup, TLS certificates, and operations checklist.

### 3. Run Verification Suite

```bash
GOTOOLCHAIN=auto go test -v -race ./internal/commercial/... ./internal/server/static/... ./conf/...
cd frontend && node --test src/config/nav-items.test.mjs && pnpm exec tsc --noEmit --ignoreDeprecations 6.0 && pnpm vite build
```

---

## License & Attribution

Licensed under the **Apache License 2.0** (see [LICENSE](LICENSE) and [NOTICE](NOTICE)).
Core routing & protocol transformation engine built on top of [looplj/axonhub](https://github.com/looplj/axonhub) (Apache-2.0).
