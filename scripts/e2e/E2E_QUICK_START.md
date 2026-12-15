# E2E Testing Quick Start

## 🚀 Quick Start

### One-Command Test
```bash
cd frontend
pnpm test:e2e
```

**That's it!** The script will automatically:
1. Remove old E2E database
2. Start backend server (port 8099)
3. Start frontend server (port 9527)
4. Run initialization tests
5. Run all tests in parallel
6. Automatically stop backend server after tests

## Test Execution Flow

1. ✅ **Remove old database** - Delete `axonhub-e2e.db`
2. ✅ **Start backend server** - Start on port 8099 with `axonhub-e2e.db`
3. ✅ **Start frontend server** - Start on port 9527
4. ✅ **Initialize system** - Run `setup.spec.ts`, create random owner account
5. ✅ **Parallel tests** - All other tests run in parallel
6. ✅ **Auto cleanup** - Stop backend server after tests

## Database Support

The E2E test suite supports multiple database types:

**Supported databases:**
- **SQLite** (default) - Fast, file-based database for development
- **MySQL** - Production-like relational database with Docker
- **PostgreSQL** - Advanced relational database with Docker

**Using different databases:**

```bash
# SQLite (default)
./scripts/e2e/e2e-test.sh

# MySQL
./scripts/e2e/e2e-test.sh -d mysql

# PostgreSQL
./scripts/e2e/e2e-test.sh --dbtype postgres

# With Playwright options
./scripts/e2e/e2e-test.sh -d mysql --headed
./scripts/e2e/e2e-test.sh --dbtype postgres --grep "user"
```

**Database requirements:**
- **MySQL**: Docker must be installed and running
- **PostgreSQL**: Docker must be installed and running
- **SQLite**: No additional requirements

**Database configuration:**
- SQLite uses `scripts/e2e/axonhub-e2e.db`
- MySQL uses Docker container `axonhub-e2e-mysql` on port 13306
- PostgreSQL uses Docker container `axonhub-e2e-postgres` on port 15432

## Output Example

```
🚀 Starting E2E Test Suite...

📦 Starting E2E backend server...
Removing old E2E database: axonhub-e2e.db
Building backend...
Starting backend on port 8099 with database axonhub-e2e.db...
E2E backend server started (PID: 12345)
Waiting for server to be ready...
E2E backend server is ready!

✅ Backend server ready

🧪 Running Playwright tests...

Running 15 tests using 4 workers

  ✓  [setup] › setup.spec.ts:12:3 › System Setup › initialize system with owner account (5.2s)
  ✓  [chromium] › api-keys.spec.ts:5:3 › Admin API Keys Management › can create and delete API key (3.1s)
  ✓  [chromium] › channels.spec.ts:5:3 › Admin Channels Management › can create channel (2.8s)
  ✓  [chromium] › users.spec.ts:5:3 › Admin Users Management › can create user (2.5s)
  ...

  15 passed (45.3s)

✅ All tests passed!

🧹 Cleaning up...
Stopping E2E backend server...
```

## Common Scenarios

### Debug Failed Tests

```bash
# 1. Run tests (browser visible)
pnpm test:e2e:headed

# 2. Or use debug mode
pnpm test:e2e:debug

# 3. View test report
pnpm test:e2e:report
```

### Run Specific Tests

```bash
# Run specific file
pnpm test:e2e -- tests/users.spec.ts

# Run matching tests
pnpm test:e2e -- --grep "create user"
```

### UI Mode (Recommended for Development)

```bash
pnpm test:e2e:ui
```

This opens an interactive interface where you can:
- Select tests to run
- View test steps
- Time-travel debugging
- View network requests

## Manual Backend Management

**Note:** Usually no need to manually manage backend, `pnpm test:e2e` handles it automatically!

If manual control is needed:
```bash
cd ../..  # Go back to project root

# Start backend
./scripts/e2e/e2e-backend.sh start

# Stop backend
./scripts/e2e/e2e-backend.sh stop

# Check status
./scripts/e2e/e2e-backend.sh status

# Restart backend
./scripts/e2e/e2e-backend.sh restart

# Clean all E2E files
./scripts/e2e/e2e-backend.sh clean
```

## Debugging After Test Failure

When tests fail, the database is preserved for debugging:

