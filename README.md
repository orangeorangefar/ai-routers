# AI Routers

[中文](README.md) | [English](README.en-US.md)

**一个 API Key 接入多家大模型的商业化 AI API 网关。**

AI Routers 基于开源项目 AxonHub 二次开发（Go + React 19 + TypeScript）。它在一个 API Key 后面提供 OpenAI Chat / Responses / Realtime / Images / Videos、Anthropic Messages（Claude Code）、Codex CLI 和 Google Gemini 协议，并加上了商业计费、支付、套餐和中英双语对外门户。

---

## 核心能力

- **自适应路由**（来自 AxonHub）：按错误率、延迟（流式请求看首 token 延迟和输出速度，非流式请求看总耗时）、限流状态和权重给渠道打分，按模型熔断，失败时切换到其他渠道。
- **多协议兼容**：OpenAI SDK、Anthropic SDK、Claude Code、Codex CLI、Cursor、Gemini CLI 和 Realtime WebSocket 可以直接接入，无需改代码。
- **预扣式计费**：
  - 金额用整数微美元（`int64`，1 USD = 1,000,000 microUSD）记账，每次余额变动都在同一事务里写入流水。
  - 转发上游之前，按价格估算这次请求最多花多少钱并原子预扣（配置了 Redis 时用 Redis Lua，各副本共享；否则在进程内存中），同时限制每个用户的在途请求数。Redis、运行时设置或系统货币不可用时拒绝请求，不放行。
  - 预扣只是估算：单个请求的实际费用仍可能超过预扣，使余额变成负数；此后该用户的请求会被拒绝，并发出告警。
  - 覆盖所有调用上游的路由（`/v1/*`、`/anthropic/*`、`/gemini/*`、`/v1beta/*`、`/v1/realtime*`、`/codex/*`、`/admin/playground/chat`）；图片、音频、视频、审核和搜索端点按次计费。
  - 按天计期的套餐，有日额度和周期额度，可用 `allowed_models` 限定模型（支持 `deepseek-*` 这样的前缀通配），套餐额度不够时扣钱包余额。
- **国内外支付**：易支付（MD5）、支付宝（RSA2，电脑网站支付和手机网站支付）、微信支付 APIv3（Native 和 H5，验签并有 ±5 分钟防重放）、Stripe Checkout（HMAC-SHA256），以及需要登录、仅供开发联调的沙箱。回调核对签名、商户号或 AppID、币种和应付金额，幂等入账；回调丢失时后台主动查单补入账；支持全额、部分和线下登记的退款。
- **增长与运营**：
  - 中英双语门户 `/portal`：实时模型价格、费用计算器和 5 分钟接入示例。
  - 自助注册 `/sign-up`：按 IP 限流，注册模式分开放、仅邀请和关闭；自动创建个人项目和钱包；注册赠金默认关闭。兑换码批量发放，邀请返佣默认只返首单。
  - 仅系统 Owner 可用的商业运营后台 `/commercial`：按 `quota_timezone` 的日期统计毛利（收入为钱包实付的用量加套餐销售，对比已知上游成本，成本未知和估算的扣费单独列出）并可导出 CSV，管理钱包、套餐、订单和兑换码，修改品牌与支付设置。
  - 账户与合规功能已接入控制台和登录注册页面：注册邮箱验证码与 Cloudflare Turnstile（同时保护登录、注册、发码和找回密码）、TOTP 两步验证（含 OIDC 登录二次验证）、会话吊销、找回密码、按版本保存的法律文档（基础 Markdown，不含 GFM 表格插件）、站内公告（支持置顶）与备案信息、关键词审核、个人数据导出与注销、退款、按次价格和每日消费上限；退款目前仅支持管理员发起，不含用户自助申请，邮件与人机验证等外部凭证需自行配置。用法见 [运营指南](docs/commercial/COMMERCIAL_GUIDE.md)。

---

## 架构与上游隔离

商业计费、支付渠道、限流以及门户和后台代码集中在 `internal/commercial/`、`frontend/src/features/commercial/` 和 `deploy/commercial/`，对 AxonHub 代码的改动集中在少数接入点。见 [设计说明](docs/commercial/DESIGN_SPEC.md)、[上游同步手册](docs/commercial/UPSTREAM_SYNC.md) 和 [修改过的上游文件清单](docs/MODIFIED_UPSTREAM_FILES.md)。

---

## 快速启动

### 1. 构建单个二进制（SQLite，无外部依赖）

