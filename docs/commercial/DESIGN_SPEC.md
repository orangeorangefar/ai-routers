# Commercial AI API Gateway — Architecture & Design Spec

## 1. Overview & Goals

This repository builds a white-label, bilingual (**zh-CN / en**) commercial AI API gateway on top of **`looplj/axonhub`** (Apache-2.0; the `llm/` module is LGPL-3.0-only).

Core design objectives:
1. **Upgrade-safe upstream isolation**: commercial code lives in its own backend package (`internal/commercial/`), frontend feature folder (`frontend/src/features/commercial/`) and i18n namespaces (`frontend/src/locales/{en,zh-CN}/commercial.json`). AxonHub core is touched only at the hook seams listed in section 2; [MODIFIED_UPSTREAM_FILES.md](../MODIFIED_UPSTREAM_FILES.md) lists every changed upstream file.
2. **Keep the AxonHub routing core**: composite load balancing (error-aware, latency-aware with first-token latency and output throughput for streams and end-to-end latency otherwise, rate-limit-aware, weights, per-model circuit breaking), failover across channels, protocol conversion (OpenAI Chat/Responses, Anthropic Messages, Gemini, Realtime) and data storages for request bodies. Metering adds work before each billed request: cached settings and price lookups, a wallet and plan read from the database, and a reservation (in Redis, or in memory without Redis). Settlement writes to the database once usage is reported.
3. **Fail-closed billing that bounds overdraw**:
   - Integer micro-USD accounting (`1 USD = 1,000,000 microUSD`), no floating-point money.
   - A wallet ledger (`commercial_ledger_entries`): every balance change writes one entry with its delta and the balance after it, in the same transaction. It is a per-wallet journal, not double-entry bookkeeping.
   - Price-based reservations: before forwarding, the highest cost the request can reach is estimated from the model's route prices and reserved atomically (Redis Lua script shared by all replicas; an in-memory store for single-process setups), with a cap on each user's in-flight requests. Redis, settings or currency failures refuse the request (503) instead of letting it through.
   - A reservation is an estimate, and settlement has no floor: one request can cost more than it reserved and push the balance negative (alert `wallet_negative`), after which the user's requests are refused until they top up.
   - Hybrid billing: an active plan's daily and period quotas pay first, the wallet pays the rest. Endpoints without reliable token usage (images, audio, video, moderation, search) are charged per call.
   - Gross profit report: revenue (usage paid from wallets plus plan sales) against known upstream cost, with unknown costs counted separately.
4. **Chinese and international payments**:
   - Order states: `pending` → `paid`; an unpaid order becomes `expired` (after 30 minutes), `cancelled` (closed at the provider) or `failed` (a declined Stripe asynchronous payment), and is still credited if the provider later confirms the money; paid orders move to `partially_refunded` and `refunded`.
   - Gateways: **EasyPay (易支付)**, **Alipay (支付宝, desktop and mobile website payment, RSA2)**, **WeChat Pay APIv3 (微信支付, Native and H5)**, **Stripe Checkout**, and an opt-in **Sandbox** for local and CI testing.
   - Callbacks are verified and matched against amount, currency and provider; lost callbacks are covered by polling the provider; refunds are booked before the provider is called and settle through callbacks, polling or an Owner decision.
5. **Growth and self-service**:
   - Self sign-up provisions an AxonHub user, a personal project with the user as owner, a wallet and an invite code; the sign-up credit defaults to 0. Registration can be open, invite-only or closed, with optional email codes and Cloudflare Turnstile.
   - Batch redeem codes with atomic claims.
   - Invite rebates (percentage or fixed micro-USD), by default for the invitee's first paid order only, with caps.
6. **White-label bilingual experience**:
   - One configurable brand (`AI Routers` by default; YAML, environment variables and the admin console) while keeping AxonHub's Apache-2.0 `NOTICE`.
   - Public bilingual portal (`/portal`) with retail model prices and copy-paste quickstarts (OpenAI SDK, Anthropic SDK, Claude Code, Codex, Gemini CLI, cURL).
7. **Account security and compliance**: TOTP two-factor authentication, session revocation, sign-in and sign-up rate limits, versioned legal documents edited in the console, announcements, keyword moderation, personal data export and account deletion, and encryption at rest for payment secrets and channel credentials.

---

## 2. Backend Architecture (`internal/commercial/`)

