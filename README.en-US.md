# AI Routers

[中文](README.md) | [English](README.en-US.md)

**A commercial AI API gateway: one API key for many model providers.**

AI Routers is built on the open-source AxonHub project (Go + React 19 + TypeScript). Behind a single API key it serves the OpenAI Chat / Responses / Realtime / Images / Videos, Anthropic Messages (Claude Code), Codex CLI and Google Gemini protocols, and it adds commercial billing, payments, plans and a bilingual public portal.

---

## Key Capabilities

- **Adaptive routing** (from AxonHub): channels are scored on error rate, latency (first-token latency and output throughput for streaming requests, total time otherwise), rate-limit state and weight, with per-model circuit breaking and failover to other channels.
- **Multi-protocol compatibility**: the OpenAI SDK, Anthropic SDK, Claude Code, Codex CLI, Cursor, Gemini CLI and Realtime WebSocket clients connect without code changes.
- **Reservation-based billing**:
  - Money is kept in integer micro-USD (`int64`, 1 USD = 1,000,000 microUSD), and every balance change writes ledger entries in the same transaction.
  - Before a request goes upstream, the highest cost it can reach is estimated from prices and reserved atomically (with Redis Lua, shared by all replicas, when Redis is configured; in process memory otherwise), and each user's in-flight requests are capped. If Redis, the runtime settings or the system currency are unavailable, requests are refused rather than let through.
  - A reservation is an estimate: one request can still cost more than it reserved and take the balance below zero; the user's later requests are then refused and an alert goes out.
  - It covers every route that calls upstream (`/v1/*`, `/anthropic/*`, `/gemini/*`, `/v1beta/*`, `/v1/realtime*`, `/codex/*`, `/admin/playground/chat`); image, audio, video, moderation and search endpoints are charged per call.
  - Day-based plans with daily and period quotas, an optional `allowed_models` list (prefix globs such as `deepseek-*` work), and the wallet paying whatever the plan quota does not cover.
- **Chinese and international payments**: EasyPay (MD5), Alipay (RSA2, desktop and mobile website payment), WeChat Pay APIv3 (Native and H5, signature verification with a ±5-minute replay window), Stripe Checkout (HMAC-SHA256), and an authenticated sandbox for development only. Callbacks are checked for signature, merchant or app ID, currency and the exact amount due, and credited idempotently; when a callback is lost, the gateway queries the provider and credits the order; full, partial and offline-recorded refunds are supported.
- **Growth and operations**:
  - Bilingual portal `/portal` with live model prices, a cost calculator and five-minute quickstarts.
  - Self sign-up `/sign-up` with per-IP rate limits and open, invite-only or closed registration; it creates a personal project and wallet, and the sign-up credit is off by default. Redeem codes come in batches, and invite rebates cover the first paid order by default.
  - Commercial Admin console `/commercial`, for the System Owner only: gross profit by `quota_timezone` day (revenue from wallet-paid usage and plan sales against known upstream cost, with unknown-cost and estimated charges listed apart) with CSV export, plus wallets, plans, orders, redeem codes, and brand and payment settings.
  - Account and compliance features wired into the console and auth pages: sign-up email codes and Cloudflare Turnstile (protecting sign-in, sign-up, email codes and password reset), TOTP two-factor authentication (including after OIDC sign-in), session revocation, password reset, versioned legal documents (basic Markdown without GFM table plugins), site announcements (with pinning) and filing details, keyword moderation, personal data export and account deletion, refunds, per-call prices and daily spend caps. Refunds are admin-initiated (no self-service refund flow), and external credentials (SMTP, Turnstile, payment gateways) are configured by the operator. See the [operations guide](docs/commercial/COMMERCIAL_GUIDE.md).

---

## Architecture & Upstream Isolation

Commercial billing, payment adapters, rate limiting and the portal and console live in `internal/commercial/`, `frontend/src/features/commercial/` and `deploy/commercial/`, and changes to AxonHub's own code are kept to a few hook seams. See the [design spec](docs/commercial/DESIGN_SPEC.md), the [upstream sync runbook](docs/commercial/UPSTREAM_SYNC.md) and the [list of modified upstream files](docs/MODIFIED_UPSTREAM_FILES.md).

---

## Quick Start

### 1. Build a single binary (SQLite, no external dependencies)

