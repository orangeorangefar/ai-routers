# 商业化自主品牌 AI 聚合 API 平台 — 部署与运营指南 / Operations Guide

本平台基于 **`looplj/axonhub`**（Apache-2.0 协议）二开，完整保留其高性能自适应延迟路由、三态熔断器、全协议互转、Prompt 防护与全链路追踪能力，并新增独立的商业化账务、并发防刷穿在途预扣、国内与国际支付、套餐订阅、兑换码、邀请返佣与中英双语对外门户。

---

## 一、核心功能一览

1. **自主白标与中英双语（zh-CN / en）**
   - 公开官网门户与实时模型价格/接入文档页：`/portal`（无需登录即可访问，自动拉取后台已启用模型并按零售倍率计算售价）。
   - 管理员可在 **商业运营后台 (`/commercial`) → 品牌与支付配置** 随时修改中英文品牌名、标语、LOGO、客服邮箱与对外 Base URL，全站实时生效。
2. **高并发零透支账务内核**
   - 全链路使用整数 **微美元（`int64`, `1 USD = 1,000,000 microUSD`）** 记账与不可篡改复式账本（`commercial_ledger_entries`）。
   - **Redis Lua 原子在途预扣**（生产配置 Redis 时自动启用；本地无 Redis 时自动降级单机内存原子锁）：防止高并发同时请求刷穿余额。
   - **混合计费模型**：套餐按天计期（如 30 天），优先扣除有效套餐的每日额度与周期总额度，超额部分自动切至钱包余额，同时记录上游成本用于毛利对账：收入按钱包实付的用量加套餐销售计，套餐额度支付的用量不重复计收入。
3. **国内 + 国际支付网关与增长运营**
   - 原生支持 **易支付（EasyPay）**、**支付宝官方（RSA2）**、**微信支付官方（APIv3 Native）**、**Stripe**，以及本地联调专用的 **沙箱支付（默认关闭）**。
   - 订单状态机严格幂等核销，重复 Webhook 回调绝不重复入账。
   - 自带自助注册（自动建个人工作空间、钱包、欢迎赠金与专属邀请码）、兑换码批量生成与防重复核销、邀请充值自动返佣。

---

## 二、本地开发与快速启动

```bash
# 1. 构建前端并同步到 Go 嵌入式静态目录
make build-frontend

# 2. 构建后端单二进制（使用 Go 1.27 工具链）
GOTOOLCHAIN=auto go build -ldflags "-s -w" -tags=nomsgpack -o ai-routers ./cmd/axonhub

# 3. 启动服务（默认 SQLite + 内存缓存，端口 8090）
./ai-routers
```

启动后访问：
- 首次初始化管理员：`http://localhost:8090/initialization`
- 对外双语门户、模型价格与文档：`http://localhost:8090/portal`
- 用户自助注册：`http://localhost:8090/sign-up`
- 用户钱包与计费中心：`http://localhost:8090/billing`
- 管理员商业运营后台（含毛利看板、支付配置、兑换码、套餐管理）：`http://localhost:8090/commercial`

---

## 三、生产环境部署（PostgreSQL + Redis + Nginx）

首次部署、密钥生成、初始化令牌、HTTPS 证书、备份与恢复、升级与回滚见 **[生产部署指南 DEPLOYMENT.md](DEPLOYMENT.md)**（中英双语）。

### 支付异步回调地址（Webhook URLs）
在各支付商户后台配置以下回调地址（将 `https://api.yourdomain.com` 替换为你的实际域名）：
- 易支付 (EasyPay)：`https://api.yourdomain.com/commercial/payments/webhook/easypay`
- 支付宝官方 (RSA2)：`https://api.yourdomain.com/commercial/payments/webhook/alipay`
- 微信支付官方 (APIv3)：`https://api.yourdomain.com/commercial/payments/webhook/wechat`
- Stripe Webhook：`https://api.yourdomain.com/commercial/payments/webhook/stripe`（订阅事件 `checkout.session.completed`）