```bash
# View backend logs
cat ../../scripts/e2e/e2e-backend.log

# Check database (varies by type)
# SQLite
sqlite3 ../../scripts/e2e/axonhub-e2e.db ".tables"

# MySQL (if using Docker)
docker exec axonhub-e2e-mysql mysql -u axonhub -p axonhub_e2e -e "SHOW TABLES;"

# PostgreSQL (if using Docker)
docker exec axonhub-e2e-postgres psql -U axonhub -d axonhub_e2e -c "\dt"

# View users (example)
sqlite3 ../../scripts/e2e/axonhub-e2e.db "SELECT * FROM users;"
```

## Important Files

- `../../scripts/e2e/axonhub-e2e.db` - E2E test database (preserved after tests for debugging)
- `../../scripts/e2e/e2e-backend.log` - Backend service logs
- `../../scripts/e2e/axonhub-e2e` - E2E backend executable
- `../../scripts/e2e/.e2e-backend.pid` - Backend process ID
- `playwright-report/` - Test report directory

## Environment Variables

```bash
# Defaults
AXONHUB_ADMIN_PASSWORD=pwd123456  # Owner password
AXONHUB_API_URL=http://localhost:8099  # Backend API URL
```

## Commercial module

`e2e-test.sh` starts the backend with the commercial module on (`AXONHUB_COMMERCIAL_ENABLED=true`), as in production, and with sandbox payment allowed (`AXONHUB_COMMERCIAL_ENABLE_SANDBOX_PAYMENT=true`), so the commercial specs can pay orders without a payment provider.

- `AXONHUB_SERVER_INIT_TOKEN`: `POST /admin/system/initialize` requires it, and `setup.spec.ts` types it into the initialization form. When it is unset, `e2e-test.sh` generates a random token and passes it to the backend and to Playwright. `e2e-backend.sh start` run on its own prints the token it generated; export it before you run Playwright by hand.
- `AXONHUB_COMMERCIAL_ENABLED=false pnpm test:e2e` runs the suite against upstream behaviour. The `commercial-*.spec.ts` specs skip themselves then.
- With the module on, some upstream behaviour changes on purpose (see `docs/commercial/UPGRADE_NOTES.md`). For example, a visitor at `/` lands on the `/portal` storefront instead of `/sign-in`, so `gotoAndEnsureAuth` opens `/sign-in` itself.
- The commercial specs run `scripts/smoke/mock_upstream.py` on a free local port as the upstream provider.
- Every spec signs up from the same address, so `e2e-backend.sh` raises the self-registration limit from 5 to 100 per IP per hour (`AXONHUB_COMMERCIAL_REGISTER_RATE_LIMIT_PER_HOUR`). The count is kept in memory; `e2e-backend.sh restart` resets it along with the database.
- `commercial-journey.spec.ts` walks a tenant from the storefront through sign-up, top-up, a plan, a metered call and two-step sign-in. `commercial-owner.spec.ts` covers refunds, plan edits and the audit log in `/commercial`. Both set up their data through the API (`tests/commercial.utils.ts`).
- `render-sync-smoke.spec.ts` uses the same helpers to click through the pages whose state syncing moved from effects into render (requests, traces, threads, channel bulk dialogs, model dialogs, system settings, playground). It does not call the commercial API.
- SQLite in shared-cache mode fails a concurrent write transaction with `database table is locked` instead of waiting. The API helpers retry it; a write made through the UI while another worker writes can still hit it now and then, so rerun the spec before you debug it.

## Skipped and removed cases

