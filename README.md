# AI Routers

**Route every AI model on one unified cloud.** · **统一路由全球大模型，毫秒级生产交付。**

AI Routers is an open-source, commercial-ready **AI API Aggregation & Adaptive Routing Gateway** engineered in **Go + React 19 + TypeScript**. It exposes native **OpenAI Chat / Responses / Realtime / Images / Videos**, **Anthropic Messages (Claude Code)**, **Codex CLI**, and **Google Gemini** protocols behind a single API key, paired with a Vercel-inspired Geist design system and a hardened double-entry commercial billing engine.

---

## Key Capabilities / 核心能力

- **Adaptive Latency & TPS Routing（自适应延迟评分路由）**: Continuous 6-layer scoring on TTFT, output TPS, error rate, and 429 cooldowns with sub-100ms automatic failover and three-state circuit breaking.
- **Zero-Rewrite Multi-Protocol Passthrough（多协议原生透传）**: Drop-in compatibility for OpenAI SDK, Anthropic SDK, Claude Code, Codex CLI, Cursor, Gemini CLI, and Realtime WebSocket streams.
- **Reservation-Based Commercial Billing Engine（预扣式并发防刷穿商业计费）**:
  - Integer `int64` micro-USD (`1 USD = 1,000,000 microUSD`) double-entry ledger.
  - Redis Lua / in-memory atomic in-flight reservation of each request's price estimate, preventing concurrent balance drain & subscription double-spend. Usage that turns out larger than its reserve can still take a wallet below zero; that blocks further requests and raises an alert.
  - Enforced across **all** inference paths (`/v1/*`, `/anthropic/*`, `/gemini/*`, `/v1beta/*`, `/v1/realtime*`, `/codex/*`, `/admin/playground/chat`) with dynamic high-cost reserves (`/videos`, `/images`, `/realtime`).
  - Day-based subscription plans (e.g. 30 days) with daily and whole-period quotas, a per-plan `allowed_models` whitelist (supports prefix globs like `deepseek-*`), and automatic wallet spillover.
- **Multi-Gateway Domestic & Global Payments（海内外多渠道支付）**:
  - EasyPay (易支付 MD5), Alipay Official (支付宝 RSA2), WeChat Pay APIv3 Native (AEAD_AES_256_GCM + mandatory RSA verification + ±5m anti-replay), Stripe Checkout (HMAC-SHA256), and authenticated dev Sandbox.
  - Strict webhook verification of signature, merchant/app ID, currency, exact payable cents, and idempotent fulfillment.
- **Growth & Commercial Operations（增长与毛利对账后台）**:
  - Public bilingual portal (`/portal`) with live model pricing, interactive token cost calculator, live routing simulator, and 5-minute quickstart snippets.
  - Public self-registration (`/sign-up`) with per-IP rate limiting, atomic personal workspace provisioning, an optional sign-up credit (off by default), prepaid redeem voucher batches, and referral recharge rebates.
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

### 2. Production Deployment (PostgreSQL + Redis + Nginx + HTTPS)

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

See [docs/commercial/DEPLOYMENT.md](docs/commercial/DEPLOYMENT.md) for HTTPS, backup and restore, upgrades and rollback, and [docs/commercial/COMMERCIAL_GUIDE.md](docs/commercial/COMMERCIAL_GUIDE.md) for payment gateway setup and the operations checklist.

### 3. Run Verification Suite

```bash
GOTOOLCHAIN=auto go test -v -race ./internal/commercial/... ./internal/server/static/... ./conf/...
cd frontend && node --test src/config/nav-items.test.mjs && pnpm exec tsc --noEmit -p tsconfig.app.json --ignoreDeprecations 6.0 && pnpm exec tsc --noEmit -p tsconfig.node.json && pnpm lint && pnpm vite build
```

---

## License & Attribution / 许可与署名

AI Routers is a modified version of [looplj/axonhub](https://github.com/looplj/axonhub) and keeps its licenses:

- Everything outside `llm/` is licensed under the **Apache License 2.0** ([LICENSE](LICENSE)). Redistributions must keep [NOTICE](NOTICE), which carries the upstream attribution and lists what this fork changed.
- The `llm/` module (protocol transformers and the request pipeline) is licensed under the **GNU LGPL v3.0** ([llm/LICENSE](llm/LICENSE)). `llm/bedrock/` contains MIT-licensed code from anthropic-sdk-go ([llm/bedrock/NOTICE](llm/bedrock/NOTICE)), and `frontend/` contains MIT-licensed code from shadcn-admin ([frontend/NOTICE](frontend/NOTICE)).

The gateway binary and Docker image link `llm/` statically. Whoever distributes them (for example, hands a binary or image to a customer) must, under the LGPL:

1. accompany them with the LGPL v3 and the GNU GPL v3 texts and the notices above (release archives and images ship LICENSE, NOTICE, llm/LICENSE and the MIT notices);
2. provide the complete corresponding source of `llm/`, including any changes to it, under the LGPL;
3. let recipients replace `llm/` with a modified version: because Go links statically, also provide the rest of the program's source or object files plus build instructions, so they can relink. Publishing the matching tag of this repository, built with `go build ./cmd/axonhub`, covers points 2 and 3.

Running the gateway as a hosted service does not distribute it. This summary is not legal advice; the license texts govern.

主体代码（`llm/` 以外）采用 **Apache-2.0**，再分发时必须保留 [NOTICE](NOTICE)（含上游署名和本仓库的修改范围）。`llm/` 模块采用 **LGPL-3.0**（见 [llm/LICENSE](llm/LICENSE)）。`llm/bedrock/` 和 `frontend/` 另含 MIT 许可的第三方代码（见各自的 NOTICE）。网关二进制和镜像静态链接了 `llm/`，分发它们时须：随附 LGPL v3、GPL v3 文本和上述声明；提供 `llm/`（含修改）的完整源码；允许接收方替换该库后重新链接，即同时提供其余部分的源码或目标文件以及构建说明。公开对应版本的本仓库源码即可满足后两项。仅以托管服务形式运营网关不属于分发。以上为摘要，不构成法律意见，以许可证原文为准。
