# scanfix

[![CI](https://github.com/HarmonyOS-AI/scanfix-cowork-platform/actions/workflows/ci.yml/badge.svg)](https://github.com/HarmonyOS-AI/scanfix-cowork-platform/actions/workflows/ci.yml)
[![codecov](https://codecov.io/gh/HarmonyOS-AI/scanfix-cowork-platform/graph/badge.svg)](https://codecov.io/gh/HarmonyOS-AI/scanfix-cowork-platform)

scanfix 是 VOD-SCAN 扫描修复协作平台，把以下流程搬到线上：

**扫描分支同步与产物解析 → 开发/测试确认 → 修复组与 AI 预审 → 修复轮次与测试复核 → 验证测试集 → 原库 PR 闭环 → 项目验收与反馈复核 → 待办、统计和导出。**

## 文档入口

- [当前状态与接手指引](docs/current-status.md)：当前能力、代码结构和运维入口。
- [平台设计](docs/scanfix-design.md)：当前业务模型、关键流程和设计约束。
- [权限设计](docs/permissions-design.md)：两阵营七角色、库级隔离及专项权限。
- [PR 驱动修复组](docs/pr-driven-fixgroups.md)：PR 建组、状态联动和预审设计。
- [OpenAPI](docs/openapi.yaml)：API 契约，在线文档位于 `/api/docs`。
- [早期交互原型](docs/scanfix-prototype.html)：仅作核心流程的视觉参考，不代表当前完整功能。

## 快速开始

```bash
cp config.example.json config.json
# 修改账号、Token 和 GitCode 凭据；本地保持 server.tls_enabled=false
chmod 600 config.json
go run ./cmd/server -config config.json
# http://localhost:8081；样例种子 admin/dev1/test1 密码均为 123456
```

`users` 仅在数据库用户表为空时播种，密码以 bcrypt 入库；已有账号后该配置段不再生效。生产账号通过账号管理页面或 API 维护。

本地演示数据：

```bash
./scripts/seed-demo.sh
```

该脚本幂等注入 2 库、3 批次及各类演示数据，**仅限本地，禁止用于生产**。

## 当前架构

单 Go 二进制提供 API 和内嵌前端，SQLite 使用 modernc 纯 Go 驱动，前端为原生 HTML/CSS/JavaScript，无 npm 构建链。

| 包 | 职责 |
|---|---|
| `cmd/server` | 配置、数据库、同步、AI、导出 worker、HTTP/TLS 的装配入口 |
| `internal/config` | 服务、账号、GitCode、同步、AI 后端和聚合配置 |
| `internal/db` | `schema.sql` 权威 DDL 与 append-only 版本化迁移 |
| `internal/store` | 纯 SQL 数据访问、权限范围、统计、待办、验收、反馈和导出 |
| `internal/auth` | cookie + Bearer/X-API-Token、DB 用户回查、角色与库权限 |
| `internal/api` | 路由、策略门、业务 handler、导出和 Swagger 文档 |
| `internal/gitfetch` | B 仓 mirror、产物批读、同步调度、自动发现和 commit 识别 |
| `internal/parser` | 白盒、Demo、黑盒、灰盒、测试集、台账和报告解析 |
| `internal/aggregate` | commit 修复组相似度聚合 |
| `internal/precheck` | pi agent 预审、多后端降级/轮换、AI 同修复并组 |
| `internal/prsync` | A 仓 PR 白名单拉取、PR 驱动建组和状态联动 |
| `internal/exporttask` | 附件 ZIP/含图 Excel 的持久化异步任务队列 |
| `internal/backup` | 定时 `VACUUM INTO` 快照与保留份数裁剪 |
| `web` | 内嵌 SPA、样式和浏览器端纯函数 |

当前数据库为 **31 张表**，最新迁移为 **0041_acceptance_issue_verdict**。库、批次、条目、修复组、验收和反馈等核心关系见[平台设计](docs/scanfix-design.md)。

## 常用命令

```bash
gofmt -w <改动的 Go 文件>
go vet ./...
go build ./...
go test ./...
./scripts/check-diff-tests.sh --worktree
node --test 'test/**/*.test.js'

./scripts/check-coverage.sh
./scripts/check-branch-coverage.sh
./scripts/coverage-report.sh

./build-linux.sh
SERVER=203.0.113.10 ./build-linux.sh --push --restart
```

完整浏览器 E2E 使用独立测试服务，默认地址为 `http://localhost:8082`：

```bash
python3 -m pip install playwright
python3 -m playwright install chromium
SCANFIX_BASE=http://localhost:8082 python3 test-report/e2e.py
```

E2E 会写入和清理测试数据，**不得指向生产环境**。前端嵌入 `go:embed`，修改 `web/` 后必须重新构建并重启进程，再强刷浏览器。

## 权限概览

权限为两阵营七角色：我方 `admin/viewer/dev/test`，供应商 `vendor_admin/dev/test`。

- 供应商仅可见本方库；我方按角色拥有全局管理、只读或编辑能力。
- 白盒问题只由开发侧判定，用例保留开发/测试双列。
- 项目验收使用独立权限门：admin/我方 test 编辑，供应商只读。
- 供应商可提交和回复反馈，admin/我方 test 要求补充并完成复核。
- 导出按当前可见范围裁剪，异步任务下载还会重验所有权和权限。

详细规则以[权限设计](docs/permissions-design.md)和 `internal/api/policy.go` 为准。

## 开发约束

- 数据库变更必须同时修改 `schema.sql`，并在 `migrations.go` 末尾追加幂等迁移；禁止用整库推拉代替迁移。
- 改业务逻辑必须补或更新邻近测试，并通过增量测试门禁。
- 确认操作必须执行服务端角色门和库归属校验，不能只隐藏前端按钮。
- 凭据只放在本机或服务器的 `config.json`/私有目录，不提交、不打印。
- 生产部署使用 `build-linux.sh`；真实服务器地址必须显式传入，文档中的 `203.0.113.10` 仅为示例。
- 只有用户明确要求时才允许 git commit、push、部署或重启。
