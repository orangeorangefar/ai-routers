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
   - **混合计费模型**：优先扣除有效订阅套餐的每日/月度额度，超额部分自动平滑切至钱包余额，同时记录上游真实成本与零售收入用于毛利对账。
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
- 生产环境务必保持 `commercial.enable_sandbox_payment: false`。
- 在 **商业运营后台 → 品牌与支付配置** 中填写准确的 `public_web_base_url` 与 `public_api_base_url`。
- 建议开启大报文 S3 对象存储（AxonHub 原生 Data Storages），避免多模态大请求膨胀数据库。
- 面向国内公众提供商业化生成式 AI API 服务前，请按所在司法辖区要求完成上游授权、备案、实名与内容安全合规义务。