### 运营安全检查清单
- 生产环境务必保持 `commercial.enable_sandbox_payment: false`，此时后台无法打开沙箱支付（见「四、设置优先级」）。
- `.env`（含 `AXONHUB_COMMERCIAL_SECRET_KEY`）与数据库转储一起异地保存，并定期做恢复演练（见 DEPLOYMENT.md 第 5 节）。
- 在 **商业运营后台 → 品牌与支付配置** 中填写准确的 `public_web_base_url` 与 `public_api_base_url`。
- 建议开启大报文 S3 对象存储（AxonHub 原生 Data Storages），避免多模态大请求膨胀数据库。
- 面向国内公众提供商业化生成式 AI API 服务前，请按所在司法辖区要求完成上游授权、备案、实名与内容安全合规义务。

---

## 四、设置优先级 / Settings Precedence

商业设置有两个来源：服务器配置（配置文件中的 `commercial.*` 或 `AXONHUB_COMMERCIAL_*` 环境变量，启动时读取），以及管理员在 **商业运营后台** 保存到数据库 `commercial_settings` 中的运行时设置。

1. 数据库中还没有保存过运行时设置时，使用服务器配置中的值作为默认值。
2. 后台保存过一次后，运行时设置整体以数据库为准，之后修改配置文件不会覆盖它们（品牌名为空时回落到配置值）。
3. **服务器配置锁定**：少数安全敏感的开关以服务器配置为上限，数据库中的值只在服务器允许时生效。目前只有沙箱支付：实际是否开启 = `commercial.enable_sandbox_payment` **且** 后台的沙箱支付开关。配置为 `false` 时，无论数据库如何设置，都不展示沙箱渠道、不能创建 `provider=sandbox` 的订单，`sandbox-pay` 接口也拒绝核销。
4. 管理端设置接口（`GET/PUT /admin/commercial/manage/settings`）对锁定字段返回生效值，并在 `locked_by_server` 中列出其路径（如 `["payment.sandbox_enabled"]`），后台应将其显示为只读。锁定期间保存设置会把提交的值写入数据库，但不会生效；放开服务器配置后，请在后台重新确认该开关。
5. `commercial.secret_key`（环境变量 `AXONHUB_COMMERCIAL_SECRET_KEY`）只能由服务器配置提供，后台不可查看或修改，`config preview` 也不会输出它。取值为 64 位 hex 或 32 字节的 base64，请用 `openssl rand -hex 32` 生成；其他字符串只做一次 SHA-256，短于 32 个字符时启动会告警。

Commercial settings come from two places: the server config (`commercial.*` in the config file or `AXONHUB_COMMERCIAL_*` environment variables, read at startup) and the runtime settings an administrator saves in the **Commercial Admin console**, stored in the `commercial_settings` table.

1. Until runtime settings are saved for the first time, the server config provides their defaults.
2. Once saved, the stored runtime settings win as a whole; later config edits do not override them (an empty brand name falls back to the config value).
3. **Server locks**: a few safety-critical switches are capped by the server config, so the stored value only takes effect when the server allows it. Today this covers sandbox payment, which is on only when `commercial.enable_sandbox_payment` **and** the console's sandbox switch are both on. With the config set to `false`, the sandbox channel is hidden, `provider=sandbox` orders are rejected, and the `sandbox-pay` endpoint refuses to settle orders, whatever the database says.
4. The admin settings endpoints (`GET/PUT /admin/commercial/manage/settings`) return the effective value of each locked field and list its path in `locked_by_server` (for example `["payment.sandbox_enabled"]`); the console should show these fields read-only. Saving settings while a field is locked stores the submitted value without applying it, so confirm the switch in the console again after the server config allows it.
5. `commercial.secret_key` (`AXONHUB_COMMERCIAL_SECRET_KEY`) comes only from the server config: the console cannot view or change it, and `config preview` omits it. Use 64 hex characters or the base64 of 32 bytes, generated with `openssl rand -hex 32`; any other string is hashed once with SHA-256, and one shorter than 32 characters logs a warning at startup.

