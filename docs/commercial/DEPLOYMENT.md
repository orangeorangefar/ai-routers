# 生产部署指南 / Production Deployment Guide

[中文](#中文) · [English](#english)

## 中文

本文对应 `deploy/commercial/` 下的单机 Docker Compose 部署：nginx（HTTPS）→ 网关 → PostgreSQL 16 + Redis 7，外加证书续期（certbot）和数据库备份（backup）两个服务。只有 nginx 对外开放 80/443，PostgreSQL 和 Redis 只在 compose 内部网络可达。

### 1. 准备

- 一台装有 Docker Engine 和 Compose v2（`docker compose`）的 Linux 服务器，建议 2 核 4 GB 内存以上。
- 一个域名，A/AAAA 记录指向这台服务器；防火墙放行 80 和 443。
- 一个接收 Let's Encrypt 通知的邮箱。
- 网关镜像发布在 `ghcr.io/orangeorangefar/ai-routers`，标签与 GitHub Release 的版本号一致（如 `v1.2.3`）。如果该镜像包不是公开的，先用有 `read:packages` 权限的令牌执行 `docker login ghcr.io`。
- 用与镜像相同版本的部署文件：

```bash
git clone https://github.com/orangeorangefar/ai-routers.git
cd ai-routers && git checkout v1.2.3   # 换成要部署的版本
cd deploy/commercial
```

### 2. 配置与密钥

```bash
cp .env.commercial.example .env
cp config.commercial.example.yml config.commercial.yml
chmod 600 .env
```

在 `.env` 中填写（值请只用 hex：`.env` 会解析 `$`，并把 ` #` 之后当作注释）：

| 变量 | 必填 | 生成方式 | 说明 |
| --- | --- | --- | --- |
| `POSTGRES_PASSWORD` | 是 | `openssl rand -hex 24` | 只在数据卷第一次初始化时生效；之后要改密码，需在数据库里 `ALTER USER` 并同步修改 `.env` |
| `REDIS_PASSWORD` | 是 | `openssl rand -hex 24` | |
| `AXONHUB_COMMERCIAL_SECRET_KEY` | 是 | `openssl rand -hex 32` | 加密数据库中的支付、告警等密钥。务必和数据库备份一起保存；丢失或更换后旧密文无法解密，需要在后台重新填写这些密钥 |
| `AXONHUB_SERVER_INIT_TOKEN` | 建议 | `openssl rand -hex 24` | 首次初始化（创建所有者账户）时要提交的令牌。不设置时网关会生成随机令牌并打印在启动日志里（`docker compose -f docker-compose.prod.yml logs gateway`）；多副本部署必须设置，否则每个副本的令牌都不同 |
| `GATEWAY_TAG` | 是 | Release 版本号 | 要运行的网关版本，升级和回滚都只改这一项 |
| `PUBLIC_URL` | 是 | | 对外地址，如 `https://api.example.com` |

`config.commercial.yml` 会以只读方式挂载为 `/app/config.yml`，文件不存在时 compose 拒绝启动。compose 文件里设置的 `AXONHUB_*` 环境变量（数据库、Redis、密钥等）优先于该文件。品牌、客服邮箱、支付等商业设置在服务器配置与后台运行时设置之间的优先级，见 [运营指南第四节「设置优先级」](COMMERCIAL_GUIDE.md#四设置优先级--settings-precedence)。指标默认关闭，开启前先按文件中的注释配置 OTLP exporter，否则网关启动即退出。

### 3. 首次启动与 HTTPS

```bash
docker compose -f docker-compose.prod.yml pull
./init-letsencrypt.sh api.example.com ops@example.com   # 可追加更多域名；STAGING=1 先用测试 CA 演练
docker compose -f docker-compose.prod.yml up -d          # 启动其余服务（certbot、backup）
docker compose -f docker-compose.prod.yml ps             # 全部应为 healthy
```

`init-letsencrypt.sh` 只需运行一次：它先用临时自签证书启动 nginx（连同网关、数据库），再通过 80 端口的 webroot 申请正式证书并重载 nginx。申请失败时脚本会恢复临时证书并退出，检查 DNS 和 80 端口后重跑即可。之后 certbot 服务每 12 小时检查续期，nginx 每 6 小时重载一次以加载新证书。证书统一存放在 `certbot/conf/live/ai-routers/`。

然后打开 `https://<域名>/initialization`，用初始化令牌创建所有者账户，再到商业运营后台（`/commercial`）配置品牌、对外地址和支付渠道，并在各支付商户后台填写回调地址（见运营指南第三节）。

### 4. HTTPS、HSTS 与安全响应头

- 80 端口只响应证书校验（`/.well-known/acme-challenge/`）和健康检查，其余请求 301 跳转到 HTTPS。
- HSTS 初始 `max-age=300`（5 分钟），证书和续期稳定运行后，在 `nginx.conf` 中逐步提高：`86400`（1 天）→ `604800`（1 周）→ `2592000`（30 天）→ `31536000`（1 年）。只有所有子域名都支持 HTTPS 时才加 `includeSubDomains`。浏览器会记住见过的最长有效期，调低对已缓存的客户端无效。
- CSP 允许：Google Fonts（字体自托管前的临时放行）、`index.html` 里唯一的内联 onload（按哈希放行）、shiki 的 WebAssembly、任意 https 图片和媒体（品牌 LOGO、模型图标、请求追踪中的媒体）、同源 iframe（插件页面），以及提交到 `*.alipay.com` / `*.alipaydev.com` 的支付宝表单。Stripe 和易支付是页面跳转，不受 CSP 限制。后端自带 CSP 的页面（插件 UI、桌面登录页）保留自己的策略。改动前端外部资源时同步修改 `nginx.conf` 中的 `$ar_csp`，并在浏览器控制台确认没有 CSP 报错。
- 另有 `X-Content-Type-Options: nosniff`、`X-Frame-Options: SAMEORIGIN`、`Referrer-Policy: strict-origin-when-cross-origin` 和 `frame-ancestors 'self'`。
- 前面再加 CDN 或云负载均衡时，按 `nginx.conf` 注释配置 `set_real_ip_from`，否则限流会把所有用户算成 CDN 的几个 IP。

### 5. 备份与恢复

backup 服务每 `BACKUP_INTERVAL_HOURS`（默认 24）小时用 `pg_dump` 生成一份 custom 格式转储，写入宿主机的 `BACKUP_DIR`（默认 `./backups`），保留最新 `BACKUP_KEEP`（默认 14）份。文件只有 root 可读，因为其中有用户数据和密码哈希。超过间隔 2 小时仍没有新转储时，该服务显示为 unhealthy。

- 立即备份（如升级前）：`docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now`
- 把 `backups/` 定期同步到另一台机器或对象存储；`.env`（含 `AXONHUB_COMMERCIAL_SECRET_KEY`）和 `config.commercial.yml` 单独备份。Redis 中只有在途预扣和限流计数，不需要备份。
- 定期在测试环境做一次恢复演练。

恢复会用转储整体替换数据库：

```bash
docker compose -f docker-compose.prod.yml stop gateway backup
docker compose -f docker-compose.prod.yml run --rm --no-deps --entrypoint sh backup -c \
  'dropdb --force "$PGDATABASE" && createdb "$PGDATABASE" && pg_restore --no-owner --single-transaction -d "$PGDATABASE" /backups/<文件名>.dump'
docker compose -f docker-compose.prod.yml up -d
```

`pg_restore` 在单个事务中执行，失败时数据库保持为空库，修正问题后重跑即可。

### 6. 升级与回滚

升级：

```bash
docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now   # 升级前备份
git fetch --tags && git checkout v1.2.4      # 部署文件与新版本保持一致
# 把 .env 中的 GATEWAY_TAG 改为 v1.2.4
docker compose -f docker-compose.prod.yml pull
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

对 `nginx.conf` 的本地修改（如调高 HSTS）会挡住 `git checkout`，先 `git stash`，切换后再 `git stash pop`。`nginx.conf`、`backup.sh` 是单文件挂载，更新后要用 `docker compose -f docker-compose.prod.yml up -d --force-recreate nginx backup` 重建容器，只 reload 可能仍读到旧文件。

回滚：把 `GATEWAY_TAG` 改回旧版本（必要时 `git checkout` 回旧标签），再执行同样的 `pull` 和 `up -d`。网关启动时会自动迁移数据库结构，旧版本会删除它不认识的列和索引，新版本写入这些列的数据随之丢失；如果新版本已经改过数据库结构，应同时按第 5 节恢复升级前的转储（升级之后产生的数据会丢失，回滚前先评估）。

不使用镜像仓库时，可以在服务器上从源码构建：在 `.env` 中设置 `GATEWAY_IMAGE=ai-routers-gateway` 和 `GATEWAY_TAG=<版本或提交>`，执行 `docker compose -f docker-compose.prod.yml build gateway` 后再 `up -d`（此时跳过 `pull`）。之前构建的镜像仍保留在本地（`docker image ls ai-routers-gateway`），回滚时改回旧标签即可。

### 7. 日志、健康检查与排障

- 日志：`docker compose -f docker-compose.prod.yml logs -f --tail=200 gateway`。每个服务的日志按 10 MB × 5 个文件轮转。
- 健康状态：`docker compose -f docker-compose.prod.yml ps`。certbot 为 unhealthy 表示证书 7 天内到期（续期一直失败）；backup 为 unhealthy 表示没有新的转储。
- 内存上限：网关 `GATEWAY_MEM_LIMIT`（默认 2g）、PostgreSQL `POSTGRES_MEM_LIMIT`（默认 1g），Redis 512 MB（数据上限 384 MB，写满后写入报错而不是淘汰数据）。
- 网关反复重启：查看其日志。常见原因是缺少 `config.commercial.yml`、开启了指标却没配 exporter、修改过 `POSTGRES_PASSWORD` 但数据库里的密码没变。
- 证书申请失败：检查 DNS 是否已生效、80 端口能否从公网访问；Let's Encrypt 有频率限制，调试时用 `STAGING=1`。
- 页面空白或资源加载失败：打开浏览器控制台查看 CSP 报错，按第 4 节调整。

## English

This guide covers the single-host Docker Compose deployment in `deploy/commercial/`: nginx (HTTPS) → gateway → PostgreSQL 16 + Redis 7, plus a certbot service for renewals and a backup service for database dumps. Only nginx publishes ports (80/443); PostgreSQL and Redis are reachable on the compose network only.

### 1. Prerequisites

- A Linux server with Docker Engine and Compose v2 (`docker compose`); 2 vCPUs and 4 GB of RAM or more is recommended.
- A domain whose A/AAAA record points at the server, with ports 80 and 443 open.
- An email address for Let's Encrypt notices.
- Gateway images are published at `ghcr.io/orangeorangefar/ai-routers`, tagged with the GitHub Release version (for example `v1.2.3`). If the package is not public, run `docker login ghcr.io` with a token that has `read:packages` first.
- Use the deployment files from the same version as the image:

```bash
git clone https://github.com/orangeorangefar/ai-routers.git
cd ai-routers && git checkout v1.2.3   # the version you deploy
cd deploy/commercial
```

### 2. Configuration and secrets

```bash
cp .env.commercial.example .env
cp config.commercial.example.yml config.commercial.yml
chmod 600 .env
```

Fill in `.env` (use hex values only: `.env` interpolates `$` and treats ` #` as the start of a comment):

| Variable | Required | Generate with | Notes |
| --- | --- | --- | --- |
| `POSTGRES_PASSWORD` | yes | `openssl rand -hex 24` | Applied only when the data volume is first initialized; to change it later, `ALTER USER` in the database and update `.env` |
| `REDIS_PASSWORD` | yes | `openssl rand -hex 24` | |
| `AXONHUB_COMMERCIAL_SECRET_KEY` | yes | `openssl rand -hex 32` | Encrypts payment, alert and other secrets stored in the database. Keep it with the database backups: if it is lost or changed, the stored secrets cannot be decrypted and must be entered again in the console |
| `AXONHUB_SERVER_INIT_TOKEN` | recommended | `openssl rand -hex 24` | Token required for the first-run initialization (owner account creation). When unset, the gateway generates a random token and prints it in its startup log (`docker compose -f docker-compose.prod.yml logs gateway`); multi-replica deployments must set it, or every replica has a different token |
| `GATEWAY_TAG` | yes | Release version | Gateway version to run; upgrades and rollbacks only change this value |
| `PUBLIC_URL` | yes | | Public address, for example `https://api.example.com` |

`config.commercial.yml` is mounted read-only as `/app/config.yml`, and compose refuses to start without it. The `AXONHUB_*` variables set in the compose file (database, Redis, secret key and so on) take precedence over the file. For how commercial settings such as brand, support email and payment channels resolve between the server config and the runtime settings saved in the console, see [section 4 "Settings Precedence" of the operations guide](COMMERCIAL_GUIDE.md#四设置优先级--settings-precedence). Metrics are off by default; configure an OTLP exporter as described in the file before enabling them, or the gateway exits at startup.

### 3. First start and HTTPS

```bash
docker compose -f docker-compose.prod.yml pull
./init-letsencrypt.sh api.example.com ops@example.com   # more domains may follow; STAGING=1 rehearses against the staging CA
docker compose -f docker-compose.prod.yml up -d          # starts the remaining services (certbot, backup)
docker compose -f docker-compose.prod.yml ps             # everything should be healthy
```

Run `init-letsencrypt.sh` once. It starts nginx (with the gateway and databases) on a temporary self-signed certificate, obtains the real certificate through the webroot served on port 80, and reloads nginx. If issuance fails it restores the temporary certificate and exits; fix DNS or port 80 and run it again. From then on the certbot service checks for renewal every 12 hours and nginx reloads every 6 hours to pick up new certificates. Certificates live in `certbot/conf/live/ai-routers/`.

Then open `https://<domain>/initialization`, create the owner account with the initialization token, configure the brand, public URLs and payment channels in the Commercial Admin console (`/commercial`), and register the callback URLs with each payment provider (section 3 of the operations guide).

### 4. HTTPS, HSTS and security headers

- Port 80 only answers certificate challenges (`/.well-known/acme-challenge/`) and the health check; everything else gets a 301 to HTTPS.
- HSTS starts at `max-age=300` (5 minutes). Once certificates and renewals have run reliably, raise it in `nginx.conf` step by step: `86400` (1 day) → `604800` (1 week) → `2592000` (30 days) → `31536000` (1 year). Add `includeSubDomains` only when every subdomain serves HTTPS. Browsers keep the longest max-age they have seen, so lowering it later does not help clients that cached it.
- The CSP allows Google Fonts (temporarily, until the fonts are self-hosted), the single inline onload handler in `index.html` (by hash), shiki's WebAssembly, any https image or media (brand logo, model icons, media in request traces), same-origin iframes (plugin pages) and the Alipay form post to `*.alipay.com` / `*.alipaydev.com`. Stripe and EasyPay checkouts are page navigations, which CSP does not restrict. Pages that set their own CSP (plugin UI, desktop sign-in) keep it. When the frontend starts loading another external resource, update `$ar_csp` in `nginx.conf` and check the browser console for CSP errors.
- Also sent: `X-Content-Type-Options: nosniff`, `X-Frame-Options: SAMEORIGIN`, `Referrer-Policy: strict-origin-when-cross-origin` and `frame-ancestors 'self'`.
- If a CDN or cloud load balancer sits in front, configure `set_real_ip_from` as described in `nginx.conf`, or rate limits treat all users as the CDN's few addresses.

### 5. Backup and restore

The backup service writes a custom-format `pg_dump` every `BACKUP_INTERVAL_HOURS` (default 24) to `BACKUP_DIR` on the host (default `./backups`) and keeps the newest `BACKUP_KEEP` (default 14). The files are readable by root only, since they contain user data and password hashes. The service turns unhealthy when no dump is newer than the interval plus 2 hours.

- Dump now (for example before an upgrade): `docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now`
- Copy `backups/` to another machine or object storage regularly, and back up `.env` (with `AXONHUB_COMMERCIAL_SECRET_KEY`) and `config.commercial.yml` separately. Redis holds only in-flight reservations and rate-limit counters and needs no backup.
- Rehearse a restore in a test environment from time to time.

A restore replaces the whole database with the dump:

```bash
docker compose -f docker-compose.prod.yml stop gateway backup
docker compose -f docker-compose.prod.yml run --rm --no-deps --entrypoint sh backup -c \
  'dropdb --force "$PGDATABASE" && createdb "$PGDATABASE" && pg_restore --no-owner --single-transaction -d "$PGDATABASE" /backups/<file>.dump'
docker compose -f docker-compose.prod.yml up -d
```

`pg_restore` runs in a single transaction, so a failure leaves an empty database; fix the cause and run it again.

### 6. Upgrade and rollback

Upgrade:

```bash
docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now   # dump before upgrading
git fetch --tags && git checkout v1.2.4      # keep the deployment files in step with the new version
# set GATEWAY_TAG=v1.2.4 in .env
docker compose -f docker-compose.prod.yml pull
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

Local edits to `nginx.conf` (such as a raised HSTS max-age) block `git checkout`: `git stash` them first and `git stash pop` afterwards. `nginx.conf` and `backup.sh` are single-file mounts. After they change, recreate the containers with `docker compose -f docker-compose.prod.yml up -d --force-recreate nginx backup`; a reload alone may still read the old file.

Rollback: set `GATEWAY_TAG` back to the previous version (and `git checkout` the previous tag if the deployment files changed), then run the same `pull` and `up -d`. The gateway migrates the database schema at startup, and an older version drops the columns and indexes it does not know, together with the data the newer version wrote to them. If the newer version changed the schema, also restore the pre-upgrade dump as in section 5 (data written after the upgrade is lost, so weigh that first).

Without a registry, build from source on the server: set `GATEWAY_IMAGE=ai-routers-gateway` and `GATEWAY_TAG=<version or commit>` in `.env`, then run `docker compose -f docker-compose.prod.yml build gateway` followed by `up -d` (skip `pull` in this mode). Earlier builds stay in the local image store (`docker image ls ai-routers-gateway`), so a rollback is again just the previous tag.

### 7. Logs, health and troubleshooting

- Logs: `docker compose -f docker-compose.prod.yml logs -f --tail=200 gateway`. Every service rotates its logs at 10 MB × 5 files.
- Health: `docker compose -f docker-compose.prod.yml ps`. An unhealthy certbot means the certificate expires within 7 days (renewal keeps failing); an unhealthy backup means there is no recent dump.
- Memory limits: gateway `GATEWAY_MEM_LIMIT` (default 2g), PostgreSQL `POSTGRES_MEM_LIMIT` (default 1g), Redis 512 MB (384 MB of data; when full, writes fail instead of evicting keys).
- Gateway keeps restarting: read its log. Usual causes are a missing `config.commercial.yml`, metrics enabled without an exporter, or a changed `POSTGRES_PASSWORD` that the database never received.
- Certificate issuance fails: check that DNS has propagated and port 80 is reachable from the internet; Let's Encrypt rate-limits, so debug with `STAGING=1`.
- Blank page or missing assets: look for CSP errors in the browser console and adjust as in section 4.
