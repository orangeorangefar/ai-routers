# 商业化自主品牌 AI 聚合 API 平台 — 部署与运营指南 / Operations Guide

本平台基于 AxonHub（`looplj/axonhub`，Apache-2.0；其中 `llm/` 模块为 LGPL-3.0-only）二次开发，保留其多渠道路由、负载均衡与熔断、协议互转、Prompt 防护和请求追踪，并新增独立的商业层：按价格预扣的计费、国内与国际支付、按天计期的套餐、兑换码、邀请返佣、账户安全和中英双语对外门户。部署见 [DEPLOYMENT.md](DEPLOYMENT.md)，从旧版本升级先读 [UPGRADE_NOTES.md](UPGRADE_NOTES.md)。

This platform is built on AxonHub (`looplj/axonhub`, Apache-2.0; the `llm/` module is LGPL-3.0-only). It keeps AxonHub's multi-channel routing, load balancing and circuit breaking, protocol conversion, prompt protection and request tracing, and adds a separate commercial layer: price-based reservations and billing, Chinese and international payments, day-based plans, redeem codes, invite rebates, account security and a bilingual public portal. Deployment is covered in [DEPLOYMENT.md](DEPLOYMENT.md); read [UPGRADE_NOTES.md](UPGRADE_NOTES.md) before upgrading from an earlier version.

本文提到的 Owner 接口都在 `/admin/commercial/manage` 下，需要系统 Owner 登录后的令牌（`Authorization: Bearer <token>`）。商业运营后台还没有页面的功能，可以直接调用这些接口。

The Owner endpoints named here live under `/admin/commercial/manage` and need a System Owner's sign-in token (`Authorization: Bearer <token>`). Where the Commercial Admin console has no page for a feature yet, call the endpoint directly.

---

## 一、核心功能一览 / Features

1. **白标与中英双语**
   - 公开门户 `/portal`：模型价格和接入示例，无需登录。价格与结算同一口径：取渠道里的模型价（没有时用模型库价），换算成美元后乘零售倍率；同一模型有多个渠道时展示最高价。
   - 品牌名、标语、LOGO、客服信息和对外 Base URL 在商业运营后台（`/commercial`）修改，各副本最多 10 秒后生效。
2. **计费**
   - 金额一律用整数微美元（`int64`，1 USD = 1,000,000）记账，每次余额变动都在同一事务里写入流水（`commercial_ledger_entries`）。
   - 转发上游之前，按价格估算这次请求最多花多少钱并原子预扣（配置了 Redis 时在 Redis 中执行，各副本共享；否则在进程内存中），同时限制每个用户的在途请求数。Redis、运行时设置或系统货币不可用时拒绝请求（503），不放行。
   - 预扣只是估算：单个请求的实际费用仍可能超过预扣，余额会变成负数（告警 `wallet_negative`），之后该用户的请求返回 402 `wallet_in_debt`，直到充值补上欠款。
   - 用量优先扣有效套餐的日额度和周期额度，不够的部分扣钱包余额。图片、音频、视频、审核、搜索等端点按 Owner 配置的按次价格收费。
3. **支付**
   - 易支付、支付宝（电脑网站支付、手机网站支付）、微信支付 APIv3（Native、H5）、Stripe Checkout，以及仅供本地联调的沙箱支付（默认关闭，并受服务器配置锁定）。
   - 回调验签并核对金额、币种和渠道，同一笔付款只入账一次；回调丢失时后台主动查单补入账。
   - 全额、部分和线下登记的退款，退款结果通知与查询，Stripe 争议告警。
4. **增长**
   - 自助注册自动创建用户、个人项目、钱包和邀请码，注册赠金默认 0。注册模式分开放、仅邀请和关闭，可要求邮箱验证码和 Cloudflare Turnstile（见第八节）。
   - 兑换码批量生成；邀请返佣默认只返被邀请人的第一笔已付订单。
5. **账户与合规**
   - TOTP 两步验证、会话吊销、找回密码、个人数据导出与注销。
   - Owner 通过接口编辑、按版本保存的服务条款、隐私政策、退款政策和可接受使用政策（中英文），站内公告，ICP 与公安备案信息，关键词审核。
   - 以上账户与合规功能，以及退款、按次价格、每日消费上限和 SMTP 设置，都可以在控制台操作（用户在「账户与安全」页，Owner 在运营后台），也可以直接调用 HTTP 接口。登录页和 OIDC 回调支持两步验证，注册页支持邮箱验证码，登录、注册、发送验证码和「忘记密码」页均支持 Turnstile。用法见第五至八节。

English:

1. **White label, Chinese and English**
   - Public portal `/portal` with model prices and integration examples, no sign-in needed. Prices follow the same rules as billing: the channel's model price (else the model library price), converted to US dollars and multiplied by the sell multiplier; a model served by several channels shows the highest price.
   - Brand names, taglines, logo, support details and public base URLs are edited in the Commercial Admin console (`/commercial`); every replica picks them up within 10 seconds.
2. **Billing**
   - Money is kept in integer micro-USD (`int64`, 1 USD = 1,000,000), and every balance change writes ledger entries (`commercial_ledger_entries`) in the same transaction.
   - Before a request goes upstream, the highest cost it can reach is estimated from prices and reserved atomically (in Redis, shared by all replicas, when Redis is configured; in process memory otherwise), and each user's in-flight requests are capped. If Redis, the runtime settings or the system currency are unavailable, requests are refused (503) rather than let through.
   - A reservation is an estimate: one request can still cost more than it reserved and push the balance below zero (alert `wallet_negative`); the user's later requests then get 402 `wallet_in_debt` until a top-up clears the debt.
   - Usage is paid from the active plan's daily and period quotas first, then from the wallet. Endpoints such as images, audio, video, moderation and search are charged the per-call prices the Owner sets.
3. **Payments**
   - EasyPay, Alipay (desktop and mobile website payment), WeChat Pay APIv3 (Native and H5), Stripe Checkout, and a sandbox for local testing only (off by default and locked by the server config).
   - Callbacks are verified and checked against the order's amount, currency and provider, and a payment is credited once; when a callback is lost, the gateway queries the provider and credits the order.
   - Full, partial and offline-recorded refunds, refund notifications and queries, and alerts for Stripe disputes.
4. **Growth**
   - Self sign-up creates the user, a personal project, a wallet and an invite code; the sign-up credit is 0 by default. Registration can be open, invite-only or closed, and can require an email code and Cloudflare Turnstile (see section 8).
   - Redeem codes in batches; invite rebates are paid only for the invitee's first paid order by default.
5. **Accounts and compliance**
   - TOTP two-factor authentication, session revocation, password reset, personal data export and account deletion.
   - Terms of service, privacy policy, refund policy and acceptable use policy in Chinese and English, edited by the Owner through the API and kept by version; site announcements; ICP and public security filing details; keyword moderation.
   - These account and compliance features, and refunds, per-call prices, daily spend caps and SMTP settings, can be managed in the console (users on the Account & security page, the Owner in the operations console) or through the HTTP endpoints. The sign-in page and OIDC callback support two-factor codes, the sign-up page supports email codes, and sign-in, sign-up, email-code requests and "forgot password" all support Turnstile. See sections 5 to 8.

---

## 二、本地开发与快速启动 / Local Development

