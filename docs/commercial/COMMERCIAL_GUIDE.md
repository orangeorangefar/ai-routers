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

```bash
cd deploy/commercial
cp .env.commercial.example .env
cp config.commercial.example.yml config.commercial.yml
# 编辑 .env 与 config.commercial.yml，填入强密码与域名

docker compose -f docker-compose.prod.yml up -d --build
```

### 支付异步回调地址（Webhook URLs）
在各支付商户后台配置以下回调地址（将 `https://api.yourdomain.com` 替换为你的实际域名）：
- 易支付 (EasyPay)：`https://api.yourdomain.com/commercial/payments/webhook/easypay`
- 支付宝官方 (RSA2)：`https://api.yourdomain.com/commercial/payments/webhook/alipay`
- 微信支付官方 (APIv3)：`https://api.yourdomain.com/commercial/payments/webhook/wechat`
- Stripe Webhook：`https://api.yourdomain.com/commercial/payments/webhook/stripe`（订阅事件 `checkout.session.completed`）

### 运营安全检查清单
- 生产环境务必保持 `commercial.enable_sandbox_payment: false`，此时后台无法打开沙箱支付（见「四、设置优先级」）。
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