```bash
cd frontend && pnpm install --frozen-lockfile && pnpm vite build && cd ..
rm -rf internal/server/static/dist && mkdir -p internal/server/static/dist
cp -R frontend/dist/. internal/server/static/dist/
touch internal/server/static/dist/.gitkeep

GOTOOLCHAIN=auto go build -ldflags "-s -w" -tags=nomsgpack -o ai-routers ./cmd/axonhub
./ai-routers
```

首次启动要先创建 Owner，这一步需要初始化令牌：在启动日志里找 WARN 级别、带 `init_token` 字段的一行，或启动前设置 `AXONHUB_SERVER_INIT_TOKEN`。打开 **http://localhost:8090/initialization** 填写令牌与管理员信息即可（也可按 [部署指南第 3 节](docs/commercial/DEPLOYMENT.md#3-首次启动与-https) 用 curl 初始化）。之后访问 **http://localhost:8090/portal**（门户）或 **http://localhost:8090/sign-in**（控制台）。

### 2. 生产部署（PostgreSQL + Redis + Nginx + HTTPS）

```bash
cd deploy/commercial
cp .env.commercial.example .env && chmod 600 .env
cp config.commercial.example.yml config.commercial.yml
# 在 .env 中填写：POSTGRES_PASSWORD / REDIS_PASSWORD（openssl rand -hex 24）、
# AXONHUB_COMMERCIAL_SECRET_KEY（openssl rand -hex 32）、AXONHUB_SERVER_INIT_TOKEN、
# PUBLIC_URL 和 GATEWAY_TAG（Release 版本号）
docker compose -f docker-compose.prod.yml pull
./init-letsencrypt.sh api.example.com ops@example.com
docker compose -f docker-compose.prod.yml up -d
```

完整步骤见 [生产部署指南](docs/commercial/DEPLOYMENT.md)（HTTPS、主密钥、Redis、数据库、支付回调、告警、备份恢复、升级回滚），日常运营见 [运营指南](docs/commercial/COMMERCIAL_GUIDE.md)，从旧版本升级前先读 [升级说明](docs/commercial/UPGRADE_NOTES.md)。

### 3. 运行测试

```bash
GOTOOLCHAIN=auto go test -v -race ./internal/commercial/... ./internal/server/static/... ./conf/...
cd frontend && pnpm test:unit && pnpm test && pnpm exec tsc --noEmit -p tsconfig.app.json && pnpm exec tsc --noEmit -p tsconfig.node.json && pnpm lint && pnpm vite build
```

---

## 许可与署名

AI Routers 是 AxonHub（`looplj/axonhub`）的修改版本，沿用其许可证：

- `llm/` 以外的代码采用 **Apache License 2.0**（[LICENSE](LICENSE)）。再分发时必须保留 [NOTICE](NOTICE)：其中有上游署名和本仓库的修改范围，并指向修改过的上游文件清单 [docs/MODIFIED_UPSTREAM_FILES.md](docs/MODIFIED_UPSTREAM_FILES.md)。
- `llm/` 模块（协议转换和请求管道）采用 **GNU LGPL v3.0**（[llm/LICENSE](llm/LICENSE)）。LGPL v3 是在 GNU GPL v3 之上附加的许可，GPL v3 全文见 [llm/COPYING](llm/COPYING)。`llm/bedrock/` 含有 anthropic-sdk-go 的 MIT 许可代码（[llm/bedrock/NOTICE](llm/bedrock/NOTICE)），`frontend/` 含有 shadcn-admin 的 MIT 许可代码（[frontend/NOTICE](frontend/NOTICE)）。

网关二进制和 Docker 镜像静态链接了 `llm/`。分发它们（例如把二进制或镜像交给客户）的一方，按 LGPL 须：

1. 随附 LGPL v3 和 GNU GPL v3 文本以及上述声明（发布包和镜像带有 LICENSE、NOTICE、修改过的上游文件清单、llm/LICENSE、llm/COPYING 和 MIT 声明）；
2. 按 LGPL 提供 `llm/` 的完整对应源码，包括对它的修改；
3. 允许接收方用修改过的版本替换 `llm/`：Go 是静态链接，所以还要提供程序其余部分的源码或目标文件以及构建说明，使其能够重新链接。公开本仓库对应版本的源码（用 `go build ./cmd/axonhub` 构建）即可满足第 2、3 项。

仅以托管服务形式运营网关不属于分发。以上为摘要，不构成法律意见，以许可证原文为准。