```
internal/commercial/
├── config.go, models.go, money.go     # server config, domain types, micro-USD helpers
├── migrations.go, store_schema.go     # versioned raw-SQL migrations (SQLite / PostgreSQL / MySQL)
├── store*.go                          # stores: wallet, ledger, orders, refunds, plans, settlements, accounts, ...
├── billing*.go, reservation.go        # admission, price-based reservation, per-call charges, estimates, limits
├── pricing.go, reconcile.go           # price lookups, reconcile job for unsettled usage
├── ratelimit.go                       # Redis-backed rate limits with an in-memory fallback
├── service*.go                        # business logic: sign-up, wallet, plans, orders, refunds, settings, accounts
├── handlers*.go                       # routes: public /commercial, user /admin/commercial, Owner /admin/commercial/manage
├── secretbox.go, channel_credentials.go  # AES-256-GCM for settings secrets and channel credentials
├── sessions.go, service_mfa.go, totp.go  # session revocation and TOTP
├── legal.go, site.go, moderation.go, account_data.go, mailer.go, captcha.go
├── alert.go, cost_visibility.go, fx_module.go
└── payment/
    ├── provider.go, refund.go         # gateway interface, refund types, shared crypto helpers
    ├── easypay.go                     # EasyPay MD5 sign and verify
    ├── alipay.go                      # Alipay RSA2 page.pay / wap.pay, query, refund
    ├── wechat.go, wechat_certs.go     # WeChat Pay APIv3 Native / H5, AEAD_AES_256_GCM, platform certificates
    ├── stripe.go                      # Stripe Checkout and webhook signature verification
    ├── nowpayments.go                 # NOWPayments hosted crypto invoices and HMAC-SHA512 IPN verification
    └── sandbox.go                     # local and CI test gateway (opt-in)
```

### Upstream touchpoints

[MODIFIED_UPSTREAM_FILES.md](../MODIFIED_UPSTREAM_FILES.md) lists every file; the seams by purpose:

1. **Configuration**: `conf/conf.go` (the `commercial` section and server security defaults) and `internal/server/config.go` (`trusted_proxies`, `outbound_allow_private_networks`, `graphql_introspection`, `init_token`).
2. **Startup wiring**: `cmd/axonhub/main.go`, `internal/server/server.go` (commercial module, ent client decoration for channel credential encryption), `internal/server/biz/fx_module.go`, and `internal/server/dependencies/fx_module.go` (the shared HTTP client behind the outbound guard).
3. **Database**: `internal/server/db/ent.go` exports the SQL opener so the commercial store shares the dialect and pool settings.
4. **Billing hooks**: `internal/server/biz/usage_log.go` and `realtime_billing.go` (`OnUsageLogRecorded`), `internal/server/routes.go` and `codex_routes.go` (`BillingMiddleware` on every metered group), and the new `internal/server/biz/commercial_price.go` (read-only price lookups).
5. **Authentication and sessions**: `internal/server/api/auth.go` (sign-in limits, second factor), `internal/server/biz/auth.go` and `internal/server/middleware/auth.go` (session auth time for revocation; `biz/auth.go` also accepts a uniquely matching email casing at sign-in and limits the old-password checks of `internal/server/gql/me.resolvers.go` per account), `internal/server/biz/user.go` (password change hook, project member checks), and the new `signin_limiter.go` and `signin_second_factor.go`.
6. **Permissions**: `internal/scopes/*` and `internal/authz/scope.go`: project roles grant project scopes only, never system scopes. `internal/ent/schema/request_execution.go`, `channel_probe.go` and `provider_quota_status.go` add query privacy policies (request executions follow their request's read rules; channel probes and provider quota statuses need `read_channels`), and `internal/ent/` holds the code generated from them. `internal/server/biz/api_key.go`, `api_key_profile_template.go` and `quota.go` keep cost quotas from callers who may not see upstream cost, and `prompt_protection_preview.go` needs `read_channels`.
7. **GraphQL**: `internal/server/gql/graphql.go` and `openapi/graphql.go` (introspection switch, complexity limit), `axonhub.resolvers.go`, `dashboard.resolvers.go`, `system.resolvers.go` (scope checks on provider quota and update checks), `plugin_task_graphql.go`, and the new `gql/costmask/costmask.go` (upstream cost hidden from tenants).
8. **Initialization**: `internal/server/api/system.go` and `internal/server/biz/system.go` (init token, one-time initialization); the desktop app supplies its own token (`cmd/axonhub-desktop/main.go`, `session.go`).
9. **Outbound guard** in the LGPL-3.0 `llm/` module: `llm/httpclient/client.go`, `ssrf.go` and `llm/transformer/openai/responses/websocket_executor.go`.
10. **Other**: `internal/objects/response.go` (error `code` field), `internal/server/static/embed.go` (`/commercial/auth`, `/commercial/payments`, `/commercial/public` as API prefixes for JSON 404s), `internal/server/biz/version.go` (release repository for update checks).

Commercial tables are not Ent schemas: the commercial migrations create them. The only Ent schema changes are the three query privacy policies under item 6.

---

## 3. Concurrency & Accounting Invariants

1. **No float money**: all persisted balances, charges, costs, plan prices and rebates are `int64` micro-USD (`1_000_000 = $1.00`).
2. **Atomic in-flight reservation**:
   - Before forwarding a metered request, `ReservationStore.ReserveCapped(ctx, userID, reqID, reserveMicro, availableMicro, maxInflight, ttl)` atomically prunes expired reservations, refuses when the user already has `maxInflight` reservations (429 `too_many_inflight`), checks `availableMicro - activeSum >= reserveMicro` (402 `insufficient_balance`, or 429 `daily_spend_cap_exceeded` when the daily cap is what binds) and records the reservation.
   - With a balance of 3 × `reserveMicro`, at most 3 of 50 concurrent requests from one user pass; the rest are refused before reaching upstream.
   - The reservation is released when the request ends, whatever the outcome; its TTL (`inflight_ttl`, at least 30 minutes for WebSocket/Realtime) frees it if the process dies.
3. **Idempotent settlement**:
   - `commercial_usage_settlements` has `UNIQUE(usage_log_id)`, so a usage record is charged once; per-call and estimated charges use `UNIQUE(charge_key)` in `commercial_request_charges`.
   - Lock order everywhere: wallet row before subscription row (settlement, plan purchase, renewal, cancellation, account deletion), which avoids deadlocks on PostgreSQL and MySQL.
4. **Idempotent order fulfillment**:
   - An order moves to `paid` through an `UPDATE ... WHERE order_no = ? AND status IN (pending, expired, cancelled, failed)` whose `RowsAffected() == 1`, so duplicate callbacks and queries never credit twice; a provider transaction number already recorded on another order is rejected.
   - Rebates are granted in the same transaction (`commercial_rebates.order_id` is unique), after the payer's wallet row is locked; on PostgreSQL and MySQL these transactions run at READ COMMITTED so concurrent orders see each other's rebates.
5. **Refunds book first**: one transaction deducts the buyer's wallet, reverses the inviter's rebate pro rata and adds to `refunded_micro` before the provider is called (lock order: order → payer wallet → subscription → inviter wallet). A refusal undoes it in full; an unknown result stays pending. `refund_no` is the idempotency key.
6. **Atomic redeem claims**: `commercial_redeem_codes` updates with `WHERE id = ? AND enabled = TRUE AND used_count < max_uses`, backed by `UNIQUE(redeem_code_id, user_id)` in `commercial_redeem_claims`.
7. **Versioned migrations**: commercial DDL runs as numbered migrations recorded in `commercial_schema_migrations`; the baseline is frozen, and new tables, columns and indexes get new migration IDs.

---

## 4. Frontend Architecture

- `frontend/src/config/brand.ts` — default brand config and the `usePublicBrand()` hook reading runtime brand settings from `GET /commercial/public/brand`.
- `frontend/src/locales/en/commercial.json` and `frontend/src/locales/zh-CN/commercial.json` — bilingual namespaces loaded by `frontend/src/lib/i18n.ts`.
- `frontend/src/features/commercial/` — isolated commercial UI:
  - `portal/` — public landing page, retail model prices and integration docs (`/portal`).
  - `billing/` — wallet, top-up checkout (Alipay / WeChat Pay / EasyPay / Stripe / Sandbox), ledger, subscriptions, redeem codes, invites and rebates (`/billing`).
  - `admin/` — revenue and gross profit dashboard, orders, payment and brand settings, plans, redeem codes, wallets (`/commercial`). Owner endpoints without a console page are documented in [COMMERCIAL_GUIDE.md](COMMERCIAL_GUIDE.md).
  - `legal/` — public `/terms` and `/privacy` pages reading versioned legal documents from `GET /commercial/public/legal/:slug` (basic Markdown rendering without GFM table plugins).
- Auth integration:
  - `/sign-up` supports commercial self sign-up (with an optional `?ref=` invite code) and upstream `?invite=` project invitations.
  - `/sign-in` links to `/sign-up` and `/portal` and has a zh/en language switch.
  - Wired in: two-factor codes at sign-in and after OIDC exchange, email codes and Turnstile (sign-in, sign-up, email codes and password reset), password reset via `/forgot-password`, and announcements (with pinning) and filing details from `GET /commercial/public/site`.

---

## 5. Production Deployment (`deploy/commercial/`)

- `docker-compose.prod.yml`: gateway (pinned GHCR image tag) + PostgreSQL 16 + Redis 7 (`noeviction`, password, AOF) + nginx, plus certbot (certificate renewal) and backup (scheduled `pg_dump`) services; log rotation, memory limits and healthchecks on every service; only nginx publishes ports.
- `nginx.conf`: HTTPS with Let's Encrypt (port 80 redirects), HSTS, CSP and other security headers, runtime DNS re-resolution of the gateway, SSE streaming (`proxy_buffering off`, long read timeout), WebSocket upgrade (`/v1/realtime`, `/v1/responses`), `underscores_in_headers on`, per-IP rate limits for sign-in, sign-up, email codes, orders and payment callbacks, `/health` limited to private networks, and `X-Forwarded-For` set from the client address only.
- `init-letsencrypt.sh` (first certificate) and `backup.sh` (dumps, healthcheck, restore steps).
- `config.commercial.example.yml` and `.env.commercial.example`: every server and commercial key with comments, Redis-backed cache and reservations, and the required secrets; OTLP metrics stay off until an exporter is configured.
- Operating procedures: [DEPLOYMENT.md](DEPLOYMENT.md); upgrade notes: [UPGRADE_NOTES.md](UPGRADE_NOTES.md).
