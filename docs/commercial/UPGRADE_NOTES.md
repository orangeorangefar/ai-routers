# 升级说明 / Upgrade Notes

[中文](#中文) · [English](#english)

## 中文

本文列出第三轮加固版本相对此前版本的默认值变化、破坏性变化和部署变化。升级前先按 [DEPLOYMENT.md](DEPLOYMENT.md) 第 5 节备份数据库。

### 1. 升级前检查

1. 备份数据库，并离线保存 `.env`。
2. compose 部署：`.env` 必须有 `GATEWAY_TAG`、`REDIS_PASSWORD`、`AXONHUB_COMMERCIAL_SECRET_KEY`（`openssl rand -hex 32`），且 `config.commercial.yml` 必须存在（`cp config.commercial.example.yml config.commercial.yml`），缺任何一项 compose 都拒绝启动。
3. PostgreSQL 上商业表很大时，先用 `CREATE INDEX CONCURRENTLY` 预建新索引（DEPLOYMENT.md 第 10 节）。
4. 多副本滚动升级：先设 `commercial.encrypt_channel_credentials: false`；注意配置了 `commercial.secret_key` 后，新版本副本启动会自动通过 `backfillSettingsSecretsHook` 将存量明文运行时密钥加密写回库，若旧版本副本尚不支持 `enc:v1:` 密文，请先完成全量升级再注入 `commercial.secret_key` 或改为停机切换（DEPLOYMENT.md 第 8 节）。
5. 若已有部署仍在使用未修改的 v1 占位隐私政策，请在商业运营后台 `/commercial` 更新（或替换为律师审阅文本），以反映已补充采集的 IP/UA、条款同意记录与两步验证/OIDC 绑定信息。
6. 上线前为所有对外模型定价，并为开放的按次端点配置按次价格，否则请求返回 403 `model_not_priced`（DEPLOYMENT.md 第 11 节）。
7. 系统货币必须是 USD 或 CNY，否则计费请求全部返回 503。
8. 两步验证、注册邮箱验证码和 Turnstile 已接入控制台：登录页和 OIDC 回调页会要求两步验证的验证码或恢复码，「账户与安全」页可以开通两步验证，注册页会先获取邮箱验证码再提交，登录、注册和「忘记密码」页均显示 Turnstile（[COMMERCIAL_GUIDE.md](COMMERCIAL_GUIDE.md) 第五、八节）。

### 2. 默认值变化

| 项目 | 以前 | 现在 |
| --- | --- | --- |
| 注册赠金 `welcome_credit_micro_usd` | $1 | 0 |
| 邀请返佣 | 被邀请人每笔已付订单都返 | 只返第一笔已付订单（`rebate_first_order_only`，未设置时为 true） |
| 新账号单笔付款 | 不限 | 注册 7 天内单笔不超过 $200（`new_account_days`、`new_account_max_topup_micro`），超出返回 400 `topup_limit_new_account` |
| 客服邮箱 `support_email` | 一个示例地址 | 空；为空时公开接口不返回该字段 |
| 没有价格的模型 | 按兜底价放行 | 403 `model_not_priced`，除非打开 `allow_unpriced_models`；按次端点无论如何都要按次价格 |
| 准入预扣 | 固定 $0.01 起 | 按价格估算的最高费用，不低于 `min_reserve_micro_usd` |
| 每个用户在途请求数 | 不限 | 8（`max_inflight_per_user`），超出返回 429 `too_many_inflight` |
| Redis 或注册限流器故障 | 计费只按余额检查后放行，注册直接放行 | 计费请求和注册返回 503，并告警 |
| GraphQL 内省 | 开启 | 关闭（`server.graphql_introspection`） |
| 管理端 GraphQL 复杂度 | 不限 | 上限 500（插件 GraphQL 仍为 1000） |
| 系统初始化 | 无需令牌 | 需要初始化令牌（`X-Init-Token` 请求头，见 DEPLOYMENT.md 第 3 节） |
| 示例套餐 | 写入时即启用 | 写入时未启用（只在套餐表为空时写入，已有的套餐不变） |
| 渠道凭证 | 明文落库 | 配置主密钥后加密落库（`commercial.encrypt_channel_credentials`，默认 true） |
| 运行时设置里的密钥 | 明文落库 | 配置主密钥后保存时加密（`enc:v1:` 前缀） |
| 管理员配置的出站地址（渠道 Base URL、拉取模型、额度查询、通知 webhook） | 不限制目标 | 云元数据和链路本地地址一律拒绝；`server.outbound_allow_private_networks`（默认 true，生产示例 false）控制内网地址 |
| 单次调用费用上限 `max_charge_per_call_micro` | 不限 | `$50`（未设置时；`0` 表示不限），准入超出返回 400 `max_charge_per_call_exceeded`，结算超出触发 `charge_exceeded_cap` 告警 |
| 审核命中记录保留天数 `moderation_hit_retention_days` | 永久保留 | 180 天（未设置时；`0` 表示永久保留，最大 3650） |
| Redis 强制要求 `commercial.require_redis` | 未连通时静默回退内存 | 默认 `false`（生产示例 `true`）；为 `true` 且未配置或连不上 Redis 时启动报错退出 |
| OIDC 信任 IdP MFA `trust_idp_mfa` | OIDC 登录跳过本地 MFA | 默认 `false`；开启了 TOTP 的账号经 OIDC 登录时需在 `/oauth/oidc/exchange` 完成二次验证（401 `mfa_required`） |
| SQLite 文件 DSN `cache=shared` | 示例配置包含 `cache=shared` | 已从全部文件型 SQLite DSN 移除；已有生产/本地 `config.yml` 若仍含 `cache=shared` 请手动删除以避免并发写入触发 `SQLITE_LOCKED`（`busy_timeout` 不会重试） |

已经保存过的运行时设置保留库里的值：例如以前保存过 $1 的注册赠金、示例客服邮箱，升级后仍然生效，要在后台手动修改。库里没有的新字段取新默认值，所以只返首单和新账号限额在升级后立即生效。

### 3. 接口与权限的破坏性变化

公开与用户接口：

- `GET /commercial/public/pricing`：删除 `sell_price_multiplier`；价格改为与结算同一口径（渠道模型价，没有时用模型库价，换算成美元后乘零售倍率，多渠道取最高）；新增 `per_request_usd`、`priced`、`price_source`、`highest_of_channels`。
- `GET /commercial/public/brand`：`support_email` 为空时不返回；`allow_self_registration` 等于「生效的注册模式不是 closed」；`public_api_base_url` 只取配置的 `public_api_base_url` 或 `public_web_base_url`，都没配置时为空（以前用请求的域名）。
- 商业模块开启时，`/v1/models` 不返回 `pricing`，API 响应不带 `usage.cost`（上游自己返回的成本也去掉），系统设置里的「注入用量成本」开关打不开。
- `POST /commercial/auth/register`：邮箱已被占用时由 409 改为 400 `registration_failed`；密码 7 个字符到 72 字节；注册限流器故障时返回 503。注册和邮箱验证码按 IP 限流时，IPv6 按 /64 计。
- `POST /admin/auth/signin`：同一邮箱 15 分钟内失败 5 次或同一 IP 失败 20 次后返回 429（带 `Retry-After`），30 天内登录成功过的 IP（IPv6 按 /64）对该邮箱另计 5 次；只能 OIDC 登录的账号由 500 改为 401；开启两步验证的账号返回 401 `mfa_required` / `mfa_invalid`。
- `POST /commercial/auth/reset-password`：没有配置 SMTP 时返回 503 `email_not_configured`（以前是 400 `invalid_email_code`）。
- 计费请求：钱包余额为负时返回 402 `wallet_in_debt`，有套餐额度也一样，充值补上欠款后恢复；API Key 的付款账户被停用后返回 403 `account_disabled`（最多延迟 60 秒），以前停用账号的 API Key 照常可用。API Key 超出成本配额时的报错固定为 `cost quota exceeded`，不再带金额。
- 会话吊销：本人改密后其他会话失效，管理员改他人密码或用户找回密码后该用户全部会话失效，被吊销的会话在所有 JWT 接口返回 401。
- `GET /admin/commercial/ledger`：删除 `upstream_cost_micro`；流水的 `currency` 一律为 `USD`（迁移 `20261213_billing_0012_ledger_currency_usd` 把旧的 CNY 流水改标为 USD，金额本来就是微美元，不变）。会出现以前没有写入过的流水类型 `plan_refund`、`refund`、`rebate_reversal` 和 `account_closure`。
- 订单：新增状态 `cancelled`、`failed`、`partially_refunded`、`refunded`；新增字段 `refunded_micro`、`subscription_id`、`payment`。过期、取消或失败的订单在渠道确认到账后照样入账（以前过期超过 24 小时会拒绝）；渠道在后台被关闭后，只要验签密钥还在，回调照常入账。`sandbox-pay` 对已过期订单返回 410。已注销账号的订单到账后照常入账并告警 `payment_for_closed_account`；邀请人已注销或被停用时不返佣。充值金额按整分入账。
- 套餐：持有其他有效套餐时购买返回 409 `plan_switch_blocked`（以前直接作废旧套餐）；再买同一套餐为续费；订阅改为购买时的条款快照；Plan 新增 `period_days`、`period_quota_micro`。开通或续费后会到 2038-01-19 或更晚时返回 409 `plan_expiry_too_late`。续费过的订阅，全额退一笔订单只收回这笔订单买的那一段，不再取消整个订阅。

管理端：

- `GET /admin/commercial/manage/overview`：收入改为钱包实付的用量加套餐销售，套餐额度支付的用量不再计入；`total_retail_charge_micro` 等旧字段名保留但含义随之改变。套餐销售额减去的退款记在退款当天，单日可能为负；新增 `topup_refunds_micro`、`forfeited_micro`；`paid_orders`、`topup_micro` 包含之后退款的订单。毛利再减去发放的赠送额度，新增 `bonus_micro`。`reports/export` 的 CSV 末尾新增 `topup_refund_usd`、`forfeited_usd`、`bonus_usd` 三列，并多出订单退款（`refund`）、注销放弃余额（`account_closure`）和赠送额度（`welcome_bonus`、`redeem`、`invite_rebate`、`rebate_reversal`、管理员加款 `admin_adjust`）的行。
- `PUT /admin/commercial/manage/settings`：以 `enc:v1:` 开头的密钥值返回 400；库里的密钥解不开时，设置接口返回 500、计费请求返回 503。`alert_webhook_url` 改为密钥字段：读取时返回 `***`，原样提交即保留原值，保存时加密。
- `POST /admin/commercial/manage/redeem-codes/batch`：`expires_in_days` 超过 3650 返回 400。
- `POST /admin/invitations`：没有系统级 `write_users` 时，需要对该项目有 `write_users`，并且注册模式必须为 `open`（`invite_only` 下仅系统管理员可创建邀请）。
- 渠道 OAuth 辅助接口（`/admin/{codex,xai,claudecode,antigravity,copilot}/...`）需要系统级 `write_channels`；Playground 指定 `channel_id` 需要系统级 `read_channels`。
- 补充变化：登录接口 `POST /admin/auth/signin` 在配置 Turnstile 后强制校验人机验证；`public_web_base_url` 为空时先回退到 `server.public_url`；易支付强制校验 `easypay_alipay`/`easypay_wechat` 子渠道开关且 `easypay_base_url` 必须为 `https://`（回环地址除外）；`overview` 的 `rebates_micro` 改为扣除返佣冲回（`rebate_reversal`）后的净额；公告新增 `pinned` 置顶字段；按次价格新增 `description` 说明字段；新增 `GET /admin/commercial/ledger/export` 流式 CSV 导出与 `reports/export?user_id=` 筛选；`GET /admin/commercial/manage/audit-logs` 支持 `from`/`to` 日期筛选；`GET /admin/commercial/invites` 支持分页并返回 `records_total`。

GraphQL：

- 内省默认关闭；管理端复杂度上限 500，超出返回 `COMPLEXITY_LIMIT_EXCEEDED`。
- 项目角色（包括个人项目的 Owner）只授予项目级权限，不再带系统级权限：系统设置、渠道、插件、数据存储、项目管理等操作被拒绝。
- 看板和分析查询需要系统级 `read_dashboard`，不再向租户返回全站数据或零值。
- `addUserToProject` 只允许系统 Owner 或持有系统级 `write_users` 的用户调用。
- 商业模块开启且调用方既没有 `read_channels` 也没有 `read_dashboard` 时，成本字段返回 null 或 0，用成本、渠道或数据存储做过滤条件的查询被拒绝；项目成员看到的渠道摘要不含备注、错误信息、大部分设置、上游地址、自定义端点和自动禁用策略。执行记录里发往上游的请求头、请求体、URL、模型名、上游原始响应和请求的响应头返回 null（`requestBody` 返回 `{}`），也不能按上游 URL 或模型名过滤执行记录。上游账户额度（`providerQuotaStatus`）需要 `read_channels`。
- `checkForUpdate` 改为读取 `orangeorangefar/ai-routers` 的 Release，并且需要 `read_settings`；`checkProviderQuotas` 需要 `write_channels`；`previewPromptProtectionRule` 需要 `read_channels`。
- 请求执行记录（`RequestExecution`，包括 `node(id)` 和关联查询）按所属请求的读取规则过滤；对非系统查看者，`RequestExecution.errorMessage` 会脱敏上游 URL、查询参数与拨号/DNS 地址，且拒绝 `errorMessage*` 过滤条件。渠道探测（`ChannelProbe`）需要 `read_channels`。
- 商业模块开启且调用方既没有 `read_channels` 也没有 `read_dashboard` 时，给 API Key 或 Key 配置模板设置成本配额返回 403。
- `updateMyPassword`：同一账号 15 分钟内旧密码校验失败 5 次后返回错误码 `TOO_MANY_ATTEMPTS`。

### 4. 部署变化

- compose：上面三项变量必填；`AXONHUB_DB_DSN` 改为 keyword/value 形式；去掉 `COMMERCIAL_CONFIG_FILE` 覆盖和 `gateway_logs` 卷；Redis 设置 `maxmemory 384mb`（`noeviction`），写满后计费返回 503，需要监控（DEPLOYMENT.md 第 9 节）。
- nginx：`/health` 只对本机和私网开放；`X-Forwarded-For` 只传 nginx 看到的客户端地址（前面有 CDN 时改用 `set_real_ip_from`）；新增验证码、找回密码、订单和支付回调的限流；CSP 放行 Cloudflare Turnstile。`nginx.conf` 是单文件挂载，更新后用 `--force-recreate` 重建容器。
- 示例配置：缓存键改为 `cache.memory.expiration` / `cache.memory.cleanup_interval`（旧示例里的 `cache.default_expiration` 不生效）；指标默认关闭（旧示例开启指标却没有配置 exporter，网关会启动失败）。
- 镜像和发布包新增 `llm/COPYING`（GPLv3 全文）和修改过的上游文件清单 `docs/MODIFIED_UPSTREAM_FILES.md`。
- 新增配置 `commercial.migration_timeout`（默认 30 分钟）：启动时商业库迁移的时限，不再和启动的其他步骤共用 30 秒。
- 告警：对账放弃的 `settlement_failed`/`reconcile` 每轮合成一条，payload 由 `usage_log_id` 改为 `usage_log_ids` 和 `count`；新增 `channel_credentials`/`sync_failed`。

### 5. 数据库迁移

网关启动时自动执行以下迁移，已执行过的会跳过：

`20261212_base_0001_baseline`、`20261212_base_0002_audit_logs`、`20261213_billing_0001_settlement_cost_unknown` 至 `20261213_billing_0012_ledger_currency_usd`、`20261213_payments_0001_payment_events` 至 `20261213_payments_0007_plan_order_subscriptions`、`20261213_security_0001_user_mfa`、`20261213_accounts_0001_email_codes` 至 `20261213_accounts_0006_moderation_hits`、`20261216_billing_0001_call_price_description`、`20261216_billing_0002_reconcile_failures`、`20261216_accounts_0001_announcement_pinned`、`20261216_accounts_0002_moderation_hits_created_idx`。

迁移只会前进。回滚到旧版本时，同时恢复升级前的数据库转储（升级之后写入的数据会丢失）；回滚前先按 DEPLOYMENT.md 第 8 节把渠道凭证解回明文。

## English

These notes list the default changes, breaking changes and deployment changes of the round-three hardening release compared with earlier versions. Back up the database as described in section 5 of [DEPLOYMENT.md](DEPLOYMENT.md) before upgrading.

### 1. Before upgrading

1. Back up the database, and keep `.env` offline.
2. Compose deployments: `.env` must set `GATEWAY_TAG`, `REDIS_PASSWORD` and `AXONHUB_COMMERCIAL_SECRET_KEY` (`openssl rand -hex 32`), and `config.commercial.yml` must exist (`cp config.commercial.example.yml config.commercial.yml`); compose refuses to start without any of them.
3. On PostgreSQL with large commercial tables, create the new indexes with `CREATE INDEX CONCURRENTLY` first (section 10 of DEPLOYMENT.md).
4. Rolling upgrades of several replicas: set `commercial.encrypt_channel_credentials: false` first; note that once `commercial.secret_key` is set, a new replica automatically encrypts legacy plaintext runtime secrets on startup via `backfillSettingsSecretsHook`, so if older replicas cannot read `enc:v1:` ciphertext, upgrade all replicas before setting `commercial.secret_key` or switch over with downtime (section 8 of DEPLOYMENT.md).
5. Existing deployments still serving the unedited v1 seed privacy policy should update it in `/commercial` (or replace it with counsel-reviewed text) so it reflects IP/User-Agent, legal acceptance, and MFA/OIDC binding disclosures.
6. Before going live, price every public model and give the per-call endpoints you offer per-call prices, or requests get 403 `model_not_priced` (section 11 of DEPLOYMENT.md).
7. The system currency must be USD or CNY, or every metered request gets 503.
8. Two-factor authentication, sign-up email codes and Turnstile are in the console: the sign-in and OIDC callback pages ask for the two-factor code or a recovery code, the Account & security page turns two-factor on, the sign-up page requests the email code before signing up, and the sign-in, sign-up and "forgot password" pages all show Turnstile (sections 5 and 8 of [COMMERCIAL_GUIDE.md](COMMERCIAL_GUIDE.md)).

### 2. Default changes

| Item | Before | Now |
| --- | --- | --- |
| Sign-up credit `welcome_credit_micro_usd` | $1 | 0 |
| Invite rebates | every paid order of the invitee | first paid order only (`rebate_first_order_only`, true when unset) |
| Payments by new accounts | unlimited | at most $200 per order during the first 7 days (`new_account_days`, `new_account_max_topup_micro`); beyond it 400 `topup_limit_new_account` |
| Support email `support_email` | an example address | empty, and left out of public responses while empty |
| Models without a price | let through at the fallback rate | 403 `model_not_priced` unless `allow_unpriced_models` is on; per-call endpoints always need a per-call price |
| Admission reservation | fixed, from $0.01 | the highest cost estimated from prices, at least `min_reserve_micro_usd` |
| In-flight requests per user | unlimited | 8 (`max_inflight_per_user`); beyond it 429 `too_many_inflight` |
| Redis or sign-up limiter failure | billing checked the balance only and let requests through; sign-ups went through | metered requests and sign-ups get 503, with an alert |
| GraphQL introspection | on | off (`server.graphql_introspection`) |
| Admin GraphQL complexity | unlimited | limit 500 (plugin GraphQL stays at 1000) |
| System initialization | no token | needs the initialization token (`X-Init-Token` header, section 3 of DEPLOYMENT.md) |
| Example plans | enabled when written | disabled when written (only written into an empty plan table; existing plans are untouched) |
| Channel credentials | stored in plaintext | encrypted once the master key is set (`commercial.encrypt_channel_credentials`, default true) |
| Secrets in the runtime settings | stored in plaintext | encrypted when saved once the master key is set (`enc:v1:` prefix) |
| Admin-configured outbound URLs (channel base URLs, model fetching, quota checks, notifier webhooks) | any destination | cloud metadata and link-local addresses are always refused; `server.outbound_allow_private_networks` (default true, prod example false) governs private addresses |
| Per-call charge cap `max_charge_per_call_micro` | unlimited | `$50` when unset (`0` = unlimited); admission past cap returns 400 `max_charge_per_call_exceeded`, settlement past cap emits `charge_exceeded_cap` |
| Moderation hit retention `moderation_hit_retention_days` | kept forever | 180 days when unset (`0` = forever, max 3650) |
| Require Redis `commercial.require_redis` | falls back to memory | `false` (`true` in prod example); when `true`, startup fails if Redis is unconfigured or unreachable |
| OIDC trust IdP MFA `trust_idp_mfa` | OIDC bypassed local MFA | `false`; TOTP-enrolled users signing in via OIDC must complete MFA at `/oauth/oidc/exchange` (401 `mfa_required`) |
| SQLite file DSN `cache=shared` | included in example configs | removed from all file-backed SQLite DSNs; remove `cache=shared` from existing `config.yml` files to avoid `SQLITE_LOCKED` under concurrent writes (`busy_timeout` does not retry it) |

Runtime settings saved earlier keep their stored values: a $1 sign-up credit or the example support email saved before still apply after the upgrade and must be changed in the console. New fields missing from the stored settings take the new defaults, so first-order-only rebates and the new-account limit apply right after the upgrade.

### 3. Breaking API and permission changes

Public and user endpoints:

- `GET /commercial/public/pricing`: `sell_price_multiplier` is gone; prices follow billing (the channel's model price, else the model library price, converted to US dollars, multiplied by the sell multiplier, highest across channels); new fields `per_request_usd`, `priced`, `price_source` and `highest_of_channels`.
- `GET /commercial/public/brand`: `support_email` is left out while empty; `allow_self_registration` means "the effective registration mode is not closed"; `public_api_base_url` comes only from the configured `public_api_base_url` or `public_web_base_url`, and is empty when neither is set (it used to be the host of the request).
- With the commercial module on, `/v1/models` leaves out `pricing`, API responses carry no `usage.cost` (a cost the upstream reports is dropped too), and the usage cost injection switch in the system settings cannot be turned on.
- `POST /commercial/auth/register`: an email already in use answers 400 `registration_failed` instead of 409; passwords are 7 characters to 72 bytes; a failing sign-up limiter answers 503. The per-IP limits on sign-ups and email codes count an IPv6 /64 as one IP.
- `POST /admin/auth/signin`: 5 failures per email or 20 per IP within 15 minutes answer 429 (with `Retry-After`), and an IP (IPv6 /64) that signed in to the account within 30 days gets 5 attempts of its own; OIDC-only accounts get 401 instead of 500; accounts with two-factor authentication get 401 `mfa_required` / `mfa_invalid`.
- `POST /commercial/auth/reset-password`: without SMTP the answer is 503 `email_not_configured` (it used to be 400 `invalid_email_code`).
- Metered requests: a negative wallet balance answers 402 `wallet_in_debt`, plan quota or not, until a top-up clears the debt; an API key whose paying account is deactivated answers 403 `account_disabled` (within 60 seconds), where such keys used to keep working. An API key over its cost quota gets the fixed message `cost quota exceeded`, without amounts.
- Session revocation: changing your own password ends your other sessions, an administrator changing someone's password or a password reset ends all of that user's sessions, and revoked sessions get 401 on every JWT endpoint.
- `GET /admin/commercial/ledger`: `upstream_cost_micro` is gone; entries always have `currency` `USD` (migration `20261213_billing_0012_ledger_currency_usd` relabels older CNY entries as USD; their amounts were micro-USD all along and stay as they are). Entries of types never written before now appear: `plan_refund`, `refund`, `rebate_reversal` and `account_closure`.
- Orders: new states `cancelled`, `failed`, `partially_refunded` and `refunded`; new fields `refunded_micro`, `subscription_id` and `payment`. Expired, cancelled and failed orders are credited when the provider confirms the money (expired orders older than 24 hours used to be refused), and callbacks are credited even after a provider is switched off in the console, as long as its verification secrets are kept. `sandbox-pay` answers 410 for expired orders. An order of a deleted account is still credited when paid and raises `payment_for_closed_account`; an inviter whose account is deleted or deactivated earns no rebate. Top-ups are credited in whole cents.
- Plans: buying while another plan is active answers 409 `plan_switch_blocked` (the old plan used to be dropped silently); buying the same plan again renews it; subscriptions keep a snapshot of the terms at purchase; plans gain `period_days` and `period_quota_micro`. A purchase or renewal that would run until 2038-01-19 or later answers 409 `plan_expiry_too_late`. On a renewed subscription, a full refund of one order takes back only what that order bought instead of cancelling the subscription.

Admin endpoints:

- `GET /admin/commercial/manage/overview`: revenue is now usage paid from wallets plus plan sales, and usage paid from plan quota no longer counts; old field names such as `total_retail_charge_micro` stay but follow the new meaning. Refunds come off plan sales on the day refunded, so a day's plan sales can be negative; `topup_refunds_micro` and `forfeited_micro` are new; `paid_orders` and `topup_micro` include orders refunded since. Gross profit also subtracts the free credit granted, in the new `bonus_micro`. The `reports/export` CSV gains three last columns, `topup_refund_usd`, `forfeited_usd` and `bonus_usd`, and rows for order refunds (`refund`), forfeited balances (`account_closure`) and free credit (`welcome_bonus`, `redeem`, `invite_rebate`, `rebate_reversal` and admin credits, `admin_adjust`).
- `PUT /admin/commercial/manage/settings`: secret values starting with `enc:v1:` answer 400; when stored secrets cannot be decrypted, the settings endpoints answer 500 and metered requests 503. `alert_webhook_url` is a secret now: it reads as `***`, sending `***` back keeps the stored value, and it is encrypted when saved.
- `POST /admin/commercial/manage/redeem-codes/batch`: `expires_in_days` above 3650 answers 400.
- `POST /admin/invitations`: without the system-level `write_users` scope, the caller needs `write_users` on the project and registration mode must be `open` (under `invite_only`, only system admins may create invitations).
- Channel OAuth helpers (`/admin/{codex,xai,claudecode,antigravity,copilot}/...`) need system-level `write_channels`; choosing a `channel_id` in the Playground needs system-level `read_channels`.
- Additional updates: `POST /admin/auth/signin` enforces Turnstile when configured; `public_web_base_url` falls back to `server.public_url`; EasyPay enforces `easypay_alipay`/`easypay_wechat` sub-channel toggles and requires `https://` for `easypay_base_url` (except loopback); `overview.rebates_micro` is now net of `rebate_reversal` entries; announcements gain `pinned`; per-call prices gain `description`; added streaming `GET /admin/commercial/ledger/export` CSV and `reports/export?user_id=` filter; `GET /admin/commercial/manage/audit-logs` supports `from`/`to` date filters; `GET /admin/commercial/invites` supports pagination with `records_total`.

GraphQL:

- Introspection is off by default; the admin endpoint has a complexity limit of 500 and answers `COMPLEXITY_LIMIT_EXCEEDED` beyond it.
- Project roles (personal project owners included) grant project scopes only, never system scopes: system settings, channels, plugins, data storages, project management and similar operations are refused.
- Dashboard and analytics queries need system-level `read_dashboard` and no longer return site-wide data or zeros to tenants.
- `addUserToProject` is limited to the System Owner and holders of system-level `write_users`.
- With the commercial module on and a caller holding neither `read_channels` nor `read_dashboard`, cost fields return null or 0, filters on cost, channels or data storages are refused, and channel summaries for project members omit remarks, error messages, most settings, upstream addresses, custom endpoints and auto-disable policies. The headers, body, URL and model name an execution sent upstream, the raw upstream response and a request's response headers read as null (`requestBody` as `{}`), and executions cannot be filtered by upstream URL or model name. Upstream account quotas (`providerQuotaStatus`) need `read_channels`.
- `checkForUpdate` reads the releases of `orangeorangefar/ai-routers` and needs `read_settings`; `checkProviderQuotas` needs `write_channels`; `previewPromptProtectionRule` needs `read_channels`.
- Request executions (`RequestExecution`, through `node(id)` and edges too) follow the read rules of their request; for non-system viewers, `RequestExecution.errorMessage` redacts upstream URLs, query parameters and dial/DNS targets, and `errorMessage*` filters are rejected. Channel probes (`ChannelProbe`) need `read_channels`.
- With the commercial module on, a caller holding neither `read_channels` nor `read_dashboard` gets 403 when setting a cost quota on an API key or a key profile template.
- `updateMyPassword`: after 5 failed old-password checks for one account within 15 minutes it answers with error code `TOO_MANY_ATTEMPTS`.

### 4. Deployment changes

- Compose: the three variables above are required; `AXONHUB_DB_DSN` uses the keyword/value form; the `COMMERCIAL_CONFIG_FILE` override and the `gateway_logs` volume are gone; Redis runs with `maxmemory 384mb` (`noeviction`), so a full Redis makes billing answer 503 and needs monitoring (section 9 of DEPLOYMENT.md).
- nginx: `/health` answers only the host and private networks; `X-Forwarded-For` carries only the client address nginx saw (use `set_real_ip_from` behind a CDN); new rate limits for email codes, password reset, orders and payment callbacks; the CSP allows Cloudflare Turnstile. `nginx.conf` is a single-file mount, so recreate the container with `--force-recreate` after updating it.
- Example config: the cache keys are `cache.memory.expiration` / `cache.memory.cleanup_interval` (the old example's `cache.default_expiration` had no effect); metrics are off by default (the old example enabled them without an exporter, which stopped the gateway at startup).
- Images and release archives now include `llm/COPYING` (the GPLv3 text) and the list of modified upstream files, `docs/MODIFIED_UPSTREAM_FILES.md`.
- New setting `commercial.migration_timeout` (default 30 minutes): the time limit of the commercial migrations at startup, which no longer share the 30 seconds of the other startup steps.
- Alerts: the `settlement_failed`/`reconcile` alert for usage the reconcile job gave up on comes once a run, with `usage_log_ids` and `count` in its payload instead of `usage_log_id`; `channel_credentials`/`sync_failed` is new.

### 5. Database migrations

The gateway runs these migrations at startup and skips the ones already applied:

`20261212_base_0001_baseline`, `20261212_base_0002_audit_logs`, `20261213_billing_0001_settlement_cost_unknown` to `20261213_billing_0012_ledger_currency_usd`, `20261213_payments_0001_payment_events` to `20261213_payments_0007_plan_order_subscriptions`, `20261213_security_0001_user_mfa`, `20261213_accounts_0001_email_codes` to `20261213_accounts_0006_moderation_hits`, `20261216_billing_0001_call_price_description`, `20261216_billing_0002_reconcile_failures`, `20261216_accounts_0001_announcement_pinned`, and `20261216_accounts_0002_moderation_hits_created_idx`.

Migrations only go forward. To roll back to an earlier version, also restore the pre-upgrade database dump (data written after the upgrade is lost), and decrypt the channel credentials first as described in section 8 of DEPLOYMENT.md.
