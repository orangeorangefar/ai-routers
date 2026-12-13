# Security Policy / 安全策略

[中文](#中文) · [English](#english)

## 中文

### 支持的版本

安全修复优先面向 `main` 分支和最新发布的版本。问题严重且补丁可以安全移植时，旧版本也可能获得修复。

### 报告漏洞

请不要在公开的 issue、讨论或 pull request 中报告安全漏洞。

请通过本仓库的 GitHub 私有漏洞报告（Security Advisories）提交：

https://github.com/orangeorangefar/ai-routers/security/advisories/new

如果该入口暂不可用，可以开一个公开 issue，只请求一个私下沟通的安全联系渠道。公开 issue 里不要包含漏洞细节、凭据、日志、令牌或 PoC。

上游 AxonHub 自身的问题（本仓库未改动的代码）请同时按 [looplj/axonhub 的安全策略](https://github.com/looplj/axonhub/security) 报告给上游。

### 报告内容

- 受影响的版本、提交或部署方式。
- 漏洞类型和受影响的组件。
- 复现步骤或最小 PoC。
- 预期影响以及需要的权限。
- 相关配置（去掉密钥）。
- 该问题是否已公开或已被利用。

### 范围

以下问题尤其值得报告：

- 认证或授权绕过，包括越权访问商业运营后台（`/commercial`）或其他用户、项目的数据。
- 余额与计费：透支、重复入账、负数或溢出金额、绕过在途预扣、套餐额度或模型白名单被绕过。
- 支付回调：伪造或重放通知、签名、商户号、金额或币种校验被绕过、订单被重复履约。
- 兑换码、邀请返佣、注册赠送被批量滥用或重复领取。
- 上游渠道密钥、支付密钥、OAuth 令牌或网关 API Key 的泄露或滥用，包括数据库中加密存储的密钥。
- SSRF 或不安全的出站请求。
- 请求追踪、提示词、响应、日志或用量数据泄露。
- 远程代码执行、SQL 注入、路径穿越或不安全的文件访问。
- 发布产物、容器镜像或依赖的供应链风险。

不在范围内：

- 需要物理接触用户机器的问题。
- 只影响不受支持版本或被大幅修改的部署的问题。
- 仅靠大流量、没有具体缺陷的拒绝服务。
- 非敏感的本地开发页面缺少安全响应头，除非能构成具体的利用。

### 协调披露

收到报告后，维护者会尽量：

- 在 7 天内确认收到。
- 信息充分时确认受影响的版本和严重程度。
- 在公开前准备并发布修复。
- 在报告者希望且合适时致谢。

公开细节前，请给维护者合理的修复时间。

### 安全港

善意的安全研究欢迎进行，前提是：

- 不访问、修改或删除不属于你的数据。
- 不造成服务中断，不进行垃圾信息、社会工程或物理攻击。
- 只做证明问题所需的最少测试，不使用真实支付。
- 确认漏洞后立即停止测试并报告。

遵守以上要求的研究，在负责任披露的范围内视为已获授权。

## English

### Supported Versions

Security fixes are prioritized for the `main` branch and the latest published release. Older releases may receive fixes when the issue is severe and the patch can be applied safely.

### Reporting a Vulnerability

Please do not report security vulnerabilities in public issues, discussions, or pull requests.

Use GitHub private vulnerability reporting (Security Advisories) for this repository:

https://github.com/orangeorangefar/ai-routers/security/advisories/new

If private vulnerability reporting is unavailable, open a public issue that only asks for a private security contact. Do not include exploit details, credentials, logs, tokens, or proof-of-concept payloads in the public issue.

For issues in upstream AxonHub code that this repository has not changed, please also report them upstream under the [looplj/axonhub security policy](https://github.com/looplj/axonhub/security).

### What to Include

- Affected version, commit, or deployment mode.
- Vulnerability type and affected component.
- Reproduction steps or a minimal proof of concept.
- Expected impact and any required privileges.
- Relevant configuration details, with secrets removed.
- Whether the issue is already public or known to be exploited.

### Scope

Reports are especially useful when they involve:

- Authentication or authorization bypass, including access to the commercial operations console (`/commercial`) or to other users' or projects' data.
- Balances and billing: overdrafts, double credits, negative or overflowing amounts, bypassing in-flight reservations, plan quotas, or model allowlists.
- Payment callbacks: forged or replayed notifications, bypassed signature, merchant, amount, or currency checks, or orders fulfilled twice.
- Abuse of redeem codes, referral rebates, or sign-up bonuses at scale or more than once.
- Exposure or misuse of provider API keys, payment credentials, OAuth tokens, or gateway API keys, including secrets stored encrypted in the database.
- Server-side request forgery or unsafe outbound requests.
- Leakage of request traces, prompts, responses, logs, or usage data.
- Remote code execution, SQL injection, path traversal, or unsafe file access.
- Supply-chain risks in release artifacts, container images, or dependencies.

Out of scope:

- Reports that require physical access to a user's machine.
- Vulnerabilities only affecting unsupported or heavily modified deployments.
- Denial-of-service reports based solely on high-volume traffic without a specific flaw.
- Missing security headers on non-sensitive local development pages, unless they enable a concrete exploit.

### Coordinated Disclosure

After receiving a report, maintainers will try to:

- Acknowledge receipt within 7 days.
- Confirm the affected versions and severity when enough information is available.
- Prepare and release a fix before public disclosure when feasible.
- Credit reporters when requested and appropriate.

Please give maintainers a reasonable opportunity to fix the issue before publishing details.

### Safe Harbor

Good-faith security research is welcome when it:

- Avoids accessing, modifying, or deleting data that does not belong to you.
- Avoids service disruption, spam, social engineering, and physical attacks.
- Uses only the minimum testing needed to demonstrate the issue, and no real payments.
- Stops testing and reports promptly after confirming a vulnerability.

Research that follows these guidelines will be treated as authorized for the purpose of responsible disclosure.