- `usage-logs.spec.ts` was removed: upstream merged the Usage Logs page into Requests.
- `copilot-device-flow.spec.ts` skips two cases. "already connected state with existing credentials" needs an API key field that the Copilot channel form no longer has, and "requires project selection" no longer applies because the Copilot OAuth routes are system-level.
- The other `test.skip()` calls in upstream specs skip at run time when a precondition is missing. On a fresh database a full run skips eight of them:
  - `channels.spec.ts`: "can test a channel" (it looks for a button named Test, but the row's quick test button is an icon with no accessible name; the Health Check toolbar path is covered by `render-sync-smoke.spec.ts`), "can filter channels by type" (the toolbar has no Type filter), "can navigate between pages" (one page of channels), "can filter channels by tags" (the Tags filter only appears once some channel has a tag).
  - `project-users.spec.ts`: "can edit user roles and scopes" and "can remove user from project" look for a member who is not a project owner, but the first test ticks the first two checkboxes of the add dialog and the first one is Project Owner, so every added user is an owner. "can filter users by name or email" looks for a search placeholder, and the field says "Filter users...".
  - `projects.spec.ts`: "can navigate between pages" (one page of projects).
- The plugin header action and frame tests are not Playwright specs: run `node --test tests/plugin-actions/browser.test.mjs` from `frontend/`. They start their own Vite server on a free port and mock the backend.

## Configuration

**Backend configuration:**
- Port: 8099
- Database: Configurable (SQLite `axonhub-e2e.db`, MySQL, PostgreSQL)
- Logs: `e2e-backend.log`

**Frontend configuration:**
- Port: 9527
- API URL: `http://localhost:8099`

**Test configuration:**
- Setup tests: `setup.spec.ts` (run serially)
- Other tests: run in parallel
- Retry on failure: 2 times in CI, 0 times locally

## Troubleshooting

### Backend Start Failed
```bash
# View backend logs
cat ../../scripts/e2e/e2e-backend.log

# Check port usage
lsof -i :8099

# Manually stop and restart
../../scripts/e2e/e2e-backend.sh stop
../../scripts/e2e/e2e-backend.sh start
```

### Test Failed
```bash
# View test report
pnpm test:e2e:report

# Run in debug mode
pnpm test:e2e:debug

# Check database (varies by type)
# SQLite
sqlite3 ../../scripts/e2e/axonhub-e2e.db ".tables"
sqlite3 ../../scripts/e2e/axonhub-e2e.db "SELECT * FROM users;"

# MySQL (if using Docker)
docker exec axonhub-e2e-mysql mysql -u axonhub -p axonhub_e2e -e "SHOW TABLES; SELECT * FROM users;"

# PostgreSQL (if using Docker)
docker exec axonhub-e2e-postgres psql -U axonhub -d axonhub_e2e -c "\dt; SELECT * FROM users;"
```

### Test Stuck

1. Check if backend is running: `../../scripts/e2e/e2e-backend.sh status`
2. View backend logs: `cat ../../scripts/e2e/e2e-backend.log`
3. Restart backend: `../../scripts/e2e/e2e-backend.sh restart`

### Port 8099 Already in Use

```bash
# View process using the port
lsof -i :8099

# Stop E2E backend
cd ../..
./scripts/e2e/e2e-backend.sh stop
```

### Keep Database for Manual Testing

Database is preserved by default! You can:

```bash
# 1. Run tests
pnpm test:e2e

# 2. Manually start backend (using same database)
cd ../..
./scripts/e2e/e2e-backend.sh start

# 3. Now you can access http://localhost:8099 in browser
# Login with accounts created in tests

# 4. Stop when done
./scripts/e2e/e2e-backend.sh stop
```

## Cleanup

```bash
# Completely clean E2E environment (including database, logs, executables)
../../scripts/e2e/e2e-backend.sh clean

# Delete test reports
rm -rf playwright-report test-results
```

## Best Practices

1. ✅ Use `pw-test-` prefix to identify test data
2. ✅ Use timestamps or random strings to ensure uniqueness
3. ✅ Each test should be independent, not dependent on other tests
4. ✅ Use `waitForGraphQLOperation()` to wait for async operations
5. ✅ Use flexible selectors (support both English and Chinese)

## Performance Tips

- **Parallel execution**: Tests run in parallel automatically, utilizing multi-core CPU
- **Reuse server**: Reuse running frontend server during development
- **Fast feedback**: Other tests start immediately after setup tests complete

## CI/CD Integration

In CI environment, tests will:
- Run serially (more stable)
- Retry 2 times on failure
- Not reuse server
- Generate HTML reports

### GitHub Actions Example
```yaml
# GitHub Actions example
- name: Run E2E tests
  run: |
    cd frontend
    pnpm test:e2e
```

---

# E2E 测试快速开始

## 🚀 快速开始

### 一键运行所有测试
```bash
cd frontend
pnpm test:e2e
```

**就这么简单！** 脚本会自动：
1. 删除旧的 E2E 数据库
2. 启动后端服务（端口 8099）
3. 启动前端服务（端口 9527）
4. 运行初始化测试
5. 并行运行所有测试
6. 测试结束后自动停止后端服务

## 测试执行流程

1. ✅ **删除旧数据库** - 删除 `axonhub-e2e.db`
2. ✅ **启动后端服务** - 在端口 8099 上启动，使用 `axonhub-e2e.db`
3. ✅ **启动前端服务** - 在端口 9527 上启动
4. ✅ **初始化系统** - 运行 `setup.spec.ts`，创建随机 owner 账户
5. ✅ **并行测试** - 所有其他测试并行运行
6. ✅ **自动清理** - 测试结束后停止后端服务

## 数据库支持

E2E 测试套件支持多种数据库类型：

**支持的数据库：**
- **SQLite** (默认) - 快速、基于文件的数据库，适合开发
- **MySQL** - 类似生产环境的关连式数据库，需要 Docker
- **PostgreSQL** - 高级关连式数据库，需要 Docker

**使用不同的数据库：**

```bash
# SQLite (默认)
./scripts/e2e/e2e-test.sh

# MySQL
./scripts/e2e/e2e-test.sh -d mysql

# PostgreSQL
./scripts/e2e/e2e-test.sh --dbtype postgres

# 结合 Playwright 选项
./scripts/e2e/e2e-test.sh -d mysql --headed
./scripts/e2e/e2e-test.sh --dbtype postgres --grep "user"
```

**数据库要求：**
- **MySQL**: 需要安装并运行 Docker
- **PostgreSQL**: 需要安装并运行 Docker
- **SQLite**: 无额外要求

**数据库配置：**
- SQLite 使用 `scripts/e2e/axonhub-e2e.db`
- MySQL 使用 Docker 容器 `axonhub-e2e-mysql` 端口 13306
- PostgreSQL 使用 Docker 容器 `axonhub-e2e-postgres` 端口 15432

## 输出示例

```
🚀 Starting E2E Test Suite...

📦 Starting E2E backend server...
Removing old E2E database: axonhub-e2e.db
Building backend...
Starting backend on port 8099 with database axonhub-e2e.db...
E2E backend server started (PID: 12345)
Waiting for server to be ready...
E2E backend server is ready!

✅ Backend server ready

🧪 Running Playwright tests...

Running 15 tests using 4 workers

  ✓  [setup] › setup.spec.ts:12:3 › System Setup › initialize system with owner account (5.2s)
  ✓  [chromium] › api-keys.spec.ts:5:3 › Admin API Keys Management › can create and delete API key (3.1s)
  ✓  [chromium] › channels.spec.ts:5:3 › Admin Channels Management › can create channel (2.8s)
  ✓  [chromium] › users.spec.ts:5:3 › Admin Users Management › can create user (2.5s)
  ...

  15 passed (45.3s)

✅ All tests passed!

🧹 Cleaning up...
Stopping E2E backend server...
```

## 其他常用场景

### 调试失败的测试

```bash
# 1. 运行测试（会显示浏览器）
pnpm test:e2e:headed

# 2. 或者使用调试模式
pnpm test:e2e:debug

# 3. 查看测试报告
pnpm test:e2e:report
```

### 只运行特定测试

```bash
# 运行特定文件
pnpm test:e2e -- tests/users.spec.ts

# 运行匹配的测试
pnpm test:e2e -- --grep "create user"
```

### 使用 UI 模式（推荐用于开发）

```bash
pnpm test:e2e:ui
```

这会打开一个交互式界面，可以：
- 选择要运行的测试
- 查看测试步骤
- 时间旅行调试
- 查看网络请求

## 手动管理后端

**注意：** 通常不需要手动管理后端，`pnpm test:e2e` 会自动处理！

如果需要手动控制：
```bash
cd ../..  # 回到项目根目录

# 启动后端
./scripts/e2e/e2e-backend.sh start

# 停止后端
./scripts/e2e/e2e-backend.sh stop

# 查看状态
./scripts/e2e/e2e-backend.sh status

# 重启后端
./scripts/e2e/e2e-backend.sh restart

# 清理所有 E2E 文件
./scripts/e2e/e2e-backend.sh clean
```

## 测试失败后的调试

测试失败时，数据库会保留，方便调试：

```bash
# 查看后端日志
cat ../../scripts/e2e/e2e-backend.log

# 检查数据库（根据类型不同）
# SQLite
sqlite3 ../../scripts/e2e/axonhub-e2e.db ".tables"

# MySQL (如果使用 Docker)
docker exec axonhub-e2e-mysql mysql -u axonhub -p axonhub_e2e -e "SHOW TABLES;"

# PostgreSQL (如果使用 Docker)
docker exec axonhub-e2e-postgres psql -U axonhub -d axonhub_e2e -c "\dt"

# 查看用户（示例）
sqlite3 ../../scripts/e2e/axonhub-e2e.db "SELECT * FROM users;"
```

## 重要文件

- `../../scripts/e2e/axonhub-e2e.db` - E2E 测试数据库（测试后保留，用于复现问题）
- `../../scripts/e2e/e2e-backend.log` - 后端服务日志
- `../../scripts/e2e/axonhub-e2e` - E2E 后端可执行文件
- `../../scripts/e2e/.e2e-backend.pid` - 后端进程 ID
- `playwright-report/` - 测试报告目录

## 环境变量

```bash
# 默认值
AXONHUB_ADMIN_PASSWORD=pwd123456  # Owner 密码
AXONHUB_API_URL=http://localhost:8099  # 后端 API 地址
```

## 商业模块

`e2e-test.sh` 启动后端时打开商业模块（`AXONHUB_COMMERCIAL_ENABLED=true`），与生产环境一致，并允许沙箱支付（`AXONHUB_COMMERCIAL_ENABLE_SANDBOX_PAYMENT=true`），商业用例不需要真实支付渠道就能付款。

- `AXONHUB_SERVER_INIT_TOKEN`：`POST /admin/system/initialize` 必须带这个令牌，`setup.spec.ts` 会把它填进初始化表单。没有设置时，`e2e-test.sh` 生成一个随机令牌，同时交给后端和 Playwright。单独运行 `e2e-backend.sh start` 会打印它生成的令牌，手动跑 Playwright 前先 export。
- `AXONHUB_COMMERCIAL_ENABLED=false pnpm test:e2e` 按上游行为运行，此时 `commercial-*.spec.ts` 自动跳过。
- 商业模块打开后，部分上游行为有意改变（见 `docs/commercial/UPGRADE_NOTES.md`）。例如访客打开 `/` 会进入 `/portal` 官网而不是 `/sign-in`，所以 `gotoAndEnsureAuth` 会自己打开 `/sign-in`。
- 商业用例在本机空闲端口启动 `scripts/smoke/mock_upstream.py` 作为上游。
- 所有用例都从同一个地址注册，所以 `e2e-backend.sh` 把每个 IP 每小时的自助注册上限从 5 次调到 100 次（`AXONHUB_COMMERCIAL_REGISTER_RATE_LIMIT_PER_HOUR`）。计数保存在内存里，`e2e-backend.sh restart` 会连同数据库一起重置。
- `commercial-journey.spec.ts` 带租户从官网走完注册、充值、购买套餐、计费调用和两步验证登录。`commercial-owner.spec.ts` 覆盖 `/commercial` 里的退款、编辑套餐和审计日志。两者都通过 API 准备数据（`tests/commercial.utils.ts`）。
- `render-sync-smoke.spec.ts` 用同一套工具点一遍把状态同步从 effect 改到渲染期的页面（请求、追踪、会话、渠道批量对话框、模型对话框、系统设置、Playground），不调用商业接口。
- SQLite 共享缓存模式下，并发的写事务会直接报 `database table is locked`，不会等待。API 工具会重试；通过界面写入时如果正好有别的 worker 在写，偶尔仍会撞上，先重跑这个用例再排查。

## 跳过和移除的用例

- 删除了 `usage-logs.spec.ts`：上游已把用量日志页并入请求页。
- `copilot-device-flow.spec.ts` 跳过两个用例。「已有凭证时显示已连接」需要 Copilot 渠道表单里的 API Key 输入框，现在表单没有了；「需要选择项目」不再适用，因为 Copilot OAuth 接口是系统级的。
- 上游用例里其余的 `test.skip()` 是运行时缺少前提条件时跳过。新数据库上跑全量会跳过其中 8 个：
  - `channels.spec.ts`：「can test a channel」（它找名为 Test 的按钮，但行内的快速测试按钮只有图标、没有可访问名称；工具栏 Health Check 这条路径由 `render-sync-smoke.spec.ts` 覆盖）、「can filter channels by type」（工具栏没有 Type 筛选）、「can navigate between pages」（渠道只有一页）、「can filter channels by tags」（有渠道带标签后才显示 Tags 筛选）。
  - `project-users.spec.ts`：「can edit user roles and scopes」和「can remove user from project」要找非项目所有者的成员，但第一个用例会勾选添加弹窗的前两个复选框，第一个就是「项目所有者」，所以加进来的用户都是所有者；「can filter users by name or email」按搜索类占位符找输入框，实际占位符是「Filter users...」。
  - `projects.spec.ts`：「can navigate between pages」（项目只有一页）。
- 插件顶栏动作和插件框架的测试不是 Playwright 用例：在 `frontend/` 下运行 `node --test tests/plugin-actions/browser.test.mjs`。它在空闲端口启动自己的 Vite 服务，并 mock 后端。

## 配置说明

**后端配置:**
- 端口: 8099
- 数据库: 可配置 (SQLite `axonhub-e2e.db`, MySQL, PostgreSQL)
- 日志: `e2e-backend.log`

**前端配置:**
- 端口: 9527
- API 地址: `http://localhost:8099`

**测试配置:**
- 初始化测试: `setup.spec.ts` (串行运行)
- 其他测试: 并行运行
- 失败重试: CI 环境 2 次，本地 0 次

## 故障排查

### 后端启动失败
```bash
# 查看后端日志
cat ../../scripts/e2e/e2e-backend.log

# 检查端口占用
lsof -i :8099

# 手动停止并重启
../../scripts/e2e/e2e-backend.sh stop
../../scripts/e2e/e2e-backend.sh start
```

### 测试失败
```bash
# 查看测试报告
pnpm test:e2e:report

# 调试模式运行
pnpm test:e2e:debug

# 检查数据库（根据类型不同）
# SQLite
sqlite3 ../../scripts/e2e/axonhub-e2e.db ".tables"
sqlite3 ../../scripts/e2e/axonhub-e2e.db "SELECT * FROM users;"

# MySQL (如果使用 Docker)
docker exec axonhub-e2e-mysql mysql -u axonhub -p axonhub_e2e -e "SHOW TABLES; SELECT * FROM users;"

# PostgreSQL (如果使用 Docker)
docker exec axonhub-e2e-postgres psql -U axonhub -d axonhub_e2e -c "\dt; SELECT * FROM users;"
```

### 测试卡住不动

1. 检查后端是否正常运行：`../../scripts/e2e/e2e-backend.sh status`
2. 查看后端日志：`cat ../../scripts/e2e/e2e-backend.log`
3. 重启后端：`../../scripts/e2e/e2e-backend.sh restart`

### 端口 8099 被占用

```bash
# 查看占用端口的进程
lsof -i :8099

# 停止 E2E 后端
cd ../..
./scripts/e2e/e2e-backend.sh stop
```

### 想保留数据库进行手动测试

数据库默认会保留！你可以：

```bash
# 1. 运行测试
pnpm test:e2e

# 2. 手动启动后端（使用同一个数据库）
cd ../..
./scripts/e2e/e2e-backend.sh start

# 3. 现在可以在浏览器中访问 http://localhost:8099
# 使用测试中创建的账户登录

# 4. 完成后停止
./scripts/e2e/e2e-backend.sh stop
```

## 清理环境

```bash
# 完全清理 E2E 环境（包括数据库、日志、可执行文件）
../../scripts/e2e/e2e-backend.sh clean

# 删除测试报告
rm -rf playwright-report test-results
```

## 测试最佳实践

1. ✅ 使用 `pw-test-` 前缀标识测试数据
2. ✅ 使用时间戳或随机字符串保证唯一性
3. ✅ 每个测试应该独立，不依赖其他测试
4. ✅ 使用 `waitForGraphQLOperation()` 等待异步操作
5. ✅ 使用灵活的选择器（支持中英文）

## 性能提示

- **并行执行**：测试会自动并行运行，充分利用多核 CPU
- **复用服务器**：开发时会复用已运行的前端服务器
- **快速反馈**：setup 测试完成后，其他测试立即开始

## CI/CD 集成

在 CI 环境中，测试会：
- 串行运行（更稳定）
- 失败时重试 2 次
- 不复用服务器
- 生成 HTML 报告

### GitHub Actions 示例
```yaml
# GitHub Actions 示例
- name: Run E2E tests
  run: |
    cd frontend
    pnpm test:e2e
```