```bash
# 1. 安装前端依赖、构建前端并复制到 Go 嵌入目录 / install deps and build the frontend into the embedded static directory
(cd frontend && pnpm install --frozen-lockfile)
make build-frontend

# 2. 构建后端（Go 1.27 工具链；产物与当前 OS/arch 一致）/ build the backend (Go 1.27 toolchain; matches host OS/arch)
GOTOOLCHAIN=auto go build -ldflags "-s -w" -tags=nomsgpack -o ai-routers ./cmd/axonhub

# 3. 启动（默认 SQLite + 内存缓存，端口 8090；本地联调沙箱支付可加 AXONHUB_COMMERCIAL_ENABLE_SANDBOX_PAYMENT=true）
#    start (SQLite and in-memory cache by default, port 8090; add AXONHUB_COMMERCIAL_ENABLE_SANDBOX_PAYMENT=true for local sandbox payments)
./ai-routers
```

- 首次打开 `http://localhost:8090/initialization` 创建 Owner 时需要初始化令牌：在启动日志里找 WARN 级别、带 `init_token` 字段的一行，或启动前设置 `AXONHUB_SERVER_INIT_TOKEN`，在页面「初始化令牌」一栏填写即可（也可按 [DEPLOYMENT.md 第 3 节](DEPLOYMENT.md#3-首次启动与-https) 用 curl 调用接口）。
- 本地不配 Redis 时，预扣和限流计数放在进程内存里，只适合单进程。
- 页面：门户 `/portal`，注册 `/sign-up`，钱包与计费 `/billing`，商业运营后台 `/commercial`（系统 Owner）。
- 沙箱支付要同时打开服务器配置 `commercial.enable_sandbox_payment` 和后台开关（第四节），只用于本地联调。

English:

- The first visit to `http://localhost:8090/initialization` creates the owner and needs the initialization token: find the WARN line with an `init_token` field in the startup log, or set `AXONHUB_SERVER_INIT_TOKEN` before starting, and enter it in the page's initialization-token field (or call the endpoint with curl as in [section 3 of DEPLOYMENT.md](DEPLOYMENT.md#3-first-start-and-https)).
- Without Redis, reservations and rate-limit counters live in process memory, which only suits a single process.
- Pages: portal `/portal`, sign-up `/sign-up`, wallet and billing `/billing`, Commercial Admin console `/commercial` (System Owner).
- The sandbox payment needs both the server config `commercial.enable_sandbox_payment` and the console switch (section 四); use it for local testing only.

---

## 三、生产环境部署 / Production Deployment

部署、密钥、初始化令牌、HTTPS、Redis、数据库、备份恢复、升级回滚和告警见 **[生产部署指南 DEPLOYMENT.md](DEPLOYMENT.md)**（中英双语）。

Deployment, secrets, the initialization token, HTTPS, Redis, databases, backup and restore, upgrade and rollback, and alerts are covered in the **[production deployment guide, DEPLOYMENT.md](DEPLOYMENT.md)** (Chinese and English).

### 支付回调地址 / Payment callback URLs

在各支付商户后台填写以下回调地址（`https://api.example.com` 换成实际域名）；各渠道的开通条件见 DEPLOYMENT.md 第 12 节。
Register these callback URLs with each provider (replace `https://api.example.com` with your domain); section 12 of DEPLOYMENT.md lists what each provider needs.

- 易支付 / EasyPay: `https://api.example.com/commercial/payments/webhook/easypay`
- 支付宝 / Alipay: `https://api.example.com/commercial/payments/webhook/alipay`
- 微信支付 / WeChat Pay: `https://api.example.com/commercial/payments/webhook/wechat`
- Stripe: `https://api.example.com/commercial/payments/webhook/stripe`，订阅 8 个事件 / subscribed to 8 events: `checkout.session.completed`, `checkout.session.async_payment_succeeded`, `checkout.session.async_payment_failed`, `checkout.session.expired`, `charge.refunded`, `charge.dispute.created`, `charge.dispute.updated`, `charge.dispute.closed`
- NOWPayments（加密货币 / Crypto）: `https://api.example.com/commercial/payments/webhook/nowpayments`（下单自动携带 `ipn_callback_url`；使用 IPN Secret 做 HMAC-SHA512 验签 / sent automatically via `ipn_callback_url`; verified with HMAC-SHA512 using the IPN secret）

### 运营安全检查清单 / Operations checklist

- 生产环境保持 `commercial.enable_sandbox_payment: false`，此时后台无法打开沙箱支付（见第四节）。
- 主密钥 `AXONHUB_COMMERCIAL_SECRET_KEY` 离线备份，与数据库转储分开保存；定期做恢复演练（DEPLOYMENT.md 第 5、8 节）。
- 在商业运营后台填写准确的 `public_web_base_url` 和 `public_api_base_url`。
- 请求与响应正文：AxonHub 默认把它们存进数据库，多模态请求多时数据库会膨胀。可以在系统设置的存储策略里关闭保存正文或开启定期清理，或在「数据存储」里添加 S3、GCS、WebDAV 或本地目录并设为默认；compose 部署不带对象存储，需要自备。
- 上线前逐项核对 DEPLOYMENT.md 第 14 节。
- 面向中国境内公众提供生成式 AI 服务前，按所在司法辖区要求完成上游授权、备案、实名与内容安全义务。

English:

- Keep `commercial.enable_sandbox_payment: false` in production; the console then cannot turn the sandbox on (section 四).
- Back up the master key `AXONHUB_COMMERCIAL_SECRET_KEY` offline and apart from the database dumps, and rehearse restores (sections 5 and 8 of DEPLOYMENT.md).
- Set accurate `public_web_base_url` and `public_api_base_url` values in the console.
- Request and response bodies: AxonHub stores them in the database by default, which grows quickly with multimodal requests. Turn body storage off or enable cleanup in the storage policy of the system settings, or add an S3, GCS, WebDAV or local-directory data storage and make it the default; the compose deployment ships no object storage, so bring your own.
- Go through the checklist in section 14 of DEPLOYMENT.md before going live.
- Before serving generative AI to the public in mainland China, meet the local obligations for upstream authorization, filing, real-name verification and content safety.

---

## 四、设置优先级 / Settings Precedence

商业设置有两个来源：服务器配置（配置文件中的 `commercial.*` 或 `AXONHUB_COMMERCIAL_*` 环境变量，启动时读取），以及管理员在 **商业运营后台** 保存到数据库 `commercial_settings` 中的运行时设置。

1. 数据库中还没有保存过运行时设置时，使用服务器配置中的值作为默认值。
2. 后台保存过一次后，运行时设置整体以数据库为准，之后修改配置文件不会覆盖它们（品牌名为空时回落到配置值）。
3. **服务器配置锁定**：少数安全敏感的开关以服务器配置为上限，数据库中的值只在服务器允许时生效。目前只有沙箱支付：实际是否开启 = `commercial.enable_sandbox_payment` **且** 后台的沙箱支付开关。配置为 `false` 时，无论数据库如何设置，都不展示沙箱渠道、不能创建 `provider=sandbox` 的订单，`sandbox-pay` 接口也拒绝核销。
4. 管理端设置接口（`GET/PUT /admin/commercial/manage/settings`）对锁定字段返回生效值，并在 `locked_by_server` 中列出其路径（如 `["payment.sandbox_enabled"]`），后台应将其显示为只读。锁定期间保存设置会把提交的值写入数据库，但不会生效；放开服务器配置后，请在后台重新确认该开关。
5. `commercial.secret_key`（环境变量 `AXONHUB_COMMERCIAL_SECRET_KEY`）只能由服务器配置提供，后台不可查看或修改，`config preview` 也不会输出它。取值为 64 位 hex 或 32 字节的 base64，请用 `openssl rand -hex 32` 生成；其他字符串只做一次 SHA-256，短于 32 个字符时启动会告警。
6. `PUT /admin/commercial/manage/settings` 整体替换运行时设置，要把所有字段原样带回；密钥字段读出时是 `***`，原样提交表示保留原值。

Commercial settings come from two places: the server config (`commercial.*` in the config file or `AXONHUB_COMMERCIAL_*` environment variables, read at startup) and the runtime settings an administrator saves in the **Commercial Admin console**, stored in the `commercial_settings` table.

1. Until runtime settings are saved for the first time, the server config provides their defaults.
2. Once saved, the stored runtime settings win as a whole; later config edits do not override them (an empty brand name falls back to the config value).
3. **Server locks**: a few safety-critical switches are capped by the server config, so the stored value only takes effect when the server allows it. Today this covers sandbox payment, which is on only when `commercial.enable_sandbox_payment` **and** the console's sandbox switch are both on. With the config set to `false`, the sandbox channel is hidden, `provider=sandbox` orders are rejected, and the `sandbox-pay` endpoint refuses to settle orders, whatever the database says.
4. The admin settings endpoints (`GET/PUT /admin/commercial/manage/settings`) return the effective value of each locked field and list its path in `locked_by_server` (for example `["payment.sandbox_enabled"]`); the console should show these fields read-only. Saving settings while a field is locked stores the submitted value without applying it, so confirm the switch in the console again after the server config allows it.
5. `commercial.secret_key` (`AXONHUB_COMMERCIAL_SECRET_KEY`) comes only from the server config: the console cannot view or change it, and `config preview` omits it. Use 64 hex characters or the base64 of 32 bytes, generated with `openssl rand -hex 32`; any other string is hashed once with SHA-256, and one shorter than 32 characters logs a warning at startup.
6. `PUT /admin/commercial/manage/settings` replaces the runtime settings as a whole, so send every field back; secret fields read as `***`, and sending `***` back keeps the stored value.

---

## 五、两步验证与渠道密钥加密 / Two-Factor Authentication and Channel Credential Encryption

### 两步验证（TOTP）
- 登录用户可调用 `/admin/commercial/mfa` 下的接口开通 TOTP 两步验证（Google Authenticator、1Password 等均可）：开通时需输入当前密码，扫码后提交一次验证码才生效，并一次性返回 10 个恢复码。仅限 SSO 登录的账号不能开通。
- 开通后，密码登录 `POST /admin/auth/signin` 还需提交 `totp_code` 或 `recovery_code`；OIDC 登录在未启用 `trust_idp_mfa`（默认关闭）时也会在 `/oauth/oidc/exchange` 返回 401 `mfa_required` 及 `mfa_token` 并要求二次验证。验证码错误与密码错误一样计入登录失败次数。API Key 不受影响。
- 控制台登录页和 OIDC 回调页均已支持输入两步验证码或恢复码；开通与管理请在「账户与安全」页完成。
- 用户丢失验证器和恢复码时，由系统 Owner 调用 `DELETE /admin/commercial/manage/mfa/:userId` 为其重置，操作写入审计日志。
- 唯一的 Owner 自己丢失验证器时：优先直接删除数据库中 `commercial_user_mfa` 表里该用户的行（无需停服或影响计费）。若确实不便直接操作数据库，才临时设置 `commercial.enabled: false` 并重启登录后调用上面的重置接口再改回 `true`——注意关闭商业模块会暂停计费与成本遮罩，且若仍保留 `commercial.secret_key`，约 1 分钟后渠道凭证同步任务会把已加密的渠道凭证解回明文。
- 关闭商业模块时，登录不校验两步验证，两步验证接口返回 404。

### 渠道密钥加密
- 配置 `commercial.secret_key` 后，渠道的 API Key、OAuth 令牌、服务账号 JSON、管理 Key 和被禁用 Key 的记录会用 AES-256-GCM 加密后落库（`commercial.encrypt_channel_credentials`，默认 `true`）。读取时自动解密，后台、GraphQL 和网关转发的行为不变。
- 已有渠道在启动约 1 分钟后由后台任务分批加密，`updated_at` 保持不变；之后的每次写入都直接加密。
- 回滚：保留 `secret_key`，设置 `commercial.encrypt_channel_credentials: false` 后重启，约 1 分钟后已加密的渠道会被解回明文。确认日志中没有解密错误后，才能移除 `secret_key` 或降级到不含此功能的版本。保留密钥并关闭商业模块，同样会解回明文。
- 多副本部署：先以 `encrypt_channel_credentials: false` 把所有副本升级到新版本，再统一改为 `true`，以免旧版本副本读到密文。
- 更换密钥：按 DEPLOYMENT.md 第 8 节操作。运行时设置里的支付、SMTP 等密钥也用同一个主密钥加密，不会自动换成新密钥加密，只换密钥会让整份设置读不出来、计费全部返回 503。丢失密钥后，已加密的渠道无法解密：读到它们时记录错误，启动约 1 分钟后发出 `channel_credentials` 告警，请妥善备份密钥。
- 不在加密范围内的：渠道设置中的代理密码、覆盖请求头等。系统的备份导出读到的是明文，与之前相同；直接导出数据库（如 `pg_dump`）得到的是密文。

### Two-factor authentication (TOTP)
- Signed-in users enroll in TOTP two-factor authentication through the endpoints under `/admin/commercial/mfa` (Google Authenticator, 1Password and similar apps work). Setup asks for the current password, MFA turns on only after one code from the app checks out, and the response returns 10 recovery codes once. Accounts that sign in with SSO only cannot enroll.
- With MFA on, password sign-in at `POST /admin/auth/signin` also needs `totp_code` or `recovery_code`; unless `trust_idp_mfa` is enabled (off by default), OIDC sign-in also answers 401 `mfa_required` with an `mfa_token` at `/oauth/oidc/exchange` and requires a second factor. A wrong code counts as a failed sign-in, the same as a wrong password. API keys are not affected.
- Both the console sign-in page and the OIDC callback page support entering a two-factor code or recovery code; enrollment and management live on the Account & security page.
- When a user loses both the authenticator and the recovery codes, the System Owner resets their MFA with `DELETE /admin/commercial/manage/mfa/:userId`; the reset is audited.
- If the only Owner loses their authenticator: prefer deleting the Owner's row directly from `commercial_user_mfa` (no downtime or billing interruption). Only if database access is unavailable, temporarily set `commercial.enabled: false`, restart, sign in, call the reset endpoint above, and set it back to `true` — note that disabling the commercial module pauses billing and cost masking, and if `commercial.secret_key` stays set, the channel credential sync decrypts encrypted channel credentials back to plaintext after about a minute.
- With the commercial module off, sign-in does not check the second factor and the MFA endpoints answer 404.

### Channel credential encryption
- Once `commercial.secret_key` is set, channel API keys, OAuth tokens, service-account JSON, management keys and disabled-key records are stored encrypted with AES-256-GCM (`commercial.encrypt_channel_credentials`, default `true`). Reads decrypt them, so the console, GraphQL and gateway forwarding behave as before.
- About a minute after startup a background job encrypts existing channels in batches, keeping their `updated_at`; every later write is encrypted directly.
- Rollback: keep `secret_key`, set `commercial.encrypt_channel_credentials: false` and restart; about a minute later the encrypted channels are decrypted back. Only after the logs show no decryption errors, remove `secret_key` or downgrade to a version without this feature. Turning the commercial module off while keeping the key also decrypts them back.
- Multiple replicas: upgrade every replica with `encrypt_channel_credentials: false` first, then switch all of them to `true`, so no old replica reads ciphertext.
- Changing the key: follow section 8 of DEPLOYMENT.md. The payment, SMTP and other secrets in the runtime settings are encrypted with the same master key and are not re-encrypted automatically, so changing only the key leaves the settings unreadable and every metered request answers 503. Channels encrypted with a lost key cannot be decrypted: reads log an error and a `channel_credentials` alert goes out about a minute after startup, so keep a backup of the key.
- Not covered: proxy passwords, override headers and other channel settings. The built-in backup export reads plaintext, as before; a raw database dump (such as `pg_dump`) contains ciphertext.

---

## 六、计费与套餐 / Billing and Plans

### 计费流程
- 计费中间件挂在所有调用上游的路由上（OpenAI、Anthropic、Gemini 等兼容接口，Codex，Realtime/WebSocket，Playground）。准入依次检查：识别付款用户 → 付款账户是否停用 → 关键词审核 → 每分钟请求数 → 系统货币 → 钱包是否欠费 → 模型价格 → 预扣（含在途请求数上限）→ 每日消费上限。
- 预扣额：按模型每条路由的价格估算这次请求最多花多少（输入 token 按请求体字节数 / 3 估算，输出按请求里的输出上限，没写时按 `default_max_output_tokens`），取最高的一条，乘零售倍率，且不低于 `min_reserve_micro_usd`。
- 拒绝时的响应：403 `account_disabled`（付款账户已被停用；API Key 的付款人缓存 60 秒，停用后最多再放行 60 秒）、402 `wallet_in_debt`（钱包余额为负，有套餐额度也要先充值补上欠款）、402 `insufficient_balance`（余额加套餐额度不够预扣）、429 `too_many_inflight`、429 `rate_limit_exceeded`、429 `daily_spend_cap_exceeded`、403 `model_not_priced`、400 `content_blocked`、503（计费依赖不可用）。
- 结算：上游回报用量后按实际用量扣费，先扣套餐额度、再扣钱包，同一条用量只扣一次。请求结束 `settlement_grace`（默认 2 分钟）后还没有用量的，按预扣时的估算扣费，真实用量之后到达时按差额调整；对账任务每 `reconcile_interval` 补结算漏掉的用量。
- 系统 Owner 默认不计费、不限流（`enforce_for_owners: false`），他们的用量不写结算记录，也不进报表。其他管理员角色照常计费。
- 用户可以查自己的扣费明细：`GET /admin/commercial/charges`（不含上游成本），按日期分页（`from`/`to` 或 `days`，默认最近 30 天）；带 `request_ids=1,2,3` 时改为列出这些请求的全部扣费，不限日期、不分页，一次最多 200 个请求 ID，超出返回 400。
- 价格、按次价格、在途上限、每日消费上限等配置见 DEPLOYMENT.md 第 11 节。

### 收入与毛利
- 后台看板 `GET /admin/commercial/manage/overview?from=YYYY-MM-DD&to=YYYY-MM-DD` 按 `quota_timezone` 划分日期。收入 = 钱包余额支付的用量（含按次和估算扣费）+ 套餐销售额（购买和续费的实付记在购买当天；按天退到钱包的金额和开通了套餐的订单经渠道退的款记在退款当天，所以单日套餐销售额可能为负）。用套餐额度支付的用量不再计入收入；充值到账时不计收入，花掉时才计。
- 充值订单（以及付款时转入钱包的套餐订单）的退款和注销时放弃的余额都不是收入，看板分别列为 `topup_refunds_micro` 和 `forfeited_micro`；失败的退款不计。已付订单数和金额（`paid_orders`、`topup_micro`）按付款时间统计，之后退款的订单仍计入。
- 毛利 = 收入 − 已知上游成本 − 赠送（`bonus_micro`）。钱包不区分充值和赠送的额度，花掉的赠送额度也算进收入，所以发放的赠送额度（欢迎金、兑换码、邀请返佣减冲回、管理员加款）在发放当天记为费用；兑换码一律按赠送计，线下售卖兑换码的收入不在看板里。按模型的毛利不分摊赠送。按兜底价收费、没有用量的按次扣费和估算扣费的上游成本未知，单独计数。
- 明细导出：`GET /admin/commercial/manage/reports/export?from=...&to=...`（CSV），逐笔列出用量、套餐销售、订单退款、注销放弃的余额和发放的赠送额度，末尾三列是 `topup_refund_usd`、`forfeited_usd` 和 `bonus_usd`；各列求和与看板一致。

### 套餐
- 套餐按天计期：有效期 `period_days` 天（旧字段名 `duration_days`），周期额度 `period_quota_micro`（旧字段名 `monthly_quota_micro`），日额度 `daily_quota_micro` 在 `quota_timezone` 的零点重置，可用 `allowed_models` 限定模型。
- 购买时记下价格、额度、模型范围和零售倍率的快照，之后修改套餐不影响已购订阅。
- 续费：再次购买同一套餐时，到期时间加上套餐当前的天数，周期额度累加，日额度和模型范围保持原快照。
- 换套餐：持有其他有效套餐时购买返回 409 `plan_switch_blocked`，到期后才能买别的套餐。付款后才发现冲突的套餐订单，金额转入钱包余额。
- 到期上限：开通或续费后的到期时间不能到 2038-01-19（MySQL TIMESTAMP 的上限），否则返回 409 `plan_expiry_too_late`；付款后才发现的套餐订单，金额同样转入钱包余额。
- 取消：Owner 用 `POST /admin/commercial/manage/wallets/<用户 ID>/subscription/cancel` 立即结束订阅，默认不退款；带 `{"prorated_refund": true}` 时按剩余整天数折算实付金额退到钱包（流水类型 `plan_refund`），不看已用额度。
- 一笔套餐订单只能退一次：按天退到钱包和通过支付渠道退款二选一（第七节）。
- 首次启动且套餐表为空时会写入几个示例套餐，默认未启用；定价后再启用。

### Billing flow
- The billing middleware covers every route that calls upstream (the OpenAI, Anthropic, Gemini and other compatible APIs, Codex, Realtime/WebSocket and the Playground). Admission checks, in order: who pays → whether the paying account is disabled → keyword moderation → requests per minute → system currency → whether the wallet is in debt → model price → reservation (with the in-flight cap) → daily spend cap.
- The reservation is the highest cost estimated across the model's routes (input tokens estimated as request body bytes / 3, output from the request's output limit or `default_max_output_tokens` when it sets none), multiplied by the sell multiplier and never below `min_reserve_micro_usd`.
- Refusals: 403 `account_disabled` (the paying account is deactivated; an API key's payer is cached for 60 seconds, so its keys keep working for up to 60 seconds), 402 `wallet_in_debt` (the wallet balance is negative: a top-up must clear the debt first, plan quota or not), 402 `insufficient_balance` (balance plus plan quota cannot cover the reservation), 429 `too_many_inflight`, 429 `rate_limit_exceeded`, 429 `daily_spend_cap_exceeded`, 403 `model_not_priced`, 400 `content_blocked`, and 503 when a billing dependency is unavailable.
- Settlement: once upstream reports usage, it is charged, plan quota first and then the wallet, and each usage record is charged once. A request without usage `settlement_grace` (default 2 minutes) after it ends is charged by the estimate made at reservation and adjusted by the difference if real usage arrives later; the reconcile job settles missed usage every `reconcile_interval`.
- System Owners are neither charged nor limited by default (`enforce_for_owners: false`); their usage writes no settlement and stays out of the reports. Other admin roles are charged as usual.
- Users can list their own charges at `GET /admin/commercial/charges` (without upstream cost), paged by day (`from`/`to` or `days`, the last 30 days by default); with `request_ids=1,2,3` it lists every charge of those requests instead, whatever their day and unpaged, at most 200 request ids per call (more is a 400).
- Prices, per-call prices, the in-flight cap, daily spend caps and related settings are described in section 11 of DEPLOYMENT.md.

### Revenue and gross profit
- The console overview `GET /admin/commercial/manage/overview?from=YYYY-MM-DD&to=YYYY-MM-DD` counts days in `quota_timezone`. Revenue = usage paid from wallet balances (per-call and estimated charges included) + plan sales (what purchases and renewals paid, on the purchase day, less refunds on the day refunded: days left refunded to the wallet, and provider refunds of orders that started a plan; a day's plan sales can be negative). Usage paid from plan quota no longer counts as revenue, and a top-up counts only when it is spent.
- Refunds of top-up orders (and of plan orders that were paid into the wallet) and balances forfeited on account deletion are not revenue; the overview lists them as `topup_refunds_micro` and `forfeited_micro`. Failed refunds count for nothing. Paid orders (`paid_orders`, `topup_micro`) count by payment time, orders refunded since included.
- Gross profit = revenue − known upstream cost − free credit (`bonus_micro`). A wallet does not tell paid credit from free credit, and spending free credit counts as revenue, so the free credit granted (welcome bonus, redeem codes, invite rebates less reversals, admin credits) is an expense of the day granted; redeem codes all count as free, and money taken for codes sold elsewhere is not in the overview. Per-model profit does not share out free credit. Charges at the fallback rate, per-call charges without usage and estimated charges have unknown upstream cost and are counted separately.
- Detail export: `GET /admin/commercial/manage/reports/export?from=...&to=...` (CSV), one row per usage charge, plan sale, order refund, forfeited balance and free credit granted, with `topup_refund_usd`, `forfeited_usd` and `bonus_usd` as the last three columns; its column totals match the overview.

### Plans
- Plans run for a number of days: `period_days` (formerly `duration_days`), with a period quota `period_quota_micro` (formerly `monthly_quota_micro`), a daily quota `daily_quota_micro` reset at midnight in `quota_timezone`, and optionally `allowed_models`.
- A purchase snapshots the price, quotas, model list and sell multiplier, so later plan edits do not touch existing subscriptions.
- Renewal: buying the same plan again extends the end date by the plan's current number of days and adds its period quota; the daily quota and model list keep the original snapshot.
- Switching: buying while another plan is active answers 409 `plan_switch_blocked`; another plan can be bought once the current one ends. A plan order whose conflict shows up only after payment is credited to the wallet balance instead.
- Expiry limit: a purchase or renewal cannot make a plan run until 2038-01-19 or later (the end of a MySQL TIMESTAMP) and answers 409 `plan_expiry_too_late`; a plan order that finds this only once paid is credited to the wallet balance instead.
- Cancellation: the Owner ends a subscription at once with `POST /admin/commercial/manage/wallets/<user id>/subscription/cancel`, without a refund by default; with `{"prorated_refund": true}` the wallet gets back the paid amount for the whole days left (ledger type `plan_refund`), regardless of the quota used.
- A plan order is refunded once only: either by days left to the wallet or through the payment provider (section 七).
- When the plan table is empty at first start, a few example plans are written, disabled; price them before enabling them.

---

## 七、订单、退款与返佣 / Orders, Refunds and Rebates

### 订单
- 充值和套餐订单要在下单后 30 分钟内付款。已过期、已取消或付款失败的订单，渠道之后确认到账时照样入账：易支付不能关单，支付宝没人打开过的收银台在过期前仍能付款。
- 订单状态：`pending`、`paid`、`expired`、`cancelled`、`failed`（Stripe 异步付款失败）、`partially_refunded`、`refunded`。
- 买家或 Owner 可以取消未付订单（`POST /admin/commercial/orders/<订单号>/cancel`）：先向渠道关单，渠道已收款时改为入账。
- 新账号限额：注册不满 `new_account_days`（默认 7）天的账号，单笔订单不能超过 `new_account_max_topup_micro`（默认 $200），超出时返回 400 `topup_limit_new_account`。只限单笔、不累计，充值和套餐订单都算；设为 `0` 关闭。
- 已注销账号的订单到账后照常入账到该账号的钱包，并告警 `payment_for_closed_account`，由 Owner 退款。
- 排查：支付事件 `GET /admin/commercial/manage/payment-events?order_no=<订单号>`；立即查单 `POST /admin/commercial/manage/orders/<订单号>/sync`。渠道已到账但回调和查单都失败时，Owner 可以凭渠道流水号人工入账：`POST /admin/commercial/manage/orders/<订单号>/mark-paid`，请求体 `{"provider_trade_no":"...","note":"..."}`。人工入账不核对金额，由 Owner 担保；同一流水号不能入账两次。

### 退款
- 发起：`POST /admin/commercial/manage/orders/<订单号>/refunds`，请求体如 `{"refund_no":"RF-20261213-0001","amount_micro":0,"reason":"重复付款","force":false,"offline":false}`。`amount_micro` 为 0 时退剩余全部；`refund_no` 是幂等键，可不填，重试时用同一个；`reason` 必填，最多 80 个字符。
- 先记账再调渠道：发起时就从买家钱包扣回对应额度，并按比例扣回邀请人的返佣。渠道明确拒绝时整笔撤销；结果未知（超时、5xx）时保持处理中，后台在 7 天内依次隔 1 分钟、5 分钟、30 分钟、2 小时查询，之后每 6 小时查一次，也可以用同一个 `refund_no` 重发。
- 买家余额不够扣时返回 409 `insufficient_balance`，可以带 `force: true` 照扣，余额会变成负数。
- 套餐订单：退款不扣钱包，全额退款成功后收回这笔订单买的那一段：订阅没有别的付款时直接结束；续费过的订阅按这笔订单占已付总额的比例扣减到期时间和周期额度，扣完已经到期才结束。已经按天退到钱包的套餐订单不能再走渠道退款（409 `order_not_refundable`）；已经走过渠道退款的订阅也不能再按天退款（409 `plan_payment_refunded`）。
- 查询与定夺：`GET /admin/commercial/manage/orders/<订单号>/refunds` 列出订单的退款；`POST /admin/commercial/manage/refunds/<退款单号>/sync` 立即查询一笔待定退款；`POST /admin/commercial/manage/refunds/<退款单号>/resolve`（`{"status":"succeeded","note":"..."}`，`status` 也可以是 `failed`）由 Owner 人工定夺，选 `failed` 会撤销扣款和返佣扣回。
- 易支付：退款接口不幂等也不能查询，结果未知的退款不会自动重发，Owner 到易支付后台核对后用 resolve 定夺。部署不支持退款接口时返回 502 `refund_not_supported`：先在易支付后台退款，再用新的 `refund_no` 加 `offline: true` 登记。
- 渠道对已有结果的退款给出相反答复时只告警（`payment_refund_conflict`）；Stripe 争议（`payment_dispute`）和本站对不上的退款（`payment_refund_unmatched`）都不会自动扣款，由 Owner 处理。

### 邀请返佣
- 每个用户有自己的邀请码，被邀请人注册时填写（`/sign-up?ref=<邀请码>`）。被邀请人的订单付款后，邀请人按比例（`invite_rebate_percent`，最多 50%）或固定金额（`invite_rebate_fixed_micro_usd`）获得返佣，由 `invite_rebate_enabled` 和 `invite_rebate_mode` 控制。
- 默认只返被邀请人的第一笔已付订单（`rebate_first_order_only`）。`rebate_max_per_invitee_micro` 限制每个被邀请人带来的累计返佣，`rebate_fixed_cap_micro` 限制固定返佣的单笔金额，`0` 表示不限。
- 订单退款时按比例扣回返佣；邀请人余额不够时只扣到 0，差额不再追扣。
- 邀请人已注销或被停用时不返佣，原因写入日志。
- 邀请人看到的被邀请人邮箱是打码的，只有系统 Owner 看到完整邮箱。

### 兑换码
- Owner 批量生成（`POST /admin/commercial/manage/redeem-codes/batch`），用户在钱包页兑换（`POST /admin/commercial/redeem`）。每个码有使用次数上限，同一用户对同一个码只能兑换一次。有效期 `expires_in_days` 最多 3650 天，超出返回 400。

### Orders
- Top-up and plan orders must be paid within 30 minutes of being placed. Expired, cancelled and failed orders are still credited when the provider later confirms the money: EasyPay cannot close orders, and an Alipay cashier nobody opened can be paid until it times out.
- Order states: `pending`, `paid`, `expired`, `cancelled`, `failed` (a Stripe asynchronous payment failed), `partially_refunded` and `refunded`.
- The buyer or the Owner can cancel an unpaid order (`POST /admin/commercial/orders/<order no>/cancel`): the order is closed at the provider first, and credited instead if the provider has taken the money.
- New-account limit: accounts younger than `new_account_days` (default 7) days cannot pay more than `new_account_max_topup_micro` (default $200) per order and get 400 `topup_limit_new_account` beyond it. It limits single orders, top-ups and plans alike, not their sum; `0` turns it off.
- An order of a deleted account that gets paid is still credited to that account's wallet and raises `payment_for_closed_account`, for the Owner to refund.
- Troubleshooting: payment events at `GET /admin/commercial/manage/payment-events?order_no=<order no>`; query at once with `POST /admin/commercial/manage/orders/<order no>/sync`. When the provider has the money but neither callbacks nor queries got it credited, the Owner can credit the order by hand with the provider's transaction number: `POST /admin/commercial/manage/orders/<order no>/mark-paid` with `{"provider_trade_no":"...","note":"..."}`. The amount is not checked, so the Owner vouches for it; one transaction number cannot be credited twice.

### Refunds
- Start one with `POST /admin/commercial/manage/orders/<order no>/refunds`, for example `{"refund_no":"RF-20261213-0001","amount_micro":0,"reason":"duplicate payment","force":false,"offline":false}`. `amount_micro` 0 refunds everything not yet refunded; `refund_no` is the idempotency key, optional, and reused on retries; `reason` is required, at most 80 characters.
- The books come first: starting a refund takes the credits back from the buyer's wallet and the matching share of the inviter's rebate. A refusal from the provider undoes it in full; an unknown result (timeout, 5xx) keeps it pending, and the gateway queries it after 1 minute, 5 minutes, 30 minutes, 2 hours and then every 6 hours for 7 days, or the Owner resends it with the same `refund_no`.
- If the buyer's balance cannot cover it, the answer is 409 `insufficient_balance`; `force: true` takes it anyway and the balance goes negative.
- Plan orders: the wallet is not charged, and a full refund, once it succeeds, takes back what the order bought: a subscription nothing else paid for ends; a renewed one loses the order's share, by amount paid, of its days and period quota, and ends only when that leaves no time. A plan order already refunded by days to the wallet cannot be refunded through the provider (409 `order_not_refundable`), and a subscription whose payment was refunded through the provider cannot be refunded by days (409 `plan_payment_refunded`).
- Queries and decisions: `GET /admin/commercial/manage/orders/<order no>/refunds` lists an order's refunds; `POST /admin/commercial/manage/refunds/<refund no>/sync` queries a pending refund at once; `POST /admin/commercial/manage/refunds/<refund no>/resolve` with `{"status":"succeeded","note":"..."}` (or `failed`) lets the Owner decide, and `failed` undoes the deduction and the rebate reversal.
- EasyPay: its refund API is neither idempotent nor queryable, so a refund with an unknown result is never resent automatically; check the EasyPay dashboard and decide with resolve. A deployment without the refund API answers 502 `refund_not_supported`: refund in the EasyPay dashboard first, then record it with a new `refund_no` and `offline: true`.
- A provider answer that contradicts a refund's settled result only raises `payment_refund_conflict`; Stripe disputes (`payment_dispute`) and refunds this site does not know (`payment_refund_unmatched`) never deduct anything automatically. The Owner handles them.

### Invite rebates
- Every user has an invite code, which invitees enter at sign-up (`/sign-up?ref=<code>`). When an invitee's order is paid, the inviter earns a rebate, either a percentage (`invite_rebate_percent`, at most 50%) or a fixed amount (`invite_rebate_fixed_micro_usd`), as set by `invite_rebate_enabled` and `invite_rebate_mode`.
- By default only the invitee's first paid order earns a rebate (`rebate_first_order_only`). `rebate_max_per_invitee_micro` caps the lifetime rebates one invitee brings, and `rebate_fixed_cap_micro` caps a single fixed-mode rebate; `0` means no cap.
- Refunds take back the matching share of the rebate; if the inviter's balance runs out, it is taken down to 0 and the rest is not pursued.
- An inviter whose account is deleted or deactivated earns no rebate; the reason is logged.
- Inviters see their invitees' email addresses masked; only the System Owner sees them in full.

### Redeem codes
- The Owner creates them in batches (`POST /admin/commercial/manage/redeem-codes/batch`) and users redeem them on the wallet page (`POST /admin/commercial/redeem`). Each code has a use limit, and a user can redeem a given code once. `expires_in_days` is at most 3650; beyond it the answer is 400.

---

## 八、账户与站点 / Accounts and Site

### 注册
- 注册模式 `registration_mode`：`open`（默认）、`invite_only`（必须填有效的邀请码）或 `closed`。`allow_self_registration: false` 或关闭商业模块时，无论模式如何都视为关闭。
- 注册赠金 `welcome_credit_micro_usd` 默认 0；每个 IP（IPv6 按 /64 计）每小时最多注册 `register_rate_limit_per_hour`（默认 5）次。
- 已被占用的邮箱注册时，与其他失败一样返回 400 `registration_failed`，不透露账号是否存在。密码 7 个字符到 72 字节。
- 项目邀请（上游的 `/auth/invitations/<令牌>/register`）：有系统级 `write_users` 的用户随时可以发出邀请；项目管理员只能在注册模式为 `open` 时发出（`invite_only` 下仅系统管理员可创建邀请）。

### 邮箱验证码与找回密码
- 发信要先配置 SMTP：`smtp_host`、`smtp_port`、`smtp_username`、`smtp_password`、`smtp_from`、`smtp_tls_mode`（`starttls`、`tls` 或 `none`），只支持 AUTH PLAIN；用 `POST /admin/commercial/manage/smtp/test` 测试。
- 打开 `email_verification_required` 后，注册前要先用 `POST /commercial/public/email-code`（`purpose` 为 `register`）获取验证码。
- 找回密码：用 `purpose` 为 `reset_password` 获取验证码，再调用 `POST /commercial/auth/reset-password`；成功后该用户所有会话失效。没有配置 SMTP 时，申请验证码和找回密码都返回 503 `email_not_configured`。
- 控制台的注册页会先获取验证码再提交注册，「忘记密码」页用上面两个接口找回密码。
- 验证码 10 分钟有效，最多试 5 次；同一邮箱 60 秒 1 次、每小时 5 次，同一 IP 每小时 20 次。接口对存在和不存在的邮箱回答相同；已注册的邮箱申请注册验证码时会收到「你已有账号」提醒。

### 人机验证
- 同时填写 `turnstile_site_key` 和 `turnstile_secret_key` 后，登录、注册、发送验证码和找回密码都要通过 Cloudflare Turnstile。校验服务不可达或密钥无效时拒绝请求（503 `captcha_unavailable`）并告警。
- 控制台的登录、注册和「忘记密码」页均已接入 Turnstile 组件，会自动提交 `turnstile_token`。

### 会话
- 改密码、找回密码、用户自己「退出所有设备」（`POST /admin/commercial/sessions/logout-all`）、Owner 强制下线（`POST /admin/commercial/manage/users/<用户 ID>/sessions/revoke`，全站用 `POST /admin/commercial/manage/sessions/revoke-all`）都会吊销会话。本进程立即生效，其他副本最多晚 30 秒。
- 本人修改密码时保留当前会话，其他会话失效；管理员修改他人密码时该用户所有会话失效。

### 数据导出与注销
- 用户可导出自己的数据：`GET /admin/commercial/account/export`（JSON：用量按月份和模型汇总，按次和估算扣费逐条列出，另含退款、两步验证状态和每日消费上限；不含 API Key 明文、两步验证密钥、恢复码和上游成本），每人每小时 5 次。
- 注销：`POST /admin/commercial/account/delete`，请求体 `{"password":"...","confirm_forfeit":false}`。还有余额或有效套餐时返回 409 `balance_remaining`，确认放弃（`confirm_forfeit: true`）后才注销。注销会结清钱包、归档 API Key、匿名化并停用账号、吊销全部会话、删除两步验证；财务记录按用户 ID 保留。系统 Owner 和只用 SSO 登录、没有密码的账号不能自助注销。

### 法律文档
- 服务条款 `terms`、隐私政策 `privacy`、退款政策 `refund`、可接受使用政策 `acceptable_use` 各有中英文。Owner 用 `PUT /admin/commercial/manage/legal-docs/<slug>/<zh|en>`（`{"title":"...","body_markdown":"..."}`）编辑，每次保存生成新版本，旧版本保留。公开读取：`GET /commercial/public/legal/<slug>?locale=zh|en`。
- 初始内容是占位文本（带「请由律师审阅后替换」提示），上线前必须替换。正文中的 `{{brand}}` 和 `{{email}}` 会换成品牌名和客服联系方式。
- 前端的 `/terms` 和 `/privacy` 页面会直接读取此处保存的当前版本（渲染基础 Markdown，不含 GFM 表格插件）；上线前在运营后台替换占位文本即可。
- 注册时记录用户同意的服务条款和隐私政策版本；用户注册期间文档改了版本时返回 409 `legal_outdated`，需要重新确认。

### 公告与站点信息
- Owner 在 `/admin/commercial/manage/announcements` 增删改公告：中英文标题和正文、`level`（`info`、`warning` 或 `critical`）、起止时间和启用开关。生效的公告由 `GET /commercial/public/site` 返回，最多 20 条，缓存 10 秒。
- 客服与备案信息：`support_email`（默认空，为空时不对外返回）、`support_url`、`icp_number`、`police_record_number`、`police_record_url`，同样由 `GET /commercial/public/site` 返回。
- 前端页面已接入公告横幅（置顶公告优先）以及页脚中的客服与备案信息展示。

### 关键词审核
- 设置 `moderation_enabled`、`moderation_keywords`（每行一条：普通行按不区分大小写的子串匹配，`re:` 开头的行是 Go 正则）和 `moderation_action`（`block` 或 `log`，默认 `block`）。
- 只检查请求里的文本输入。`block` 命中时返回 400 `content_blocked`，不预扣、不扣费；`log` 只记录。命中记录不含原文，见 `GET /admin/commercial/manage/moderation/hits`，同时告警 `moderation_hit`。每个用户每分钟最多记 30 条，超出的照样拦截、不再记录。
- 系统 Owner、`enforce_billing: false`、无需鉴权的 API Key 不审核，WebSocket/Realtime 连接建立后的消息也不审核。关键词挡不住编码、拆字、谐音、图片里的文字等绕过，不能代替正式的内容安全服务。

### 租户可见范围
- 只有项目角色的用户不再获得系统级权限：看不到上游成本（GraphQL 中成本字段返回 null 或 0）、全站看板和渠道详情。持有系统级 `read_channels` 或 `read_dashboard` 的用户不受影响。
- 这类用户也不能给 API Key 或 Key 配置模板设置成本配额（返回 403）；成本配额超限的报错不带金额。请求的执行记录按所属请求的读取权限过滤；执行记录里发往上游的请求头、请求体、URL、模型名和上游原始响应，以及请求的响应头，对这类用户返回 null（`requestBody` 返回 `{}`），`errorMessage` 会脱敏上游 URL、查询参数与拨号/DNS 地址，也不能按上游 URL、模型名或 `errorMessage*` 过滤执行记录。渠道探测数据和上游账户额度（`providerQuotaStatus`）需要 `read_channels`；`allChannelSummarys` 对这类用户不返回上游地址、自定义端点、实时接口地址和自动禁用策略。
- 商业模块开启时，`/v1/models` 不返回 `pricing`（模型库价就是计费用的上游成本）；对外价格以 `/commercial/public/pricing` 为准。
- 商业模块开启时，系统设置里的「注入用量成本」开关锁定为关闭（打开会报错），API 响应一律不带 `usage.cost`，上游自己返回的成本也去掉。

### Sign-up
- `registration_mode` is `open` (the default), `invite_only` (a valid invite code is required) or `closed`. With `allow_self_registration: false` or the commercial module off, sign-up is closed whatever the mode says.
- The sign-up credit `welcome_credit_micro_usd` defaults to 0; each IP (IPv6 per /64) may sign up `register_rate_limit_per_hour` (default 5) times per hour.
- Signing up with an email already in use answers 400 `registration_failed`, like any other failure, so it does not reveal that the account exists. Passwords are 7 characters to 72 bytes.
- Project invitations (upstream's `/auth/invitations/<token>/register`): holders of the system-level `write_users` scope can invite at any time; project administrators only while `registration_mode` is `open` (under `invite_only`, only system administrators may create invitations).

### Email codes and password reset
- Email needs SMTP: `smtp_host`, `smtp_port`, `smtp_username`, `smtp_password`, `smtp_from` and `smtp_tls_mode` (`starttls`, `tls` or `none`); only AUTH PLAIN is supported. Test it with `POST /admin/commercial/manage/smtp/test`.
- With `email_verification_required` on, sign-up first needs a code from `POST /commercial/public/email-code` (`purpose` `register`).
- Password reset: request a code with `purpose` `reset_password`, then call `POST /commercial/auth/reset-password`; on success every session of that user ends. Without SMTP, both the code request and the reset answer 503 `email_not_configured`.
- The console's sign-up page requests the code before signing up, and its "forgot password" page resets passwords through the two endpoints above.
- Codes are valid for 10 minutes and allow 5 attempts; an address can request one every 60 seconds and 5 per hour, an IP 20 per hour. The endpoint answers the same for known and unknown addresses; a registered address that asks for a sign-up code gets an "you already have an account" email instead.

### Bot protection
- With both `turnstile_site_key` and `turnstile_secret_key` set, sign-in, sign-up, email-code requests and password reset all require Cloudflare Turnstile. When its verification API is unreachable or the secret is invalid, requests are refused (503 `captcha_unavailable`) and an alert goes out.
- The console's sign-in, sign-up and "forgot password" pages render the Turnstile widget and submit `turnstile_token` automatically.

### Sessions
- Password changes, password resets, a user's own "sign out everywhere" (`POST /admin/commercial/sessions/logout-all`) and Owner sign-outs (`POST /admin/commercial/manage/users/<user id>/sessions/revoke`, or `POST /admin/commercial/manage/sessions/revoke-all` for everyone) revoke sessions. This takes effect at once in the same process and within 30 seconds on other replicas.
- Changing your own password keeps the current session and ends the others; an administrator changing someone else's password ends all of that user's sessions.

### Data export and account deletion
- Users can export their data: `GET /admin/commercial/account/export` (JSON: usage summed by month and model, per-call and estimated charges one by one, refunds, the two-factor status and the daily spend cap; without API key values, the two-factor secret, recovery codes or upstream cost), 5 times per hour.
- Deletion: `POST /admin/commercial/account/delete` with `{"password":"...","confirm_forfeit":false}`. With a balance or an active plan left the answer is 409 `balance_remaining`, and the account is deleted only once the user gives them up (`confirm_forfeit: true`). Deletion settles the wallet, archives the API keys, anonymizes and disables the account, revokes every session and deletes the two-factor settings; financial records stay, linked by user ID. The System Owner and SSO-only accounts without a password cannot delete themselves.

### Legal documents
- Terms of service `terms`, privacy policy `privacy`, refund policy `refund` and acceptable use policy `acceptable_use` each exist in Chinese and English. The Owner edits them with `PUT /admin/commercial/manage/legal-docs/<slug>/<zh|en>` (`{"title":"...","body_markdown":"..."}`); every save creates a new version and older ones are kept. Public reads: `GET /commercial/public/legal/<slug>?locale=zh|en`.
- The initial text is a placeholder (with a note to have a lawyer replace it) and must be replaced before going live. `{{brand}}` and `{{email}}` in the text are replaced with the brand name and the support contact.
- The frontend's `/terms` and `/privacy` pages load the active versions stored here (basic Markdown rendering without GFM table plugins); replace the placeholder text in the admin console before going live.
- Sign-up records the versions of the terms and privacy policy the user accepted; if a document changes while someone signs up, the answer is 409 `legal_outdated` and they confirm again.

### Announcements and site details
- The Owner manages announcements at `/admin/commercial/manage/announcements`: titles and bodies in Chinese and English, `level` (`info`, `warning` or `critical`), start and end times and an enabled switch. Active announcements are returned by `GET /commercial/public/site`, at most 20, cached for 10 seconds.
- Support and filing details: `support_email` (empty by default, and left out of public responses while empty), `support_url`, `icp_number`, `police_record_number` and `police_record_url`, also returned by `GET /commercial/public/site`.
- The frontend displays active announcements (pinned first) in the announcement bar and shows support and filing details in the footer.

### Keyword moderation
- Settings: `moderation_enabled`, `moderation_keywords` (one rule per line: plain lines match as case-insensitive substrings, lines starting with `re:` are Go regular expressions) and `moderation_action` (`block` or `log`, default `block`).
- Only the text input of requests is checked. A `block` match answers 400 `content_blocked` with nothing reserved or charged; `log` only records it. Hits are recorded without the text at `GET /admin/commercial/manage/moderation/hits` and raise the `moderation_hit` alert. At most 30 hits a minute are recorded per user; requests past that are blocked all the same but not recorded.
- System Owners, `enforce_billing: false` and no-auth API keys are not moderated, and neither are messages on an established WebSocket/Realtime connection. Keywords cannot stop encodings, split characters, homophones, text in images and similar tricks, so they do not replace a real content safety service.

### What tenants can see
- Users with project roles only no longer get system-level permissions: they cannot see upstream cost (cost fields in GraphQL return null or 0), the site-wide dashboards or channel details. Holders of the system-level `read_channels` or `read_dashboard` scope are not affected.
- Such users cannot set cost quotas on API keys or key profile templates either (403), and a cost quota error carries no amounts. Request executions follow the read rules of their request; the headers, body, URL and model name an execution sent upstream and the raw upstream response, as well as a request's response headers, read as null for such users (`requestBody` as `{}`), `errorMessage` redacts upstream URLs, query parameters and dial/DNS targets, and executions cannot be filtered by upstream URL, model name or `errorMessage*`. Channel probe data and upstream account quotas (`providerQuotaStatus`) need `read_channels`; `allChannelSummarys` gives such users no upstream address, custom endpoints, realtime endpoint or auto-disable policy.
- With the commercial module on, `/v1/models` leaves out `pricing` (model library prices are the upstream cost billing uses); public prices are at `/commercial/public/pricing`.
- With the commercial module on, the usage cost injection switch in the system settings stays off (turning it on fails), and API responses carry no `usage.cost`, not even a cost the upstream reports itself.

---

## 九、商业层测试 / Commercial Tests

### 在 PostgreSQL 与 MySQL 上运行
- `go test ./internal/commercial/...` 默认使用内存 SQLite。设置 `AXONHUB_COMMERCIAL_TEST_PG_DSN`（如 `postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable`）或 `AXONHUB_COMMERCIAL_TEST_MYSQL_DSN`（如 `root:root@tcp(127.0.0.1:3306)/?parseTime=true&charset=utf8mb4`）后，同一批测试改在该数据库上运行。两个变量只设一个，都设置时使用 PostgreSQL。
- 每个测试新建一个以 `ct_` 开头的库，测试结束时删除，因此账号需要建库和删库权限。库名是固定的，开库前会先删除中断运行留下的同名库，所以一台数据库服务器同一时间只能跑一个测试进程。不要把测试指向存有真实数据的实例。
- 依赖 SQLite 的测试在其他数据库上会跳过，原因写在 `-v` 输出里。
- MySQL 的 `binlog_format` 不能是 `STATEMENT`（8.0 默认为 `ROW`）：订单入账和退款在 READ COMMITTED 隔离级别下执行，InnoDB 在 STATEMENT 格式下会拒绝这类写入。生产环境同样如此。
- CI 的「Commercial tests (PostgreSQL, MySQL)」任务在 `postgres:16` 和 `mysql:8.0` 上各跑一遍，两个数据库均阻塞合并。

### Running on PostgreSQL and MySQL
- `go test ./internal/commercial/...` uses in-memory SQLite by default. Set `AXONHUB_COMMERCIAL_TEST_PG_DSN` (for example `postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable`) or `AXONHUB_COMMERCIAL_TEST_MYSQL_DSN` (for example `root:root@tcp(127.0.0.1:3306)/?parseTime=true&charset=utf8mb4`) to run the same tests on that database. Set only one of them; with both set, PostgreSQL is used.
- Each test creates its own database, named `ct_…`, and drops it when it ends, so the account must be able to create and drop databases. The names are fixed, and a database left behind by an interrupted run is dropped first, so run only one test process against a database server at a time. Never point the tests at a server that holds real data.
- Tests that depend on SQLite are skipped on the other databases, with the reason in the `-v` output.
- MySQL's `binlog_format` must not be `STATEMENT` (8.0 defaults to `ROW`): order settlement and refunds run at READ COMMITTED, and InnoDB refuses their writes with a STATEMENT-format binlog. The same holds in production.
- The CI job "Commercial tests (PostgreSQL, MySQL)" runs them on `postgres:16` and `mysql:8.0`; both databases block merges.