---

## 五、两步验证与渠道密钥加密 / Two-Factor Authentication and Channel Credential Encryption

### 两步验证（TOTP）
- 登录用户可在 `/admin/commercial/mfa` 下开通 TOTP 两步验证（Google Authenticator、1Password 等均可）：开通时需输入当前密码，扫码后提交一次验证码才生效，并一次性返回 10 个恢复码。仅限 SSO 登录的账号不能开通。
- 开通后，密码登录 `POST /admin/auth/signin` 还需提交 `totp_code` 或 `recovery_code`。验证码错误与密码错误一样计入登录失败次数。OIDC 登录和 API Key 不受影响。
- 用户丢失验证器和恢复码时，由系统 Owner 调用 `DELETE /admin/commercial/manage/mfa/:userId` 为其重置，操作写入审计日志。
- 唯一的 Owner 自己丢失验证器时：临时设置 `commercial.enabled: false` 并重启（此时登录不校验两步验证），用密码登录后调用上面的重置接口，再改回 `true` 重启。也可以直接删除 `commercial_user_mfa` 表中该用户的行。
- 关闭商业模块时，登录不校验两步验证，两步验证接口返回 404。

### 渠道密钥加密
- 配置 `commercial.secret_key` 后，渠道的 API Key、OAuth 令牌、服务账号 JSON、管理 Key 和被禁用 Key 的记录会用 AES-256-GCM 加密后落库（`commercial.encrypt_channel_credentials`，默认 `true`）。读取时自动解密，后台、GraphQL 和网关转发的行为不变。
- 已有渠道在启动约 1 分钟后由后台任务分批加密，`updated_at` 保持不变；之后的每次写入都直接加密。
- 回滚：保留 `secret_key`，设置 `commercial.encrypt_channel_credentials: false` 后重启，约 1 分钟后已加密的渠道会被解回明文。确认日志中没有解密错误后，才能移除 `secret_key` 或降级到不含此功能的版本。保留密钥并关闭商业模块，同样会解回明文。
- 多副本部署：先以 `encrypt_channel_credentials: false` 把所有副本升级到新版本，再统一改为 `true`，以免旧版本副本读到密文。
- 更换密钥：先用旧密钥按上面的步骤解回明文，再换上新密钥并改回 `true`。丢失密钥后已加密的渠道无法解密，启动时会记录错误并发出 `channel_credentials` 告警，请妥善备份密钥。
- 不在加密范围内的：渠道设置中的代理密码、覆盖请求头等。系统的备份导出读到的是明文，与之前相同；直接导出数据库（如 `pg_dump`）得到的是密文。

### Two-factor authentication (TOTP)
- Signed-in users enroll in TOTP two-factor authentication under `/admin/commercial/mfa` (Google Authenticator, 1Password and similar apps work). Setup asks for the current password, MFA turns on only after one code from the app checks out, and the response returns 10 recovery codes once. Accounts that sign in with SSO only cannot enroll.
- With MFA on, password sign-in at `POST /admin/auth/signin` also needs `totp_code` or `recovery_code`. A wrong code counts as a failed sign-in, the same as a wrong password. OIDC sign-in and API keys are not affected.
- When a user loses both the authenticator and the recovery codes, the System Owner resets their MFA with `DELETE /admin/commercial/manage/mfa/:userId`; the reset is audited.
- If the only Owner loses their authenticator: set `commercial.enabled: false` and restart (sign-in then skips the second factor), sign in with the password, call the reset endpoint above, and set it back to `true`. Deleting the user's row from the `commercial_user_mfa` table also works.
- With the commercial module off, sign-in does not check the second factor and the MFA endpoints answer 404.