```bash
cd frontend && pnpm install --frozen-lockfile && pnpm vite build && cd ..
rm -rf internal/server/static/dist && mkdir -p internal/server/static/dist
cp -R frontend/dist/. internal/server/static/dist/
touch internal/server/static/dist/.gitkeep

GOTOOLCHAIN=auto go build -ldflags "-s -w" -tags=nomsgpack -o ai-routers ./cmd/axonhub
./ai-routers
```

On first start, create the owner. This needs the initialization token: find the WARN line with an `init_token` field in the startup log, or set `AXONHUB_SERVER_INIT_TOKEN` before starting. Open **http://localhost:8090/initialization** and enter the token together with the owner details (or initialize via curl as in [section 3 of the deployment guide](docs/commercial/DEPLOYMENT.md#3-first-start-and-https)). Then visit **http://localhost:8090/portal** (portal) or **http://localhost:8090/sign-in** (console).

### 2. Production deployment (PostgreSQL + Redis + Nginx + HTTPS)

```bash
cd deploy/commercial
cp .env.commercial.example .env && chmod 600 .env
cp config.commercial.example.yml config.commercial.yml
# Fill in .env: POSTGRES_PASSWORD / REDIS_PASSWORD (openssl rand -hex 24),
# AXONHUB_COMMERCIAL_SECRET_KEY (openssl rand -hex 32), AXONHUB_SERVER_INIT_TOKEN,
# PUBLIC_URL and GATEWAY_TAG (release version)
docker compose -f docker-compose.prod.yml pull
./init-letsencrypt.sh api.example.com ops@example.com
docker compose -f docker-compose.prod.yml up -d
```

The [production deployment guide](docs/commercial/DEPLOYMENT.md) covers HTTPS, the master key, Redis, databases, payment callbacks, alerts, backup and restore, and upgrade and rollback; the [operations guide](docs/commercial/COMMERCIAL_GUIDE.md) covers day-to-day operation; read the [upgrade notes](docs/commercial/UPGRADE_NOTES.md) before upgrading from an earlier version.

### 3. Run the tests

```bash
GOTOOLCHAIN=auto go test -v -race ./internal/commercial/... ./internal/server/static/... ./conf/...
cd frontend && pnpm test:unit && pnpm test && pnpm exec tsc --noEmit -p tsconfig.app.json && pnpm exec tsc --noEmit -p tsconfig.node.json && pnpm lint && pnpm vite build
```

---

## License & Attribution

AI Routers is a modified version of AxonHub (`looplj/axonhub`) and keeps its licenses:

- Everything outside `llm/` is licensed under the **Apache License 2.0** ([LICENSE](LICENSE)). Redistributions must keep [NOTICE](NOTICE), which carries the upstream attribution and the scope of this fork's changes and points to the list of modified upstream files, [docs/MODIFIED_UPSTREAM_FILES.md](docs/MODIFIED_UPSTREAM_FILES.md).
- The `llm/` module (protocol transformers and the request pipeline) is licensed under the **GNU LGPL v3.0** ([llm/LICENSE](llm/LICENSE)). The LGPL v3 is a set of additional permissions on top of the GNU GPL v3, whose full text is in [llm/COPYING](llm/COPYING). `llm/bedrock/` contains MIT-licensed code from anthropic-sdk-go ([llm/bedrock/NOTICE](llm/bedrock/NOTICE)), and `frontend/` contains MIT-licensed code from shadcn-admin ([frontend/NOTICE](frontend/NOTICE)).

The gateway binary and Docker image link `llm/` statically. Whoever distributes them (for example, hands a binary or image to a customer) must, under the LGPL:

1. accompany them with the LGPL v3 and GNU GPL v3 texts and the notices above (release archives and images ship LICENSE, NOTICE, the list of modified upstream files, llm/LICENSE, llm/COPYING and the MIT notices);
2. provide the complete corresponding source of `llm/`, including any changes to it, under the LGPL;
3. let recipients replace `llm/` with a modified version: because Go links statically, also provide the rest of the program's source or object files plus build instructions, so they can relink. Publishing the matching tag of this repository, built with `go build ./cmd/axonhub`, covers points 2 and 3.

Running the gateway as a hosted service does not distribute it. This summary is not legal advice; the license texts govern.
