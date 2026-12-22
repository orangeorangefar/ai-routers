# 生产部署指南 / Production Deployment Guide

[中文](#中文) · [English](#english)

## 中文

本文对应 `deploy/commercial/` 下的单机 Docker Compose 部署：nginx（HTTPS）→ 网关 → PostgreSQL 16 + Redis 7，外加证书续期（certbot）和数据库备份（backup）两个服务。只有 nginx 对外开放 80/443，PostgreSQL 和 Redis 只在 compose 内部网络可达。第 8 节起的主密钥、Redis、数据库、计费、支付和告警说明同样适用于多副本或自建部署。从旧版本升级前，先读 [升级说明 UPGRADE_NOTES.md](UPGRADE_NOTES.md)。

### 1. 准备

- 一台装有 Docker Engine 和 Compose v2（`docker compose`）的 Linux 服务器，建议 2 核 4 GB 内存以上。
- 一个域名，A/AAAA 记录指向这台服务器；防火墙放行 80 和 443。服务器有公网 IPv6 地址时，先看第 4 节关于 IPv6 客户端地址的说明。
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
| `AXONHUB_COMMERCIAL_SECRET_KEY` | 是 | `openssl rand -hex 32` | 主密钥，加密数据库里的支付密钥、告警密钥、SMTP 密码、Turnstile 密钥和渠道凭证。离线备份，所有副本必须相同；丢失或更换的后果和处理见第 8 节 |
| `AXONHUB_SERVER_INIT_TOKEN` | 建议 | `openssl rand -hex 24` | 首次初始化（创建 Owner 账号）时要提交的令牌，用法见第 3 节。不设置时，网关在系统尚未初始化时启动会随机生成一个，打印在 WARN 日志的 `init_token` 字段里，每次重启都会变；多副本部署必须设置同一个值 |
| `GATEWAY_TAG` | 是 | Release 版本号 | 要运行的网关版本，升级和回滚都只改这一项 |
| `PUBLIC_URL` | 是 | | 对外地址，如 `https://api.example.com` |

`config.commercial.yml` 会以只读方式挂载为 `/app/config.yml`，文件不存在时 compose 拒绝启动。示例文件列出了所有服务器配置项及中文说明。compose 文件里设置的 `AXONHUB_*` 环境变量（数据库、缓存与 Redis、品牌名、对外地址、主密钥等）优先于该文件；`.env` 也会传给网关，可以在里面写其他 `AXONHUB_*` 变量（变量名为 `AXONHUB_` 加大写的配置路径、点换成下划线，列表写成 JSON 数组）。品牌、客服邮箱、支付等商业设置在服务器配置与后台运行时设置之间的优先级，见 [运营指南第四节「设置优先级」](COMMERCIAL_GUIDE.md#四设置优先级--settings-precedence)。指标默认关闭，开启前先按文件中的注释配置 OTLP exporter，否则网关启动即退出。

服务器安全配置（`server.*`）：

| 配置 | 默认 | 说明 |
| --- | --- | --- |
| `server.trusted_proxies`（`AXONHUB_SERVER_TRUSTED_PROXIES`） | `[]` | 允许提供 `X-Forwarded-For` / `X-Real-IP` 的代理网段；为空时不信任这两个请求头，直接用 TCP 对端地址。compose 部署里网关前面是 nginx，示例配置填了 `127.0.0.1` 和三个私网段。这个值决定按 IP 的登录、注册、验证码限流，以及微信 H5 支付上报的用户 IP：留空时所有用户都算成 nginx 的地址，填得过宽则客户端能伪造自己的 IP。CDN 或负载均衡的地址不要加在这里，在 nginx 里用 `set_real_ip_from` 还原（第 4 节） |
| `server.outbound_allow_private_networks`（`AXONHUB_SERVER_OUTBOUND_ALLOW_PRIVATE_NETWORKS`） | `true` | 管理员配置的出站地址（渠道 Base URL、拉取模型列表、额度查询、通知 webhook）能否访问回环和内网地址。云元数据和链路本地地址始终拒绝，被拦的请求报 `outbound destination is blocked`。上游都在公网时建议设为 `false`。商业告警 webhook 不受这一项影响 |
| `server.graphql_introspection`（`AXONHUB_SERVER_GRAPHQL_INTROSPECTION`） | `false` | GraphQL 内省（`__schema`、`__type`）。管理端前端不需要，只在用 GraphQL Playground 浏览 schema 时临时打开 |
| `server.init_token`（`AXONHUB_SERVER_INIT_TOKEN`） | 空 | 初始化令牌，见第 3 节。建议用环境变量设置；`config preview` 不会输出它 |

### 3. 首次启动与 HTTPS

```bash
docker compose -f docker-compose.prod.yml pull
./init-letsencrypt.sh api.example.com ops@example.com   # 可追加更多域名；STAGING=1 先用测试 CA 演练
docker compose -f docker-compose.prod.yml up -d          # 启动其余服务（certbot、backup）
docker compose -f docker-compose.prod.yml ps             # 全部应为 healthy
```

`init-letsencrypt.sh` 只需运行一次：它先用临时自签证书启动 nginx（连同网关、数据库），再通过 80 端口的 webroot 申请正式证书并重载 nginx。申请失败时脚本会恢复临时证书并退出，检查 DNS 和 80 端口后重跑即可。之后 certbot 服务每 12 小时检查续期，nginx 每 6 小时重载一次以加载新证书。证书统一存放在 `certbot/conf/live/ai-routers/`。

接下来初始化系统（创建 Owner 账号），需要初始化令牌：

- 设置了 `AXONHUB_SERVER_INIT_TOKEN` 时，令牌就是这个值。
- 没设置时，在网关日志里找：`docker compose -f docker-compose.prod.yml logs gateway | grep init_token`。这条 WARN 日志的内容是 `system is not initialized: POST /admin/system/initialize requires this init token in the X-Init-Token header; set server.init_token (AXONHUB_SERVER_INIT_TOKEN) to choose it, with one value for every replica`，令牌在 `init_token` 字段。随机令牌只在当前进程有效，网关重启后会换一个。

打开 `https://<域名>/initialization`，在「初始化令牌」一栏填入令牌，页面会把它放在 `X-Init-Token` 请求头里提交。初始化页还没有这一栏的版本会收到 403 `Invalid init token`，这时直接调用接口（执行后清掉 shell 历史里的密码）：

```bash
curl -sS https://api.example.com/admin/system/initialize \
  -H 'Content-Type: application/json' \
  -H "X-Init-Token: $INIT_TOKEN" \
  -d '{"ownerEmail":"owner@example.com","ownerPassword":"<至少 6 位>","ownerFirstName":"Ada","ownerLastName":"Admin","brandName":"AI Routers"}'
```

返回 `{"success":true,...}` 表示成功；400 `System is already initialized` 表示已经初始化过；403 `Invalid init token` 表示令牌缺失或不对，网关会记一条带 `client_ip` 的 WARN 日志。本机发起的请求同样要带令牌。令牌也可以放在请求体的 `init_token` 字段，两处都有时以请求头为准。

然后到商业运营后台（`/commercial`）配置品牌、对外地址和支付渠道，按第 12 节在各支付商户后台填写回调地址，上线前逐项核对第 14 节。

### 4. HTTPS、HSTS、CSP 与 nginx 限流

- 80 端口只响应证书校验（`/.well-known/acme-challenge/`）和健康检查，其余请求 301 跳转到 HTTPS。
- HSTS 初始 `max-age=300`（5 分钟），证书和续期稳定运行后，在 `nginx.conf` 中逐步提高：`86400`（1 天）→ `604800`（1 周）→ `2592000`（30 天）→ `31536000`（1 年）。只有所有子域名都支持 HTTPS 时才加 `includeSubDomains`。浏览器会记住见过的最长有效期，调低对已缓存的客户端无效。
- CSP 允许：自托管字体（`Geist` 与 `Geist Mono` woff2，同源 `font-src 'self' data:`）、shiki 的 WebAssembly、任意 https 图片和媒体（品牌 LOGO、模型图标、请求追踪中的媒体）、同源 iframe（插件页面）、Cloudflare Turnstile（`https://challenges.cloudflare.com` 的脚本、iframe 和请求），以及支付宝表单。支付指令里只有支付宝（电脑网站支付和手机网站支付）是自动提交的表单：目标是 `payment.alipay_gateway_url`（默认 `https://openapi.alipay.com/gateway.do`），之后在 `*.alipay.com` 内跳转，沙箱在 `*.alipaydev.com`，`form-action` 只放行这两个域；把 `alipay_gateway_url` 改到其他域名时要同步加进去。Stripe Checkout、微信 H5 收银台和易支付是页面跳转，微信 Native 是页面内渲染的二维码，都不受 CSP 限制。后端自带 CSP 的页面（插件 UI、桌面登录页）保留自己的策略。改动前端外部资源时同步修改 `nginx.conf` 中的 `$ar_csp`，并在浏览器控制台确认没有 CSP 报错。
- 另有 `X-Content-Type-Options: nosniff`、`X-Frame-Options: SAMEORIGIN`、`Referrer-Policy: strict-origin-when-cross-origin` 和 `frame-ancestors 'self'`。
- nginx 按客户端 IP 限流，超出返回 429；网关在应用层另有限流（登录：同一邮箱 15 分钟内失败 5 次或同一 IP 失败 20 次锁 15 分钟，30 天内登录成功过的 IP（IPv6 按 /64）对该邮箱另计 5 次，不受别处失败的影响；注册：每 IP 每小时 `register_rate_limit_per_hour` 次；验证码：同一邮箱 60 秒 1 次、每小时 5 次，同一 IP 每小时 20 次；按 IP 计数时 IPv6 都按 /64 计）。

  | 路径 | 每 IP 速率 | 突发 |
  | --- | --- | --- |
  | `/commercial/auth/register`、`/auth/invitations/<令牌>/register` | 3 次/分钟 | 5 |
  | `/admin/auth/signin`、`/admin/auth/refresh`、`/oauth/oidc/exchange` | 15 次/分钟 | 15 |
  | `/admin/graphql`、`/openapi/v1/graphql`、`/admin/plugins/<插件>/graphql` | 120 次/分钟 | 120 |
  | `/commercial/public/email-code`、`/commercial/auth/reset-password` | 两者合计 6 次/分钟 | 5 |
  | `/admin/commercial/orders`、`/admin/commercial/redeem`、`/admin/commercial/orders/<订单号>/cancel`、`POST /admin/commercial/plans/<id>/subscribe`（只计 POST） | 20 次/分钟 | 10 |
  | `/commercial/payments/webhook/<渠道>` | 10 次/秒 | 50 |

- `/health` 返回版本、构建信息和运行时长。nginx 只对本机和私网地址（`127.0.0.1`、`::1`、`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`）开放，公网访问返回 403。compose 的健康检查在网关容器内直接访问 `http://127.0.0.1:8090/health`，不经过 nginx。外部监控要用 `/health` 时，把监控的地址加进 `nginx.conf` 的 `allow`。
- nginx 只把自己看到的客户端地址作为 `X-Forwarded-For` 传给网关，不转发客户端自带的这个请求头。前面再加 CDN 或云负载均衡时，按 `nginx.conf` 注释配置 `set_real_ip_from`，否则限流会把所有用户算成 CDN 的几个 IP。
- 服务器有公网 IPv6 地址而 compose 网络只有 IPv4 时，Docker 通常经 userland-proxy 转发 IPv6 连接，容器看到的源地址是网桥网关地址（如 `172.18.0.1`）：这些客户端共用一份限流额度，也会通过 `/health` 的私网放行。可以给 compose 网络启用 IPv6，或只在 IPv4 上发布端口（`"0.0.0.0:443:443"`）。

### 5. 备份与恢复

backup 服务每 `BACKUP_INTERVAL_HOURS`（默认 24）小时用 `pg_dump` 生成一份 custom 格式转储，写入宿主机的 `BACKUP_DIR`（默认 `./backups`），保留最新 `BACKUP_KEEP`（默认 14）份。文件只有 root 可读，因为其中有用户数据和密码哈希。超过间隔 2 小时仍没有新转储时，该服务显示为 unhealthy。

- 立即备份（如升级前）：`docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now`
- 把 `backups/` 定期同步到另一台机器或对象存储。`.env`（含 `AXONHUB_COMMERCIAL_SECRET_KEY`）和 `config.commercial.yml` 单独离线备份，不要和转储放在一起：恢复数据库时必须用同一个主密钥，否则其中加密的设置和渠道凭证无法解密（第 8 节）。Redis 中只有在途预扣和限流计数，不需要备份。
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

升级前先读 [UPGRADE_NOTES.md](UPGRADE_NOTES.md) 里的默认值和行为变化。PostgreSQL 上商业表很大时，先按第 10 节预建索引。

```bash
docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now   # 升级前备份
git fetch --tags && git checkout v1.2.4      # 部署文件与新版本保持一致
# 把 .env 中的 GATEWAY_TAG 改为 v1.2.4
docker compose -f docker-compose.prod.yml pull
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

对 `nginx.conf` 的本地修改（如调高 HSTS）会挡住 `git checkout`，先 `git stash`，切换后再 `git stash pop`。`nginx.conf`、`backup.sh` 是单文件挂载，更新后要用 `docker compose -f docker-compose.prod.yml up -d --force-recreate nginx backup` 重建容器，只 reload 可能仍读到旧文件。

多副本滚动升级时，新旧版本会同时运行一段时间：按第 8 节先关闭渠道凭证加密，并且在所有副本升级完之前不要在后台保存设置。

回滚：把 `GATEWAY_TAG` 改回旧版本（必要时 `git checkout` 回旧标签），再执行同样的 `pull` 和 `up -d`。网关启动时会自动迁移数据库结构，旧版本会删除它不认识的列和索引，新版本写入这些列的数据随之丢失；如果新版本已经改过数据库结构，应同时按第 5 节恢复升级前的转储（升级之后产生的数据会丢失，回滚前先评估）。回滚到不支持渠道凭证加密的版本之前，先按第 8 节把渠道凭证解回明文。

不使用镜像仓库时，可以在服务器上从源码构建：在 `.env` 中设置 `GATEWAY_IMAGE=ai-routers-gateway` 和 `GATEWAY_TAG=<版本或提交>`，执行 `docker compose -f docker-compose.prod.yml build gateway` 后再 `up -d`（此时跳过 `pull`；中国大陆网络可传入 `--build-arg GOPROXY=https://goproxy.cn,direct` 与 `--build-arg npm_config_registry=https://registry.npmmirror.com` 加速依赖拉取）。之前构建的镜像仍保留在本地（`docker image ls ai-routers-gateway`），回滚时改回旧标签即可。

### 7. 日志、健康检查与排障

- 日志：`docker compose -f docker-compose.prod.yml logs -f --tail=200 gateway`。每个服务的日志按 10 MB × 5 个文件轮转。所有运营告警也会以 `commercial alert` 写进网关日志（第 13 节）。
- 健康状态：`docker compose -f docker-compose.prod.yml ps`。certbot 为 unhealthy 表示证书 7 天内到期（续期一直失败）；backup 为 unhealthy 表示没有新的转储。
- 内存上限：网关 `GATEWAY_MEM_LIMIT`（默认 2g）、PostgreSQL `POSTGRES_MEM_LIMIT`（默认 1g），Redis 512 MB（数据上限 384 MB，写满后写入报错而不是淘汰数据，见第 9 节）。
- 网关反复重启：查看其日志。常见原因是缺少 `config.commercial.yml`、开启了指标却没配 exporter、修改过 `POSTGRES_PASSWORD` 但数据库里的密码没变、Redis 连不上。
- 找不到初始化令牌：`docker compose -f docker-compose.prod.yml logs gateway | grep init_token`；系统已经初始化时不会再打印。
- 所有计费请求返回 503：看告警和日志，依次检查主密钥（`settings_decrypt_failed`，第 8 节）、Redis（`billing_unavailable`，第 9 节）、系统货币（`billing_currency_unsupported`，第 11 节）。
- 请求返回 403 `model_not_priced`：该模型没有价格，见第 11 节。
- 用户已付款但订单没入账：见第 12 节，以及告警 `payment_callback_rejected`、`payment_settle_failed`。
- 证书申请失败：检查 DNS 是否已生效、80 端口能否从公网访问；Let's Encrypt 有频率限制，调试时用 `STAGING=1`。
- 页面空白或资源加载失败：打开浏览器控制台查看 CSP 报错，按第 4 节调整。

### 8. 主密钥与加密

主密钥是 `commercial.secret_key`，只用环境变量 `AXONHUB_COMMERCIAL_SECRET_KEY` 提供（compose 缺少它时拒绝启动），后台看不到也改不了，`config preview` 不会输出它。

- 生成：`openssl rand -hex 32`（64 位 hex），也接受 32 字节的 base64。其他字符串只做一次不加盐的 SHA-256，短于 32 个字符时启动告警；不要用口令。
- 保管：离线备份（如密码管理器或离线介质），不要和数据库转储放在同一处，转储加上密钥就等于明文。所有副本必须用同一个值。
- 加密范围：
  - 运行时设置里的密钥字段：`payment.easypay_key`、`payment.alipay_private_key`、`payment.alipay_public_key`、`payment.wechat_apiv3_key`、`payment.wechat_private_key`、`payment.wechat_platform_pub`、`payment.wechat_public_key`、`payment.stripe_secret_key`、`payment.stripe_webhook_secret`、`payment.nowpayments_api_key`、`payment.nowpayments_ipn_secret`、`alert_webhook_url`、`alert_webhook_secret`、`smtp_password`、`turnstile_secret_key`。在后台保存设置时加密，库里以 `enc:v1:` 开头；此外配置了 `commercial.secret_key` 后，网关启动时会通过 `backfillSettingsSecretsHook` 自动把存量明文密钥字段回填加密，无需等人工重新保存。
  - 用户 TOTP 两步验证密钥：`commercial_user_mfa.secret_enc`（同样以 `enc:v1:` 开头；恢复码只存单向哈希）。
  - 渠道凭证（API Key、OAuth 令牌、服务账号 JSON 等），由 `commercial.encrypt_channel_credentials` 控制，见下文。代理密码、覆盖请求头等渠道设置不在加密范围内。
- 主密钥不对或丢失时：
  - 运行时设置读不出来：设置接口返回 500，所有计费请求返回 503，并告警 `settings_decrypt_failed`。
  - 已加密的渠道凭证解不开：每次读到这些渠道都记一条 ERROR 日志 `channel credentials do not decrypt with commercial.secret_key`（带 `channel_id`）；启动约 1 分钟后的同步任务还会告警 `channel_credentials`（payload 是解不开的渠道数）。
  - 处理：先设法找回原来的密钥（旧的 `.env` 备份、其他副本的环境变量）。找不回时换上新密钥，清空设置里所有 `enc:v1:` 开头的值，等 10 秒（设置缓存）或重启网关，再在后台重新填写这些密钥；解不开的渠道在「渠道」页重新填写凭证；已开启 TOTP 的用户因 `commercial_user_mfa.secret_enc` 无法解密，由 Owner 调用 `DELETE /admin/commercial/manage/mfa/:userId` 或直接删除 `commercial_user_mfa` 中对应行后重新绑定。

    ```sql
    -- PostgreSQL
    UPDATE commercial_settings SET setting_value = regexp_replace(setting_value, '"enc:v1:[^"]*"', '""', 'g')
    WHERE setting_key = 'runtime_settings_v1';
    -- MySQL 8
    UPDATE commercial_settings SET setting_value = REGEXP_REPLACE(setting_value, '"enc:v1:[^"]*"', '""')
    WHERE setting_key = 'runtime_settings_v1';
    ```

- 更换主密钥：
  1. 设置 `encrypt_channel_credentials: false` 并重启，约 1 分钟后已加密的渠道凭证被解回明文，确认日志里没有解密错误。
  2. 准备好设置里各个密钥的原值（从支付商户后台、SMTP 服务商、Cloudflare 等处重新获取），因为它们不会被自动重新加密。
  3. 换上新密钥，用上面的 SQL 清空 `enc:v1:` 值（并通知已开启 TOTP 的用户重新绑定，用 `DELETE /admin/commercial/manage/mfa/:userId` 或删除 `commercial_user_mfa` 对应行重置），改回 `encrypt_channel_credentials: true`，重启。
  4. 在后台重新填写设置里的密钥并保存。
- 渠道凭证加密（`commercial.encrypt_channel_credentials`，默认 `true`）：
  - 配置了主密钥才生效。启动约 1 分钟后，后台任务把存量渠道分批加密，`updated_at` 保持不变；之后的写入直接加密。读取时自动解密，后台、GraphQL 和网关转发的行为不变。
  - 多副本升级：先在所有副本上设为 `false` 完成升级，再统一改为 `true` 并重启。旧版本不认识密文，会把它当成 API Key 发给上游。
  - 回滚：保留主密钥，设为 `false` 并重启，约 1 分钟后已加密的凭证被解回明文；确认日志里没有解密错误后，才能降级到不支持加密的版本或移除主密钥。保留主密钥并关闭商业模块（`commercial.enabled: false`）同样会解回明文。
  - 系统自带的备份导出读到的是明文；`pg_dump` 等数据库转储里是密文。
- 运行时设置的密钥从这一版开始加密保存。配置了 `commercial.secret_key` 时，新版本副本启动会自动通过 `backfillSettingsSecretsHook` 将存量明文密钥加密写回数据库；因此多副本滚动升级期间，若旧版本副本尚不支持 `enc:v1:` 密文，旧副本会把密文当成密钥导致支付签名和回调验签失败。请先停机切换或在所有副本均升级到支持解密的版本前不要提前注入 `commercial.secret_key`。

### 9. 缓存与 Redis

- `cache.mode` 取 `memory`（程序默认，只在本进程内）、`redis` 或 `two-level`（本地内存 + Redis，compose 的设置）。商业计费的在途预扣、每用户并发上限、RPM，以及注册、验证码等限流计数都放在 Redis；`memory` 模式下这些只在单个进程内有效。多副本部署必须用 `redis` 或 `two-level`，并让所有副本连同一个 Redis。
- Redis 是计费的硬依赖，出错时一律拒绝而不是放行：
  - 网关启动时是否因连不上 Redis 退出取决于 `cache.mode`（设为 `redis` / `two-level` 时缓存层初始化要求连通）或 `commercial.require_redis: true`（默认 `false`；`commercial.enabled: true` 且为 `true` 时，未配置或连不上 Redis 都会直接报错退出）。
  - 运行中 Redis 出错或写满：计费请求返回 503（`error.type` 为 `billing_unavailable`）并告警 `billing_unavailable`；RPM 限流出错同样返回 503（告警 `rate_limiter_unavailable`，key 为 `rpm`）；注册返回 503（key 为 `register`）；发送验证码返回 503 `rate_limiter_unavailable`。
  - 日志出现 `commercial Redis backend unavailable, falling back to in-memory backend` 时，这个进程的预扣和限流退回到进程内存：单副本还能工作，多副本时各副本看不到彼此的预扣。修复 Redis 后重启网关。
- 淘汰策略必须是 `noeviction`（Redis 默认值；compose 里的 redis 服务只设置了 `maxmemory 384mb`，没有改策略）。`allkeys-lru` 等策略会在内存写满时悄悄删掉预扣和限流计数，等于放开限制。
- 监控：

  ```bash
  docker compose -f docker-compose.prod.yml exec redis redis-cli info memory | grep -E '^(used_memory_human|maxmemory_human|maxmemory_policy):'
  docker compose -f docker-compose.prod.yml exec redis redis-cli info errorstats
  ```

  `used_memory` 超过 `maxmemory` 的 80% 时扩容或排查；`errorstat_OOM` 在增长说明已有写入被拒。同时订阅告警 `billing_unavailable` 和 `rate_limiter_unavailable`（第 13 节）。
- Redis 开启了 AOF。即使数据丢失，影响的也只是在途预扣和限流计数，余额和账本都在数据库里。

### 10. 数据库

#### PostgreSQL：大表上的新索引

本版本的迁移会在已有的商业表上新建以下索引。迁移在事务里执行普通的 `CREATE INDEX`，建索引期间这张表的写入会被阻塞。表很大（例如上百万行）时，升级前先用 `CONCURRENTLY` 建好同名索引，迁移发现同名索引已存在就会跳过：

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_settlements_request ON commercial_usage_settlements (request_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_settlements_user_created ON commercial_usage_settlements (user_id, created_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_ledger_type_created ON commercial_ledger_entries (entry_type, created_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_rebates_invitee ON commercial_rebates (invitee_user_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_moderation_hits_created ON commercial_moderation_hits (created_at);
```

- 每条语句单独执行（`CONCURRENTLY` 不能放在事务里），并在网关使用的 schema 下执行（通常是 `public`）。compose 部署可用 `docker compose -f docker-compose.prod.yml exec postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB"'` 进入。
- `CONCURRENTLY` 中途失败会留下无效索引，而迁移只按名称判断，会把它当成已存在。执行完先检查，有结果时用 `DROP INDEX CONCURRENTLY <索引名>;` 删掉后重建：

  ```sql
  SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
  WHERE NOT i.indisvalid AND c.relname LIKE 'idx_commercial_%';
  ```

- 本版本新建的表（按次价格、扣费记录、支付事件、退款等）上的索引随建表一起创建，不需要预建。

#### MySQL

- MySQL 8.0 及以上。TiDB 需使用悲观事务模式（默认）。
- `binlog_format=ROW`（MySQL 8 默认）或 `MIXED`。订单入账和退款的事务使用 READ COMMITTED 隔离级别，`STATEMENT` 格式下这些事务会因写 binlog 失败而全部报错（回调入账会告警 `payment_settle_failed`）。
- `explicit_defaults_for_timestamp=ON`（MySQL 8 默认）。关闭时，表中第一个没有显式默认值的 `TIMESTAMP` 列会被自动加上 `DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP`，行一更新这个时间（如同意条款的时间、审核记录的时间）就被改写。
- 库和连接都用 `utf8mb4`：`CREATE DATABASE airouters CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;`，DSN 如 `airouters:<密码>@tcp(mysql:3306)/airouters?charset=utf8mb4&parseTime=true`。
- 默认排序规则不区分大小写，所以按次价格的模型名在 MySQL 上不区分大小写匹配（PostgreSQL 和 SQLite 区分）。
- MySQL 的 `TIMESTAMP` 最大到 2038-01-19，公告的起止时间也只能在这个范围内。

### 11. 计费配置

#### 服务器配置（`commercial.*`）

| 配置 | 默认 | 说明 |
| --- | --- | --- |
| `settlement_grace` | `2m` | 请求结束后等待上游回报真实用量的时间。超时仍没有用量时按预扣时的估算扣费（账变备注 `Estimated charge ...`），真实用量之后到达时按差额调整 |
| `reconcile_interval` | `5m` | 对账任务的运行间隔。对账任务补结算请求路径上漏掉的用量 |
| `reconcile_batch` | `500` | 对账每批处理的用量条数，每轮最多 10 批 |
| `reconcile_window` | `48h` | 对账只回看这个时间窗口内的用量 |
| `inflight_ttl` | `5m`（生产示例 `15m`） | 预扣在 Redis 里的存活时间，请求进行中后台每 `ttl/2` 自动续期，进程崩溃时未释放的预扣到期自动归还；WebSocket/Realtime 至少 30 分钟 |
| `register_rate_limit_per_hour` | `5` | 每个 IP 每小时最多注册几次 |
| `require_redis` | `false`（生产示例 `true`） | 为 `true` 时若未配置 Redis 或启动时无法连通 Redis 则直接报错退出，防止多副本静默回退到进程内存 |
| `migration_timeout` | `30m` | 启动时商业表迁移的总时限（不含其他启动步骤）。超时的迁移回滚，下次启动重跑；大表升级前按表的大小调高，并放宽编排平台的启动探针 |

小于等于 0 的值按默认值处理；`commercial.enabled: false` 时对账任务不启动。多副本时对账任务靠数据库租约保证同一时刻只有一个副本在跑。

#### 运行时设置

以下字段均可在商业运营后台「设置」页编辑，也可由 Owner 调用 `PUT /admin/commercial/manage/settings` 修改（接口整体替换运行时设置，要带回所有字段，密钥字段原样带回读出的 `***` 即保留原值；`$OWNER_TOKEN` 的获取方法见下文「上线前为所有模型定价」）：

```bash
curl -sS https://api.example.com/admin/commercial/manage/settings -H "Authorization: Bearer $OWNER_TOKEN" \
  | jq '.max_inflight_per_user = 4' \
  | curl -sS -X PUT https://api.example.com/admin/commercial/manage/settings \
      -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' --data-binary @-
```

每个副本最多 10 秒后读到新值。

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `default_max_output_tokens` | `0`（按 4096 估算） | 请求没写输出上限时，预扣假设的输出 token 数，最多按 1048576 计 |
| `max_inflight_per_user` | `0`（即 8） | 每个用户同时在途的计费请求数，超出返回 429 `too_many_inflight`；不能关闭 |
| `allow_unpriced_models` | `false` | 为 `true` 时放行有路由没定价的模型，按 `fallback_per_1k_micro_usd` 收费并告警 `unpriced_usage`；按次端点不受影响 |
| `min_reserve_micro_usd` | `10000`（$0.01） | 每个请求至少预扣的金额；实际预扣取它与按价格估算的最高费用中的较大者 |
| `max_charge_per_call_micro` | `null`（$50） | 单次调用费用上限（微美元，`0` 表示不限）；准入超出返回 400 `max_charge_per_call_exceeded`，结算超出触发 `charge_exceeded_cap` 告警 |
| `quota_timezone` | `""`（Asia/Shanghai） | 每日额度、每日消费上限和报表按哪个时区划分日期，必须是 IANA 时区名，不能是 `Local` |
| `default_daily_spend_cap_micro` | `0`（不限） | 每个用户每天最多被扣多少；Owner 可以用 `/admin/commercial/manage/wallets/<用户 ID>/daily-spend-cap` 单独设置 |
| `default_rpm_per_user` | `0`（不限） | 每个用户每分钟的计费请求数，超出返回 429 `rate_limit_exceeded` |
| `enforce_for_owners` | `false` | 是否对系统 Owner 计费和限流 |
| `new_account_days`、`new_account_max_topup_micro` | `null`（7 天、$200） | 注册不满 N 天的账号单笔付款上限；`0` 关闭 |
| `rebate_first_order_only`、`rebate_max_per_invitee_micro`、`rebate_fixed_cap_micro` | `null`（true）、`0`、`0` | 返佣只给被邀请人的第一笔已付订单；每个被邀请人的累计上限、固定返佣的单笔上限（`0` 不限） |

账户和站点相关的设置（SMTP、邮箱验证、Turnstile、注册模式、客服与备案信息、关键词审核）见 [运营指南](COMMERCIAL_GUIDE.md)。

#### 系统货币

钱包一律按美元记账。渠道价格按「系统设置 → 通用」里的系统货币录入，模型库价格是美元。计费只支持 USD 和 CNY（CNY 按 `cny_per_usd` 换算成美元）：系统货币是其他值，或是 CNY 而 `cny_per_usd` 不是正数时，所有计费请求返回 503 `billing_currency_unsupported` 并告警。`commercial.default_currency` 只决定门户和钱包显示用的货币。

#### 上线前为所有模型定价

- 按 token 计费的模型：每条路由都要有价格（渠道里的模型价格，没有时用模型库价）。没有价格的模型默认返回 403 `model_not_priced` 并告警。上线前打开 `https://<域名>/commercial/public/pricing`，确认对外模型都是 `"priced": true`。
- 按次计费的端点：请求路径以 `/images/generations`、`/images/edits`、`/videos`、`/contents/generations/tasks`、`/audio/speech`、`/audio/transcriptions`、`/audio/translations`、`/moderations`、`/alpha/search` 结尾（带 `/codex` 等前缀也算）。这些端点只认按次价格，模型没有启用的按次价格时一律返回 403 `model_not_priced`，`allow_unpriced_models` 打开也一样。图片端点按请求的张数 `n` 计费，其他端点每个请求计一次，只在上游返回 2xx 时扣费。上线前由 Owner 为每个开放的模型配置价格（单位微美元，不乘零售倍率；模型名按 API Key 映射后的名称精确匹配）：

  ```bash
  curl -sS https://api.example.com/admin/commercial/manage/call-prices \
    -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' \
    -d '{"model":"dall-e-3","price_micro":40000,"enabled":true}'
  ```

  `$OWNER_TOKEN` 是 Owner 登录 `POST /admin/auth/signin`（请求体 `{"email":"...","password":"..."}`，开启了 MFA 时再加 `totp_code`，配置了 Turnstile 时再加 `turnstile_token`）返回的 `token`。
- 套餐：首次启动时写入的示例套餐默认未启用，定价后再启用。

### 12. 支付回调与渠道开通

- 回调地址是 `https://<域名>/commercial/payments/webhook/<渠道>`，渠道为 `easypay`、`alipay`、`wechat`、`stripe`、`nowpayments`。下单时网关按 `public_web_base_url` → `server.public_url` → 当前请求的 `Host` 顺序拼出回调地址和付款后的返回页 `/billing?order=<订单号>`，所以它必须是公网可访问的 HTTPS 地址，并且 `server.trusted_proxies` 要正确。开始收款前一定要配置它：两者都为空时下单的人改个 Host 头，就能让自己订单的返回页指向别的网站。公开品牌信息（`/commercial/public/brand`）的 API 地址只取 `public_api_base_url` 或 `public_web_base_url`，都没配置时为空，页面改用浏览器当前的地址。
- 回调必须能从公网通过 HTTPS 访问到网关：不要被防火墙、WAF、CDN 的人机校验或额外的认证拦住。nginx 对这条路径只做每 IP 10 次/秒的限流（第 4 节）。
- 订单在下单 30 分钟后过期。下单后 2 小时内，网关会按 1、2、5、10 分钟递增、之后每 30 分钟一次的间隔主动查单（已过期、已取消的订单也查），查到已付就入账并告警 `payment_callback_missed`。Owner 也可以用 `POST /admin/commercial/manage/orders/<订单号>/sync` 立即查单。
- 保存渠道配置后，用 `POST /admin/commercial/manage/payment-channels/<渠道>/test` 检查凭证。它只能证明查单用到的凭证可用；支付宝公钥、微信 APIv3 密钥和平台公钥、Stripe 的 `whsec_` 只在回调验签时用到，要靠一笔真实的小额付款验证。
- 每个渠道在后台有各自的开关（`payment.easypay_enabled`、`payment.alipay_enabled`、`payment.wechat_enabled`、`payment.stripe_enabled`、`payment.nowpayments_enabled`）。人民币渠道（支付宝、微信支付、易支付）按 `cny_per_usd` 把订单金额换算成人民币收款；Stripe 和 NOWPayments 按美元标价收款。

支付宝：

- 在支付宝开放平台创建应用并签约「电脑网站支付」。要在手机浏览器里拉起支付宝，还要签约「手机网站支付」，并在后台打开 `payment.alipay_wap_enabled`；不打开时手机浏览器也走电脑网站支付。
- 接口加签方式选「公钥」模式（RSA2），不支持「公钥证书」模式。`alipay_private_key` 填应用私钥，`alipay_public_key` 填支付宝公钥（不是应用公钥）。
- `alipay_gateway_url` 默认 `https://openapi.alipay.com/gateway.do`；用沙箱应用时填开放平台沙箱页面给出的网关地址（在 `*.alipaydev.com` 下，CSP 已放行）。

微信支付（APIv3）：

- 商户号开通「Native 支付」（PC 扫码）。要在手机浏览器里拉起微信支付，还要开通「H5 支付」，在商户平台把站点域名配置为 H5 支付域名，并在后台打开 `payment.wechat_h5_enabled`；不打开时手机浏览器也显示 Native 二维码。微信内置浏览器里不能用 H5 支付，始终显示 Native 二维码（长按识别）。
- `wechat_app_id` 是与商户号绑定的 AppID，`wechat_mch_id` 是商户号，`wechat_serial_no` 是商户 API 证书序列号（十六进制，不带分隔符），`wechat_private_key` 是商户 API 私钥（`apiclient_key.pem`），`wechat_apiv3_key` 是 32 个字符的 APIv3 密钥。
- 回调验签：使用「微信支付公钥」的商户填 `wechat_public_key_id`（`PUB_KEY_ID_` 开头）和 `wechat_public_key`；使用平台证书的商户由网关用 APIv3 密钥自动下载证书，`wechat_platform_pub` 可选。
- H5 下单要上报用户 IP，`server.trusted_proxies` 错了时上报的是代理地址。退款结果通知发到同一个回调地址；退到银行卡时可能要等一段时间才完成。

易支付：

- 填 `easypay_base_url`、`easypay_pid`、`easypay_key`，按需打开 `easypay_alipay`、`easypay_wechat`。
- `easypay_base_url` 必须是 `https://`（本地测试用回环地址除外）：查单和退款接口的答复没有签名，只能靠 TLS 防篡改，保存设置时非 https 地址会被直接拒绝。
- 易支付协议没有关单接口：已取消的订单在易支付侧超时之前仍可能被付款，迟到的付款照常入账。退款接口因部署而异，不支持时返回 502 `refund_not_supported`：先在易支付后台退款，再用新的退款单号加 `offline: true` 登记。

Stripe：

- `stripe_secret_key` 以 `sk_live_` 或 `rk_live_` 开头（测试用 `sk_test_`、`rk_test_`），`stripe_webhook_secret` 以 `whsec_` 开头。
- 在 Stripe 后台为 `https://<域名>/commercial/payments/webhook/stripe` 添加 Webhook 端点，订阅以下 8 个事件：`checkout.session.completed`、`checkout.session.async_payment_succeeded`、`checkout.session.async_payment_failed`、`checkout.session.expired`、`charge.refunded`、`charge.dispute.created`、`charge.dispute.updated`、`charge.dispute.closed`。

NOWPayments（加密货币）：

- 在 NOWPayments 商户后台 **Store Settings** 生成 `API Key`（填到 `nowpayments_api_key`）和 `IPN Secret Key`（填到 `nowpayments_ipn_secret`），并在后台启用收款币种（如 `USDTTRC20`、`USDCSOL`、`BTC`、`ETH` 等）。
- 回调地址为 `https://<域名>/commercial/payments/webhook/nowpayments`（下单时会自动通过 `ipn_callback_url` 下发，也可在 NOWPayments 后台填作默认 IPN URL）；验签使用规范化 JSON 排序后的 HMAC-SHA512（`x-nowpayments-sig`），仅在 `payment_status=finished` 且美元金额一致时入账，`partially_paid` / `waiting` / `confirming` 不会自动入账。
- `nowpayments_base_url` 留空使用生产地址 `https://api.nowpayments.io`，联调沙箱时可填 `https://api-sandbox.nowpayments.io`（必须为 `https://`，本地测试回环地址除外）。渠道测试会调用 `GET /v1/merchant/coins` 验证 API Key。加密货币订单不支持自动退款，如需退款请在线下/钱包侧退回后再在后台以 `offline: true` 登记。

### 13. 告警

所有告警都以 WARN 级别写进网关日志（消息为 `commercial alert`，带 `kind`、`key`、`payload`）。在运行时设置里填写 `alert_webhook_url` 后，还会 POST 到该地址：

- 请求体：`{"kind":"...","key":"...","payload":{...},"at":"<UTC 时间>"}`。
- 设置了 `alert_webhook_secret` 时带请求头 `X-AIRouters-Signature`，值为请求体的 HMAC-SHA256（hex，密钥为 `alert_webhook_secret`）。
- 超时 5 秒，失败重试 2 次。同一 `kind` 加 `key` 在每个进程里 10 分钟只推送一次，多副本时每个副本各推一次。
- 钉钉、企业微信、飞书、Slack 等机器人要求自己的消息格式，需要一个中转服务转换上面的 JSON。

| kind | key | 含义 |
| --- | --- | --- |
| `settlement_failed` | `resolve_user`、`settings_unavailable`、`request_model`、`system_currency_unavailable`、`settle_usage`、`estimate`、`estimate_charge`、`per_call_charge`、`reconcile` | 用量扣费失败。对账任务会在 `reconcile_window` 内重试；同一条用量连续失败 3 次后跳过它，一轮里跳过的合成一条 `reconcile` 告警（payload 的 `usage_log_ids` 列出全部 ID），这时按 payload 里的错误人工处理。系统货币或汇率配置错误不计次数，配置修好后自动补扣 |
| `billing_unavailable` | `reservation_store` | Redis 预扣失败，计费请求返回 503（第 9 节） |
| `rate_limiter_unavailable` | `rpm`、`register` | 限流计数不可用，对应请求返回 503 |
| `billing_currency_unsupported` | `system_currency` | 系统货币不是 USD 或 CNY，或 `cny_per_usd` 无效，计费请求返回 503（第 11 节） |
| `model_not_priced` | 模型名 | 有请求用了没有价格的模型，已返回 403 |
| `unpriced_usage` | 模型 ID | `allow_unpriced_models` 打开时，一次用量按兜底价扣了费 |
| `wallet_negative` | `balance_below_zero` | 结算后余额变成负数（单个请求的费用超过了预扣），该用户之后的请求会被拒绝 |
| `charge_exceeded_cap` | 模型名 | 单次调用结算金额超过 `max_charge_per_call_micro` 上限（默认 $50），已记账并告警排查 |
| `settings_decrypt_failed` | `runtime_settings` | 运行时设置里的密钥解不开，主密钥不对或丢失（第 8 节） |
| `channel_credentials` | `undecryptable`、`sync_failed` | `undecryptable`：有渠道凭证解不开，payload 是渠道数，渠道 ID 见 ERROR 日志（第 8 节）。`sync_failed`：启动后把存量凭证改成当前加密模式的同步出错，payload 带错误；同步会按 1 分钟起、翻倍、最长 1 小时的间隔重跑，直到成功 |
| `payment_callback_rejected` | 渠道名 | 支付回调没通过验签或无法解析，已拒绝（每个渠道每分钟最多记 60 条）。任何人都能请求回调地址，偶发可以忽略；持续出现时检查验签用的支付宝公钥、微信 APIv3 密钥和公钥、Stripe `whsec_` |
| `payment_settle_failed` | 渠道名 | 渠道说已付，但订单找不到、与订单不符（金额、币种、渠道）、订单状态已不能入账，或入账出错；订单没有入账，需要人工核对，必要时退款 |
| `payment_callback_missed` | 渠道名 | 查单发现订单已付，但没收到有效回调，已补入账。检查回调地址和网络 |
| `payment_query_failed` | 渠道名 | 主动查单失败 |
| `payment_refund_failed` | 渠道名 | 退款请求没有得到答复（结果未知，仍为处理中）、渠道拒绝或关闭了退款（已整笔撤销），或渠道报告退款异常 |
| `payment_refund_conflict` | 渠道名 | 渠道对一笔已有结果的退款给出了相反的答复，需要 Owner 处理 |
| `payment_refund_unmatched` | 渠道名 | 渠道通知的退款在本站找不到，或 Stripe 的累计退款多于本站记账；不会自动扣款 |
| `payment_dispute` | 渠道名 | Stripe 争议（拒付），不会自动扣款 |
| `payment_for_closed_account` | 订单号 | 已注销账号的订单付款到账，已照常入账到该账号的钱包，需要 Owner 退款 |
| `captcha_unavailable` | `turnstile` | 连不上 Cloudflare Turnstile 的校验接口，相关请求返回 503 |
| `email_delivery_failed` | `lookup_user`、`store_code`、`smtp` | 验证码邮件没发出去，可用 `POST /admin/commercial/manage/smtp/test` 排查 |
| `legal_acceptance_failed` | `register` | 注册成功，但记录条款同意版本失败 |
| `moderation_hit` | `block`、`log` | 关键词审核命中，记录见 `GET /admin/commercial/manage/moderation/hits` |
| `session_revocations_stale` | `reload` | 本进程刷新会话吊销列表失败，继续用旧列表，吊销可能延迟生效 |
| `session_revoke_failed` | `password_change`、`account_delete` | 改密或注销后吊销会话失败 |
| `account_cleanup_failed` | `mfa` | 注销后删除两步验证失败；账号已匿名化并停用，可用 `DELETE /admin/commercial/manage/mfa/<用户 ID>` 删除 |

### 14. 上线前检查清单

- 主密钥已离线备份，所有副本相同；`commercial.enable_sandbox_payment` 为 `false`。
- 「系统设置 → 通用」的货币是 USD 或 CNY，`cny_per_usd` 正确。
- `/commercial/public/pricing` 里没有 `"priced": false` 的对外模型；开放的按次端点都配好了按次价格；套餐已定价并启用。
- 每个支付渠道：商户产品已开通，回调地址已配置（Stripe 订阅了 8 个事件），渠道测试接口返回 `"ok": true`，用一笔小额真实订单走通付款、回调和退款。
- `public_web_base_url`、`public_api_base_url` 是公网 HTTPS 地址，`server.trusted_proxies` 与实际代理一致。
- Redis 是 `noeviction` 策略并有内存监控；告警 webhook 能收到消息。
- SMTP 已配置并测试通过；如需启用邮箱验证、Turnstile（同时保护登录、注册、发码和找回密码）和 TOTP 两步验证，请在后台及「账户与安全」页完成配置与验证（见运营指南第五、八节）。
- 服务条款、隐私政策、退款政策、可接受使用政策（中英文各一份）已在运营后台替换占位文本（前端 `/terms`、`/privacy` 直接读取）；填写了 `support_email` 或 `support_url`；中国大陆站点已填写 `icp_number` 与公安备案信息（前端页脚会自动展示）。
- 请求与响应正文的存储方式与保留期已确定：在系统设置的存储策略里关闭保存正文或开启定期清理，或改存到对象存储（见运营指南第三节）。默认保留期如下（上游 GC 任务默认 cron `0 2 * * *`，各项清理默认**关闭**，且 `StoreRequestBody` / `StoreResponseBody` 默认 `true`）：

  | 数据项 | 默认保留期 / 策略 | 备注 |
  | --- | --- | --- |
  | `requests` | 3 天（GC 默认关闭） | 需在系统设置存储策略中手动启用 |
  | `usage_logs` | 30 天（GC 默认关闭） | 需在系统设置存储策略中手动启用 |
  | `request_bodies` / `response_bodies` | 7 天（GC 默认关闭） | 默认落库（`StoreRequestBody`/`StoreResponseBody=true`） |
  | `response_chunks` | 3 天（GC 默认关闭） | 需在系统设置存储策略中手动启用 |
  | `commercial_email_codes` | 7 天（惰性清理） | 商业层自动清理过期验证码 |
  | `commercial_moderation_hits` | `moderation_hit_retention_days` 默认 180 天（`0` 永久保留） | 后台定时任务自动清理 |

  > 请按所在司法辖区调整：例如中国大陆网络日志通常要求留存不少于 6 个月，而 GDPR 等法规要求最小化保留期限。
- HSTS 按第 4 节逐步调高；备份已同步到异地，并做过一次恢复演练。

## English

This guide covers the single-host Docker Compose deployment in `deploy/commercial/`: nginx (HTTPS) → gateway → PostgreSQL 16 + Redis 7, plus a certbot service for renewals and a backup service for database dumps. Only nginx publishes ports (80/443); PostgreSQL and Redis are reachable on the compose network only. Sections 8 onwards (master key, Redis, databases, billing, payments and alerts) apply to multi-replica and self-built deployments as well. Before upgrading from an earlier version, read the [upgrade notes, UPGRADE_NOTES.md](UPGRADE_NOTES.md).

### 1. Prerequisites

- A Linux server with Docker Engine and Compose v2 (`docker compose`); 2 vCPUs and 4 GB of RAM or more is recommended.
- A domain whose A/AAAA record points at the server, with ports 80 and 443 open. If the server has a public IPv6 address, read the note on IPv6 client addresses in section 4 first.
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
| `AXONHUB_COMMERCIAL_SECRET_KEY` | yes | `openssl rand -hex 32` | Master key. Encrypts the payment, alert, SMTP and Turnstile secrets and the channel credentials stored in the database. Back it up offline and use the same value on every replica; section 8 covers what happens if it is lost or changed |
| `AXONHUB_SERVER_INIT_TOKEN` | recommended | `openssl rand -hex 24` | Token required for the first-run initialization (owner account creation), used as described in section 3. When unset, a gateway that starts before the system is initialized generates a random token and prints it in the `init_token` field of a WARN log line; it changes on every restart. Multi-replica deployments must set one value for all replicas |
| `GATEWAY_TAG` | yes | Release version | Gateway version to run; upgrades and rollbacks only change this value |
| `PUBLIC_URL` | yes | | Public address, for example `https://api.example.com` |

`config.commercial.yml` is mounted read-only as `/app/config.yml`, and compose refuses to start without it. The example lists every server setting with comments (in Chinese). The `AXONHUB_*` variables set in the compose file (database, cache and Redis, brand names, public URL, master key and so on) take precedence over the file. `.env` is passed to the gateway as well, so other `AXONHUB_*` variables can go there: the name is `AXONHUB_` plus the upper-cased config path with dots replaced by underscores, and lists are written as JSON arrays. For how commercial settings such as brand, support email and payment channels resolve between the server config and the runtime settings saved in the console, see [section 4 "Settings Precedence" of the operations guide](COMMERCIAL_GUIDE.md#四设置优先级--settings-precedence). Metrics are off by default; configure an OTLP exporter as described in the file before enabling them, or the gateway exits at startup.

Server security settings (`server.*`):

| Setting | Default | Notes |
| --- | --- | --- |
| `server.trusted_proxies` (`AXONHUB_SERVER_TRUSTED_PROXIES`) | `[]` | Proxy networks allowed to supply `X-Forwarded-For` / `X-Real-IP`; when empty, both headers are ignored and the TCP peer address is used. In the compose deployment nginx sits in front of the gateway, and the example lists `127.0.0.1` and the three private ranges. This value decides the client IP used by the per-IP sign-in, sign-up and email-code limits and reported for WeChat Pay H5 payments: left empty, every user looks like nginx; set too wide, clients can pick their own IP. Do not add CDN or load balancer ranges here; restore the client address with `set_real_ip_from` in nginx instead (section 4) |
| `server.outbound_allow_private_networks` (`AXONHUB_SERVER_OUTBOUND_ALLOW_PRIVATE_NETWORKS`) | `true` | Whether admin-configured outbound URLs (channel base URLs, model list fetching, quota checks, notifier webhooks) may reach loopback and private addresses. Cloud metadata and link-local addresses are always refused, with the error `outbound destination is blocked`. Set it to `false` when every upstream is on the public internet. The commercial alert webhook is not affected by this setting |
| `server.graphql_introspection` (`AXONHUB_SERVER_GRAPHQL_INTROSPECTION`) | `false` | GraphQL introspection (`__schema`, `__type`). The console does not need it; turn it on only while browsing the schema in a GraphQL playground |
| `server.init_token` (`AXONHUB_SERVER_INIT_TOKEN`) | empty | Initialization token, see section 3. Prefer the environment variable; `config preview` never prints it |

### 3. First start and HTTPS

```bash
docker compose -f docker-compose.prod.yml pull
./init-letsencrypt.sh api.example.com ops@example.com   # more domains may follow; STAGING=1 rehearses against the staging CA
docker compose -f docker-compose.prod.yml up -d          # starts the remaining services (certbot, backup)
docker compose -f docker-compose.prod.yml ps             # everything should be healthy
```

Run `init-letsencrypt.sh` once. It starts nginx (with the gateway and databases) on a temporary self-signed certificate, obtains the real certificate through the webroot served on port 80, and reloads nginx. If issuance fails it restores the temporary certificate and exits; fix DNS or port 80 and run it again. From then on the certbot service checks for renewal every 12 hours and nginx reloads every 6 hours to pick up new certificates. Certificates live in `certbot/conf/live/ai-routers/`.

Next, initialize the system (create the owner account). This needs the initialization token:

- If `AXONHUB_SERVER_INIT_TOKEN` is set, that value is the token.
- Otherwise find it in the gateway log: `docker compose -f docker-compose.prod.yml logs gateway | grep init_token`. The WARN line reads `system is not initialized: POST /admin/system/initialize requires this init token in the X-Init-Token header; set server.init_token (AXONHUB_SERVER_INIT_TOKEN) to choose it, with one value for every replica`, and the token is in its `init_token` field. A random token lives only as long as the process; a restarted gateway prints a new one.

Open `https://<domain>/initialization` and enter the token in the "initialization token" field; the page sends it in the `X-Init-Token` header. A version of the page without that field gets 403 `Invalid init token`; call the endpoint directly instead (then clear the password from your shell history):

```bash
curl -sS https://api.example.com/admin/system/initialize \
  -H 'Content-Type: application/json' \
  -H "X-Init-Token: $INIT_TOKEN" \
  -d '{"ownerEmail":"owner@example.com","ownerPassword":"<6 characters or more>","ownerFirstName":"Ada","ownerLastName":"Admin","brandName":"AI Routers"}'
```

`{"success":true,...}` means it worked; 400 `System is already initialized` means it was done before; 403 `Invalid init token` means the token is missing or wrong, and the gateway logs a WARN line with the `client_ip`. Requests from the server itself need the token too. The token may also go in the `init_token` body field; the header wins when both are present.

Then configure the brand, public URLs and payment channels in the Commercial Admin console (`/commercial`), register the callback URLs with each payment provider as described in section 12, and go through the checklist in section 14 before going live.

### 4. HTTPS, HSTS, CSP and nginx rate limits

- Port 80 only answers certificate challenges (`/.well-known/acme-challenge/`) and the health check; everything else gets a 301 to HTTPS.
- HSTS starts at `max-age=300` (5 minutes). Once certificates and renewals have run reliably, raise it in `nginx.conf` step by step: `86400` (1 day) → `604800` (1 week) → `2592000` (30 days) → `31536000` (1 year). Add `includeSubDomains` only when every subdomain serves HTTPS. Browsers keep the longest max-age they have seen, so lowering it later does not help clients that cached it.
- The CSP allows self-hosted fonts (`Geist` and `Geist Mono` woff2 via `font-src 'self' data:`), shiki's WebAssembly, any https image or media (brand logo, model icons, media in request traces), same-origin iframes (plugin pages), Cloudflare Turnstile (scripts, frames and requests to `https://challenges.cloudflare.com`) and the Alipay form. Of the payment instructions, only Alipay (desktop website and mobile website payment) is an auto-submitted form: it posts to `payment.alipay_gateway_url` (by default `https://openapi.alipay.com/gateway.do`) and then redirects within `*.alipay.com`, or `*.alipaydev.com` in the sandbox, so `form-action` allows only those domains; add the host if you point `alipay_gateway_url` elsewhere. Stripe Checkout, the WeChat Pay H5 cashier and EasyPay are page navigations and WeChat Pay Native is a QR code rendered in the page, none of which CSP restricts. Pages that set their own CSP (plugin UI, desktop sign-in) keep it. When the frontend starts loading another external resource, update `$ar_csp` in `nginx.conf` and check the browser console for CSP errors.
- Also sent: `X-Content-Type-Options: nosniff`, `X-Frame-Options: SAMEORIGIN`, `Referrer-Policy: strict-origin-when-cross-origin` and `frame-ancestors 'self'`.
- nginx rate-limits by client IP and answers 429 beyond these limits. The gateway applies its own limits as well (sign-in: an email with 5 failures or an IP with 20 failures within 15 minutes is locked for 15 minutes, and an IP (IPv6 /64) that signed in to the account within 30 days gets 5 attempts of its own that failures from elsewhere do not use up; sign-up: `register_rate_limit_per_hour` per IP per hour; email codes: one per address per 60 seconds and 5 per hour, 20 per IP per hour; every per-IP count takes an IPv6 /64 as one IP).

  | Path | Rate per IP | Burst |
  | --- | --- | --- |
  | `/commercial/auth/register`, `/auth/invitations/<token>/register` | 3 per minute | 5 |
  | `/admin/auth/signin`, `/admin/auth/refresh`, `/oauth/oidc/exchange` | 15 per minute | 15 |
  | `/admin/graphql`, `/openapi/v1/graphql`, `/admin/plugins/<plugin>/graphql` | 120 per minute | 120 |
  | `/commercial/public/email-code`, `/commercial/auth/reset-password` | 6 per minute across both | 5 |
  | `/admin/commercial/orders`, `/admin/commercial/redeem`, `/admin/commercial/orders/<order no>/cancel`, `POST /admin/commercial/plans/<id>/subscribe` (POST only) | 20 per minute | 10 |
  | `/commercial/payments/webhook/<provider>` | 10 per second | 50 |

- `/health` reports the version, build and uptime. nginx serves it only to the host and private addresses (`127.0.0.1`, `::1`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`) and answers 403 to the internet. The compose healthcheck calls `http://127.0.0.1:8090/health` inside the gateway container and does not pass through nginx. For an external monitor that needs `/health`, add its address to the `allow` lines in `nginx.conf`.
- nginx passes only the client address it saw as `X-Forwarded-For` and drops the header the client sent. If a CDN or cloud load balancer sits in front, configure `set_real_ip_from` as described in `nginx.conf`, or rate limits treat all users as the CDN's few addresses.
- If the server has a public IPv6 address but the compose network is IPv4-only, Docker usually forwards IPv6 connections through its userland proxy, and the container sees the bridge gateway (such as `172.18.0.1`) as the source: those clients share one rate-limit budget and pass the private-network allow list of `/health`. Enable IPv6 on the compose network, or publish the ports on IPv4 only (`"0.0.0.0:443:443"`).

### 5. Backup and restore

The backup service writes a custom-format `pg_dump` every `BACKUP_INTERVAL_HOURS` (default 24) to `BACKUP_DIR` on the host (default `./backups`) and keeps the newest `BACKUP_KEEP` (default 14). The files are readable by root only, since they contain user data and password hashes. The service turns unhealthy when no dump is newer than the interval plus 2 hours.

- Dump now (for example before an upgrade): `docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now`
- Copy `backups/` to another machine or object storage regularly. Back up `.env` (with `AXONHUB_COMMERCIAL_SECRET_KEY`) and `config.commercial.yml` offline and separately from the dumps: a restored database needs the same master key, or the encrypted settings and channel credentials in it cannot be decrypted (section 8). Redis holds only in-flight reservations and rate-limit counters and needs no backup.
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

Read the default and behavior changes in [UPGRADE_NOTES.md](UPGRADE_NOTES.md) first. On PostgreSQL with large commercial tables, create the new indexes beforehand as described in section 10.

```bash
docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now   # dump before upgrading
git fetch --tags && git checkout v1.2.4      # keep the deployment files in step with the new version
# set GATEWAY_TAG=v1.2.4 in .env
docker compose -f docker-compose.prod.yml pull
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

Local edits to `nginx.conf` (such as a raised HSTS max-age) block `git checkout`: `git stash` them first and `git stash pop` afterwards. `nginx.conf` and `backup.sh` are single-file mounts. After they change, recreate the containers with `docker compose -f docker-compose.prod.yml up -d --force-recreate nginx backup`; a reload alone may still read the old file.

A rolling upgrade of several replicas runs old and new versions side by side for a while: turn channel credential encryption off first as described in section 8, and do not save settings in the console until every replica runs the new version.

Rollback: set `GATEWAY_TAG` back to the previous version (and `git checkout` the previous tag if the deployment files changed), then run the same `pull` and `up -d`. The gateway migrates the database schema at startup, and an older version drops the columns and indexes it does not know, together with the data the newer version wrote to them. If the newer version changed the schema, also restore the pre-upgrade dump as in section 5 (data written after the upgrade is lost, so weigh that first). Before rolling back to a version without channel credential encryption, decrypt the channel credentials as described in section 8.

Without a registry, build from source on the server: set `GATEWAY_IMAGE=ai-routers-gateway` and `GATEWAY_TAG=<version or commit>` in `.env`, then run `docker compose -f docker-compose.prod.yml build gateway` followed by `up -d` (skip `pull` in this mode; pass `--build-arg GOPROXY=...` and `--build-arg npm_config_registry=...` if you need mirror registries). Earlier builds stay in the local image store (`docker image ls ai-routers-gateway`), so a rollback is again just the previous tag.

### 7. Logs, health and troubleshooting

- Logs: `docker compose -f docker-compose.prod.yml logs -f --tail=200 gateway`. Every service rotates its logs at 10 MB × 5 files. Operational alerts are logged by the gateway as `commercial alert` too (section 13).
- Health: `docker compose -f docker-compose.prod.yml ps`. An unhealthy certbot means the certificate expires within 7 days (renewal keeps failing); an unhealthy backup means there is no recent dump.
- Memory limits: gateway `GATEWAY_MEM_LIMIT` (default 2g), PostgreSQL `POSTGRES_MEM_LIMIT` (default 1g), Redis 512 MB (384 MB of data; when full, writes fail instead of evicting keys, see section 9).
- Gateway keeps restarting: read its log. Usual causes are a missing `config.commercial.yml`, metrics enabled without an exporter, a changed `POSTGRES_PASSWORD` that the database never received, or an unreachable Redis.
- Cannot find the initialization token: `docker compose -f docker-compose.prod.yml logs gateway | grep init_token`; it is no longer printed once the system is initialized.
- Every metered request gets 503: check the alerts and the log for the master key (`settings_decrypt_failed`, section 8), Redis (`billing_unavailable`, section 9) and the system currency (`billing_currency_unsupported`, section 11).
- Requests get 403 `model_not_priced`: the model has no price, see section 11.
- A user paid but the order was not credited: see section 12 and the alerts `payment_callback_rejected` and `payment_settle_failed`.
- Certificate issuance fails: check that DNS has propagated and port 80 is reachable from the internet; Let's Encrypt rate-limits, so debug with `STAGING=1`.
- Blank page or missing assets: look for CSP errors in the browser console and adjust as in section 4.

### 8. Master key and encryption

The master key is `commercial.secret_key`. Provide it only through the `AXONHUB_COMMERCIAL_SECRET_KEY` environment variable (compose refuses to start without it); the console cannot view or change it, and `config preview` never prints it.

- Generate it with `openssl rand -hex 32` (64 hex characters); the base64 of 32 bytes works too. Any other string is hashed once with unsalted SHA-256, and one shorter than 32 characters logs a warning at startup; do not use a passphrase.
- Keep it offline (for example in a password manager or on offline media) and away from the database dumps: a dump together with the key is as good as plaintext. Every replica must use the same value.
- What it encrypts:
  - The secret fields of the runtime settings: `payment.easypay_key`, `payment.alipay_private_key`, `payment.alipay_public_key`, `payment.wechat_apiv3_key`, `payment.wechat_private_key`, `payment.wechat_platform_pub`, `payment.wechat_public_key`, `payment.stripe_secret_key`, `payment.stripe_webhook_secret`, `payment.nowpayments_api_key`, `payment.nowpayments_ipn_secret`, `alert_webhook_url`, `alert_webhook_secret`, `smtp_password` and `turnstile_secret_key`. They are encrypted when the settings are saved and stored with an `enc:v1:` prefix. In addition, once `commercial.secret_key` is set, the gateway automatically encrypts legacy plaintext secret fields on startup via `backfillSettingsSecretsHook` without waiting for a manual re-save.
  - User TOTP two-factor secrets: `commercial_user_mfa.secret_enc` (also stored with the `enc:v1:` prefix; recovery codes store one-way hashes only).
  - Channel credentials (API keys, OAuth tokens, service-account JSON and so on), controlled by `commercial.encrypt_channel_credentials` as described below. Proxy passwords, override headers and other channel settings are not encrypted.
- With a wrong or lost master key:
  - The runtime settings cannot be read: the settings endpoints return 500, every metered request gets 503, and a `settings_decrypt_failed` alert goes out.
  - Encrypted channel credentials cannot be decrypted: every read of such a channel logs the ERROR `channel credentials do not decrypt with commercial.secret_key` (with its `channel_id`), and the sync job about a minute after startup raises a `channel_credentials` alert whose payload is the number of such channels.
  - To recover, first try to find the original key (an older `.env` backup, another replica's environment). If it is gone, set a new key, clear every `enc:v1:` value in the settings, wait 10 seconds (the settings cache) or restart the gateway, and enter those secrets again in the console; re-enter the credentials of the affected channels on the Channels page. For users with TOTP enabled, `commercial_user_mfa.secret_enc` can no longer be decrypted; reset their MFA via `DELETE /admin/commercial/manage/mfa/:userId` or delete their row from `commercial_user_mfa` so they can re-enroll.

    ```sql
    -- PostgreSQL
    UPDATE commercial_settings SET setting_value = regexp_replace(setting_value, '"enc:v1:[^"]*"', '""', 'g')
    WHERE setting_key = 'runtime_settings_v1';
    -- MySQL 8
    UPDATE commercial_settings SET setting_value = REGEXP_REPLACE(setting_value, '"enc:v1:[^"]*"', '""')
    WHERE setting_key = 'runtime_settings_v1';
    ```

- To change the master key:
  1. Set `encrypt_channel_credentials: false` and restart; about a minute later the channel credentials are decrypted back. Check the log for decryption errors.
  2. Gather the original values of the secret settings (from the payment provider dashboards, the SMTP provider, Cloudflare and so on), since they are not re-encrypted automatically.
  3. Set the new key, clear the `enc:v1:` values with the SQL above (and reset TOTP-enrolled users via `DELETE /admin/commercial/manage/mfa/:userId` or by deleting their rows from `commercial_user_mfa` so they can re-enroll), set `encrypt_channel_credentials: true` again and restart.
  4. Enter the secret settings again in the console and save.
- Channel credential encryption (`commercial.encrypt_channel_credentials`, default `true`):
  - It needs the master key. About a minute after startup a background job encrypts existing channels in batches, keeping their `updated_at`; every later write is encrypted directly. Reads decrypt them, so the console, GraphQL and gateway forwarding behave as before.
  - Multiple replicas: upgrade every replica with the setting `false` first, then switch all of them to `true` and restart. An old version does not understand the ciphertext and would send it upstream as the API key.
  - Rollback: keep the master key, set it to `false` and restart; about a minute later the encrypted credentials are decrypted back. Only after the log shows no decryption errors, downgrade to a version without encryption or remove the master key. Turning the commercial module off (`commercial.enabled: false`) while keeping the key also decrypts them.
  - The built-in backup export reads plaintext; a database dump such as `pg_dump` contains ciphertext.
- The secret fields of the runtime settings are stored encrypted from this version on. When `commercial.secret_key` is set, a new replica automatically encrypts legacy plaintext secrets on startup via `backfillSettingsSecretsHook`. During a rolling upgrade of several replicas, older replicas that cannot decrypt `enc:v1:` ciphertext will treat it as the raw secret and fail payment signing and callback verification. Either switch over with downtime or avoid setting `commercial.secret_key` until every replica runs a version that understands `enc:v1:`.

### 9. Cache and Redis

- `cache.mode` is `memory` (the program default, one process only), `redis` or `two-level` (local memory plus Redis, as compose sets it). Commercial billing keeps its in-flight reservations, the per-user concurrency limit, RPM and the sign-up and email-code counters in Redis; in `memory` mode they only hold within one process. Multi-replica deployments must use `redis` or `two-level`, with every replica on the same Redis.
- Billing depends on Redis and fails closed:
  - Whether the gateway exits at startup when Redis is unreachable depends on `cache.mode` (`redis` or `two-level` requires connectivity during cache initialization) or `commercial.require_redis: true` (default `false`; when `commercial.enabled: true` and `require_redis: true`, either an unconfigured or an unreachable Redis fails startup).
  - When Redis fails or is full at runtime, metered requests get 503 (`error.type` `billing_unavailable`) and raise the `billing_unavailable` alert; a failing RPM limiter also answers 503 (alert `rate_limiter_unavailable`, key `rpm`); sign-up answers 503 (key `register`); email-code requests answer 503 `rate_limiter_unavailable`.
  - The log line `commercial Redis backend unavailable, falling back to in-memory backend` means this process keeps its reservations and limits in memory: a single replica still works, but replicas no longer see each other's reservations. Fix Redis and restart the gateway.
- The eviction policy must be `noeviction` (the Redis default; the compose redis service only sets `maxmemory 384mb` and keeps it). Policies such as `allkeys-lru` silently drop reservations and rate-limit counters when memory fills up, which lifts the limits.
- Monitoring:

  ```bash
  docker compose -f docker-compose.prod.yml exec redis redis-cli info memory | grep -E '^(used_memory_human|maxmemory_human|maxmemory_policy):'
  docker compose -f docker-compose.prod.yml exec redis redis-cli info errorstats
  ```

  Scale up or investigate when `used_memory` passes 80% of `maxmemory`; a growing `errorstat_OOM` means writes are already being refused. Subscribe to the `billing_unavailable` and `rate_limiter_unavailable` alerts as well (section 13).
- Redis has AOF on. Losing its data only affects in-flight reservations and rate-limit counters; balances and the ledger live in the database.

### 10. Databases

#### PostgreSQL: new indexes on large tables

This version's migrations add the following indexes to existing commercial tables. A migration runs a plain `CREATE INDEX` in a transaction, which blocks writes to the table while the index builds. If a table is large (millions of rows, say), create the same indexes with `CONCURRENTLY` before upgrading; a migration that finds an index with the same name skips it:

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_settlements_request ON commercial_usage_settlements (request_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_settlements_user_created ON commercial_usage_settlements (user_id, created_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_ledger_type_created ON commercial_ledger_entries (entry_type, created_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_rebates_invitee ON commercial_rebates (invitee_user_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_commercial_moderation_hits_created ON commercial_moderation_hits (created_at);
```

- Run each statement on its own (`CONCURRENTLY` cannot run inside a transaction) and in the schema the gateway uses (usually `public`). With compose: `docker compose -f docker-compose.prod.yml exec postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB"'`.
- A `CONCURRENTLY` build that fails midway leaves an invalid index behind, and the migration, which only checks the name, would take it as present. Check afterwards, and if this returns rows, `DROP INDEX CONCURRENTLY <name>;` and create it again:

  ```sql
  SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
  WHERE NOT i.indisvalid AND c.relname LIKE 'idx_commercial_%';
  ```

- Tables new in this version (per-call prices, charges, payment events, refunds and so on) get their indexes when they are created; nothing to prepare.

#### MySQL

- MySQL 8.0 or later. TiDB must use pessimistic transactions (its default).
- `binlog_format=ROW` (the MySQL 8 default) or `MIXED`. Order crediting and refunds run in READ COMMITTED transactions, which all fail to write the binlog under `STATEMENT` (callback crediting then raises `payment_settle_failed`).
- `explicit_defaults_for_timestamp=ON` (the MySQL 8 default). When it is off, the first `TIMESTAMP` column of a table without an explicit default gets `DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP`, so every update of the row rewrites that time (such as when terms were accepted or a moderation hit was recorded).
- Use `utf8mb4` for the database and the connection: `CREATE DATABASE airouters CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;`, with a DSN such as `airouters:<password>@tcp(mysql:3306)/airouters?charset=utf8mb4&parseTime=true`.
- The default collation is case-insensitive, so per-call price model names match case-insensitively on MySQL (PostgreSQL and SQLite are case-sensitive).
- MySQL `TIMESTAMP` ends at 2038-01-19, which also bounds announcement start and end times.

### 11. Billing configuration

#### Server config (`commercial.*`)

| Setting | Default | Notes |
| --- | --- | --- |
| `settlement_grace` | `2m` | How long a finished request waits for its real usage. Without usage by then it is charged by the estimate made at reservation (ledger note `Estimated charge ...`), and adjusted by the difference when the real usage arrives |
| `reconcile_interval` | `5m` | How often the reconcile job runs. It settles usage that the request path left unsettled |
| `reconcile_batch` | `500` | Usage records per reconcile batch, at most 10 batches per run |
| `reconcile_window` | `48h` | How far back the reconcile job looks |
| `inflight_ttl` | `5m` (`15m` in prod example) | How long a reservation lives in Redis; automatically renewed every `ttl/2` while the request runs so reservations of a crashed process still expire; at least 30 minutes for WebSocket/Realtime |
| `require_redis` | `false` (`true` in prod example) | When `true`, startup fails if Redis is unconfigured or unreachable instead of silently falling back to in-memory state |
| `register_rate_limit_per_hour` | `5` | Sign-ups per IP per hour |
| `migration_timeout` | `30m` | Time limit for the commercial schema migrations at startup, apart from the other startup steps. A migration that runs out of time rolls back and runs again on the next start; raise it for large tables, together with the orchestrator's startup probe |

Values of 0 or less mean the default; with `commercial.enabled: false` the reconcile job does not start. With several replicas, a database lease makes sure only one of them runs the reconcile job at a time.

#### Runtime settings

The Owner can edit these fields in the Commercial Admin console Settings tab or via `PUT /admin/commercial/manage/settings`, which replaces the runtime settings as a whole: send every field back, and send secret fields back as the `***` they read as to keep their stored values (how to get `$OWNER_TOKEN` is under "Price every model before going live" below):

```bash
curl -sS https://api.example.com/admin/commercial/manage/settings -H "Authorization: Bearer $OWNER_TOKEN" \
  | jq '.max_inflight_per_user = 4' \
  | curl -sS -X PUT https://api.example.com/admin/commercial/manage/settings \
      -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' --data-binary @-
```

Each replica picks up a change within 10 seconds.

| Field | Default | Notes |
| --- | --- | --- |
| `default_max_output_tokens` | `0` (estimate 4096) | Output tokens the reservation assumes when a request sets no output limit; capped at 1048576 |
| `max_inflight_per_user` | `0` (meaning 8) | Concurrent metered requests per user; beyond it the answer is 429 `too_many_inflight`. Cannot be turned off |
| `allow_unpriced_models` | `false` | `true` admits models that some route has no price for, charged at `fallback_per_1k_micro_usd` with an `unpriced_usage` alert; per-call endpoints are not affected |
| `min_reserve_micro_usd` | `10000` ($0.01) | Least amount reserved per request; the reservation is the larger of this and the highest cost estimated from prices |
| `max_charge_per_call_micro` | `null` ($50) | Per-call charge cap in micro-USD (`0` disables); admission past the cap returns 400 `max_charge_per_call_exceeded`, and settlement past the cap emits the `charge_exceeded_cap` alert |
| `quota_timezone` | `""` (Asia/Shanghai) | Time zone that daily quotas, daily spend caps and reports count days in; an IANA name, not `Local` |
| `default_daily_spend_cap_micro` | `0` (no cap) | Most a user is charged per day; the Owner can set a per-user cap at `/admin/commercial/manage/wallets/<user id>/daily-spend-cap` |
| `default_rpm_per_user` | `0` (no limit) | Metered requests per user per minute; beyond it the answer is 429 `rate_limit_exceeded` |
| `enforce_for_owners` | `false` | Whether system Owners are charged and limited too |
| `new_account_days`, `new_account_max_topup_micro` | `null` (7 days, $200) | Largest payment per order for accounts younger than N days; `0` turns it off |
| `rebate_first_order_only`, `rebate_max_per_invitee_micro`, `rebate_fixed_cap_micro` | `null` (true), `0`, `0` | Rebates only for the invitee's first paid order; lifetime cap per invitee and per-rebate cap in fixed mode (`0` means no cap) |

Account and site settings (SMTP, email verification, Turnstile, registration mode, support and filing details, keyword moderation) are covered in the [operations guide](COMMERCIAL_GUIDE.md).

#### System currency

Wallets are always kept in US dollars. Channel prices are entered in the system currency (Settings → General), and model library prices are in US dollars. Billing supports only USD and CNY (CNY is converted with `cny_per_usd`): with any other system currency, or CNY with a `cny_per_usd` that is not positive, every metered request gets 503 `billing_currency_unsupported` and an alert goes out. `commercial.default_currency` only sets the currency the portal and wallets display.

#### Price every model before going live

- Token-priced models: every route needs a price (the channel's model price, else the model library price). A model without one gets 403 `model_not_priced` by default, with an alert. Before going live, open `https://<domain>/commercial/public/pricing` and check that every public model shows `"priced": true`.
- Per-call endpoints: request paths ending in `/images/generations`, `/images/edits`, `/videos`, `/contents/generations/tasks`, `/audio/speech`, `/audio/transcriptions`, `/audio/translations`, `/moderations` or `/alpha/search` (prefixes such as `/codex` included). These endpoints only use per-call prices: a model without an enabled per-call price always gets 403 `model_not_priced`, even with `allow_unpriced_models` on. Image endpoints are charged per requested image (`n`), the others once per request, and only when the upstream answers 2xx. Before going live, the Owner prices every model offered there (in micro-USD, not multiplied by the sell multiplier; the model name must match the name after the API key's model mapping exactly):

  ```bash
  curl -sS https://api.example.com/admin/commercial/manage/call-prices \
    -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' \
    -d '{"model":"dall-e-3","price_micro":40000,"enabled":true}'
  ```

  `$OWNER_TOKEN` is the `token` returned by the Owner's sign-in, `POST /admin/auth/signin` with body `{"email":"...","password":"..."}` (plus `totp_code` when MFA is on, and `turnstile_token` when Turnstile is configured).
- Plans: the example plans written at first start are disabled; price them before enabling them.

### 12. Payment callbacks and provider setup

- The callback URL is `https://<domain>/commercial/payments/webhook/<provider>`, with `easypay`, `alipay`, `wechat`, `stripe` or `nowpayments` as the provider. When an order is created, the gateway builds the callback URL and the return page `/billing?order=<order no>` from `public_web_base_url`, falling back to `server.public_url`, and finally to the `Host` of the current request, so it must be the public HTTPS address, and `server.trusted_proxies` must be right. Set it before taking payments: while both are empty, whoever places an order can change the Host header to send the return page of their own order to another site. The API address in the public brand info (`/commercial/public/brand`) comes only from `public_api_base_url` or `public_web_base_url`, and is empty when neither is set, so pages use the address in the browser.
- Callbacks must reach the gateway from the internet over HTTPS: no firewall, WAF, CDN challenge or extra authentication in the way. nginx only rate-limits this path at 10 requests per second per IP (section 4).
- Orders expire 30 minutes after they are placed. For 2 hours after placement the gateway queries the provider itself, waiting 1, 2, 5 and 10 minutes between queries and then 30 minutes (expired and cancelled orders included); a paid order is credited and raises `payment_callback_missed`. The Owner can also query at once with `POST /admin/commercial/manage/orders/<order no>/sync`.
- After saving a provider's settings, check the credentials with `POST /admin/commercial/manage/payment-channels/<provider>/test`. It only proves the credentials used for order queries; the Alipay public key, the WeChat Pay APIv3 key and platform key, and Stripe's `whsec_` secret are only used to verify callbacks, so confirm them with a small real payment.
- Each provider has its own switch in the console (`payment.easypay_enabled`, `payment.alipay_enabled`, `payment.wechat_enabled`, `payment.stripe_enabled`, `payment.nowpayments_enabled`). The CNY providers (Alipay, WeChat Pay, EasyPay) charge the order amount converted with `cny_per_usd`; Stripe and NOWPayments price orders in US dollars.

Alipay:

- Create an app on the Alipay Open Platform and sign up for "电脑网站支付" (desktop website payment). To open Alipay from mobile browsers, also sign up for "手机网站支付" (mobile website payment) and turn on `payment.alipay_wap_enabled` in the console; without it, mobile browsers get desktop website payment as well.
- Use the public key signing mode (RSA2); the public key certificate mode is not supported. `alipay_private_key` is the app private key and `alipay_public_key` the Alipay public key (not the app public key).
- `alipay_gateway_url` defaults to `https://openapi.alipay.com/gateway.do`; for a sandbox app, use the gateway address shown on the Open Platform sandbox page (under `*.alipaydev.com`, which the CSP allows).

WeChat Pay (APIv3):

- Enable Native payment (QR code on desktop) for the merchant. To pay from mobile browsers, also enable H5 payment, register the site's domain as the H5 payment domain in the merchant platform, and turn on `payment.wechat_h5_enabled` in the console; without it, mobile browsers get the Native QR code as well. H5 payment does not work inside WeChat's built-in browser, which always gets the Native QR code (paid with a long press).
- `wechat_app_id` is an AppID bound to the merchant, `wechat_mch_id` the merchant ID, `wechat_serial_no` the serial number of the merchant API certificate (hex, without separators), `wechat_private_key` the merchant API private key (`apiclient_key.pem`) and `wechat_apiv3_key` the 32-character APIv3 key.
- Callback verification: merchants on WeChat Pay public keys fill in `wechat_public_key_id` (starting with `PUB_KEY_ID_`) and `wechat_public_key`; for merchants on platform certificates the gateway downloads them with the APIv3 key, and `wechat_platform_pub` is optional.
- H5 orders report the payer's IP, which is the proxy's address when `server.trusted_proxies` is wrong. Refund results are sent to the same callback URL; refunds to bank cards can take a while to complete.

EasyPay:

- Fill in `easypay_base_url`, `easypay_pid` and `easypay_key`, and turn on `easypay_alipay` and `easypay_wechat` as needed.
- `easypay_base_url` must be `https://` (loopback hosts excepted for local tests): answers of the query and refund API are not signed and only TLS protects them, so non-HTTPS URLs are rejected when saving settings.
- The EasyPay protocol cannot close orders: a cancelled order can still be paid until EasyPay times it out, and such late payments are credited. Refund support depends on the deployment; without it the answer is 502 `refund_not_supported`: refund in the EasyPay dashboard first, then record it with a new refund number and `offline: true`.

Stripe:

- `stripe_secret_key` starts with `sk_live_` or `rk_live_` (`sk_test_` or `rk_test_` for testing), and `stripe_webhook_secret` with `whsec_`.
- In the Stripe dashboard, add a webhook endpoint for `https://<domain>/commercial/payments/webhook/stripe` subscribed to these 8 events: `checkout.session.completed`, `checkout.session.async_payment_succeeded`, `checkout.session.async_payment_failed`, `checkout.session.expired`, `charge.refunded`, `charge.dispute.created`, `charge.dispute.updated` and `charge.dispute.closed`.

NOWPayments (Crypto):

- In the NOWPayments merchant dashboard under **Store Settings**, create an `API Key` (`nowpayments_api_key`) and `IPN Secret Key` (`nowpayments_ipn_secret`), and enable the coins you want to accept (such as `USDTTRC20`, `USDCSOL`, `BTC`, `ETH`).
- The IPN callback URL is `https://<domain>/commercial/payments/webhook/nowpayments` (sent automatically in `ipn_callback_url` on invoice creation, and may also be set as the default IPN URL in the NOWPayments dashboard). Callbacks are verified with HMAC-SHA512 over recursively key-sorted JSON (`x-nowpayments-sig`); only `payment_status=finished` with matching USD price credits the wallet (`partially_paid`, `waiting`, and `confirming` never credit).
- Leave `nowpayments_base_url` blank for production (`https://api.nowpayments.io`), or set `https://api-sandbox.nowpayments.io` for sandbox testing (`https://` required except loopback hosts). Channel testing calls `GET /v1/merchant/coins` to validate the API key. Crypto orders cannot be auto-refunded; send refunds manually and record them with `offline: true`.

### 13. Alerts

Every alert is logged by the gateway at WARN (message `commercial alert`, with `kind`, `key` and `payload`). With `alert_webhook_url` set in the runtime settings, it is also POSTed there:

- Body: `{"kind":"...","key":"...","payload":{...},"at":"<UTC time>"}`.
- With `alert_webhook_secret` set, the `X-AIRouters-Signature` header carries the HMAC-SHA256 of the body (hex, keyed with `alert_webhook_secret`).
- 5-second timeout and 2 retries. Each process sends one alert per `kind` and `key` every 10 minutes, so every replica sends its own copy.
- Bots such as DingTalk, WeCom, Feishu and Slack expect their own message formats; put a small relay in between to convert the JSON above.

| kind | key | Meaning |
| --- | --- | --- |
| `settlement_failed` | `resolve_user`, `settings_unavailable`, `request_model`, `system_currency_unavailable`, `settle_usage`, `estimate`, `estimate_charge`, `per_call_charge`, `reconcile` | Charging usage failed. The reconcile job retries within `reconcile_window`; after 3 failures in a row on the same usage record it skips the record, and one alert with key `reconcile` per run lists every record skipped (`usage_log_ids` in the payload), which then need a manual look at the error in the payload. A misconfigured system currency or exchange rate uses up no failures: the records are charged once it is fixed |
| `billing_unavailable` | `reservation_store` | Reserving in Redis failed and metered requests get 503 (section 9) |
| `rate_limiter_unavailable` | `rpm`, `register` | The rate-limit counters are unavailable and those requests get 503 |
| `billing_currency_unsupported` | `system_currency` | The system currency is not USD or CNY, or `cny_per_usd` is invalid, and metered requests get 503 (section 11) |
| `model_not_priced` | model name | A request used a model without a price and got 403 |
| `unpriced_usage` | model ID | With `allow_unpriced_models` on, some usage was charged at the fallback rate |
| `wallet_negative` | `balance_below_zero` | A balance went below zero after settlement (one request cost more than its reservation); the user's next requests are refused |
| `charge_exceeded_cap` | model name | A single settled charge exceeded `max_charge_per_call_micro` (default $50); recorded and alerted for review |
| `settings_decrypt_failed` | `runtime_settings` | Secrets in the runtime settings cannot be decrypted: wrong or lost master key (section 8) |
| `channel_credentials` | `undecryptable`, `sync_failed` | `undecryptable`: some channel credentials cannot be decrypted; the payload has their number and the ERROR log their IDs (section 8). `sync_failed`: the sync after startup that converts stored credentials to the current encryption mode failed, with the error in the payload; it runs again after waits from 1 minute, doubling up to 1 hour, until it succeeds |
| `payment_callback_rejected` | provider | A payment callback failed signature verification or could not be parsed and was turned away (at most 60 recorded per provider per minute). Anyone can post to the callback URL, so an occasional one can be ignored; if they keep coming, check the verification secrets: Alipay public key, WeChat Pay APIv3 key and public key, Stripe `whsec_` |
| `payment_settle_failed` | provider | The provider reports a payment, but the order is unknown, does not match it (amount, currency or provider), can no longer be credited, or crediting failed; the order was not credited and needs a manual check, possibly a refund |
| `payment_callback_missed` | provider | A query found a paid order without a valid callback and credited it. Check the callback URL and the network |
| `payment_query_failed` | provider | Querying the provider failed |
| `payment_refund_failed` | provider | A refund call got no answer (result unknown, still pending), the provider refused or closed a refund (undone in full), or it reports the refund as abnormal |
| `payment_refund_conflict` | provider | The provider answered the opposite of a refund's settled result; the Owner has to sort it out |
| `payment_refund_unmatched` | provider | The provider reported a refund this site does not know, or Stripe's refunded total exceeds what this site booked; nothing is deducted automatically |
| `payment_dispute` | provider | A Stripe dispute (chargeback); nothing is deducted automatically |
| `payment_for_closed_account` | order number | An order of a deleted account was paid and credited to that account's wallet as usual; the Owner has to refund it |
| `captcha_unavailable` | `turnstile` | The Cloudflare Turnstile verification API is unreachable and the protected requests get 503 |
| `email_delivery_failed` | `lookup_user`, `store_code`, `smtp` | A verification email was not sent; `POST /admin/commercial/manage/smtp/test` helps narrow it down |
| `legal_acceptance_failed` | `register` | Sign-up succeeded, but recording the accepted document versions failed |
| `moderation_hit` | `block`, `log` | Keyword moderation matched; the records are at `GET /admin/commercial/manage/moderation/hits` |
| `session_revocations_stale` | `reload` | This process failed to reload the session revocation list and keeps the old one, so revocations may apply late |
| `session_revoke_failed` | `password_change`, `account_delete` | Revoking sessions after a password change or account deletion failed |
| `account_cleanup_failed` | `mfa` | Deleting the two-factor settings of a deleted account failed; the account is already anonymized and disabled, and `DELETE /admin/commercial/manage/mfa/<user id>` removes them |

### 14. Pre-launch checklist

- The master key is backed up offline and identical on every replica; `commercial.enable_sandbox_payment` is `false`.
- The currency in Settings → General is USD or CNY, and `cny_per_usd` is right.
- No public model shows `"priced": false` in `/commercial/public/pricing`; every per-call endpoint you offer has per-call prices; plans are priced and enabled.
- For every payment provider: the merchant products are enabled, the callback URL is registered (with the 8 events for Stripe), the provider test endpoint returns `"ok": true`, and a small real order went through payment, callback and refund.
- `public_web_base_url` and `public_api_base_url` are public HTTPS addresses, and `server.trusted_proxies` matches the actual proxies.
- Redis runs with `noeviction` and its memory is monitored; the alert webhook receives messages.
- SMTP is configured and the test mail arrived. If enabling email verification, Turnstile (protects sign-in, sign-up, email codes and password reset) or TOTP two-factor authentication, configure and verify them in the console and Account & security page (sections 5 and 8 of the operations guide).
- The terms of service, privacy policy, refund policy and acceptable use policy (in Chinese and English) replace the placeholder text in the admin console (the frontend's `/terms` and `/privacy` pages load them directly); `support_email` or `support_url` is set; sites in mainland China have `icp_number` and public security filing details set (shown automatically in the footer).
- Request and response body storage and retention are settled: turn body storage off or enable cleanup in the storage policy of the system settings, or move bodies to object storage (section 3 of the operations guide). Default retention values (upstream GC cron defaults to `0 2 * * *`, every GC switch defaults to **off**, and `StoreRequestBody` / `StoreResponseBody` default to `true`):

  | Data | Default retention / policy | Notes |
  | --- | --- | --- |
  | `requests` | 3 days (GC off by default) | Enable manually in system storage policy |
  | `usage_logs` | 30 days (GC off by default) | Enable manually in system storage policy |
  | `request_bodies` / `response_bodies` | 7 days (GC off by default) | Stored in DB by default (`StoreRequestBody`/`StoreResponseBody=true`) |
  | `response_chunks` | 3 days (GC off by default) | Enable manually in system storage policy |
  | `commercial_email_codes` | 7 days (lazy cleanup) | Pruned automatically by the commercial layer |
  | `commercial_moderation_hits` | `moderation_hit_retention_days` default 180 days (`0` keeps forever) | Pruned automatically by the background order/maintenance job |

  > Adjust retention for your jurisdiction (for example, mainland China commonly requires keeping network logs for at least 6 months, whereas GDPR favors data minimization).
- HSTS is raised step by step as in section 4; backups are copied off the server, and a restore has been rehearsed.