### Channel credential encryption
- Once `commercial.secret_key` is set, channel API keys, OAuth tokens, service-account JSON, management keys and disabled-key records are stored encrypted with AES-256-GCM (`commercial.encrypt_channel_credentials`, default `true`). Reads decrypt them, so the console, GraphQL and gateway forwarding behave as before.
- About a minute after startup a background job encrypts existing channels in batches, keeping their `updated_at`; every later write is encrypted directly.
- Rollback: keep `secret_key`, set `commercial.encrypt_channel_credentials: false` and restart; about a minute later the encrypted channels are decrypted back. Only after the logs show no decryption errors, remove `secret_key` or downgrade to a version without this feature. Turning the commercial module off while keeping the key also decrypts them back.
- Multiple replicas: upgrade every replica with `encrypt_channel_credentials: false` first, then switch all of them to `true`, so no old replica reads ciphertext.
- Changing the key: decrypt back with the old key as above, then set the new key and switch back to `true`. Channels encrypted with a lost key cannot be decrypted; startup logs an error and raises a `channel_credentials` alert, so keep a backup of the key.
- Not covered: proxy passwords, override headers and other channel settings. The built-in backup export reads plaintext, as before; a raw database dump (such as `pg_dump`) contains ciphertext.

---

## 六、商业层测试 / Commercial Tests

### 在 PostgreSQL 与 MySQL 上运行
- `go test ./internal/commercial/...` 默认使用内存 SQLite。设置 `AXONHUB_COMMERCIAL_TEST_PG_DSN`（如 `postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable`）或 `AXONHUB_COMMERCIAL_TEST_MYSQL_DSN`（如 `root:root@tcp(127.0.0.1:3306)/?parseTime=true&charset=utf8mb4`）后，同一批测试改在该数据库上运行。两个变量只设一个，都设置时使用 PostgreSQL。
- 每个测试新建一个以 `ct_` 开头的库，测试结束时删除，因此账号需要建库和删库权限。库名是固定的，开库前会先删除中断运行留下的同名库，所以一台数据库服务器同一时间只能跑一个测试进程。不要把测试指向存有真实数据的实例。
- 依赖 SQLite 的测试在其他数据库上会跳过，原因写在 `-v` 输出里。
- MySQL 的 `binlog_format` 不能是 `STATEMENT`（8.0 默认为 `ROW`）：订单入账和退款在 READ COMMITTED 隔离级别下执行，InnoDB 在 STATEMENT 格式下会拒绝这类写入。生产环境同样如此。
- CI 的「Commercial tests (PostgreSQL, MySQL)」任务在 `postgres:16` 和 `mysql:8.0` 上各跑一遍。MySQL 这一步暂不阻塞合并。

### Running on PostgreSQL and MySQL
- `go test ./internal/commercial/...` uses in-memory SQLite by default. Set `AXONHUB_COMMERCIAL_TEST_PG_DSN` (for example `postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable`) or `AXONHUB_COMMERCIAL_TEST_MYSQL_DSN` (for example `root:root@tcp(127.0.0.1:3306)/?parseTime=true&charset=utf8mb4`) to run the same tests on that database. Set only one of them; with both set, PostgreSQL is used.
- Each test creates its own database, named `ct_…`, and drops it when it ends, so the account must be able to create and drop databases. The names are fixed, and a database left behind by an interrupted run is dropped first, so run only one test process against a database server at a time. Never point the tests at a server that holds real data.
- Tests that depend on SQLite are skipped on the other databases, with the reason in the `-v` output.
- MySQL's `binlog_format` must not be `STATEMENT` (8.0 defaults to `ROW`): order settlement and refunds run at READ COMMITTED, and InnoDB refuses their writes with a STATEMENT-format binlog. The same holds in production.
- The CI job "Commercial tests (PostgreSQL, MySQL)" runs them on `postgres:16` and `mysql:8.0`. The MySQL step does not block merges yet.
