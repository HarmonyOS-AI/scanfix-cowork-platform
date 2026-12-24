# scanfix 当前状态与接手指引（2026-12-14）

> 本文是当前事实入口的导读，不记录待办设想。业务约束以 `AGENTS.md` 和 `docs/scanfix-design.md` 为准，API 以 `internal/api/server.go` 与 `docs/openapi.yaml` 为准，数据库以 `internal/db/schema.sql` 和 `internal/db/migrations.go` 为准。

## 1. 当前系统是什么

scanfix 使用 Go + SQLite + 原生 SPA，以单二进制运行。平台只主动 mirror VOD-SCAN 的备份私仓 B，读取扫描分支产物；原始仓 A 的 PR 通过 GitCode API 拉取，不修改 VOD-SCAN。

当前完整业务链路为：

1. 库/批次注册或自动发现，定时及手动同步扫描分支。
2. 解析白盒问题、白盒 Demo、黑盒、灰盒、验证测试集、复核台账和报告。
3. 开发确认白盒问题，开发和测试分别确认三类用例；用例失败可关联或转出问题。
4. 通过 commit/PR 修复组、AI 预审、人工校正、修复轮次和测试复核跟踪修复。
5. 跟踪验证测试集、原库 PR、原库测试和最终闭环。
6. 进行项目验收、供应商多轮反馈与我方复核。
7. 通过状态驱动待办、过程统计、同步 Excel 和异步附件任务支撑协作。

## 2. 当前主要能力

- **同步与解析**：仓库 URL slug 共享 mirror、partial clone、多包 `product_path`、存量库同步后自动发现新批次并当轮补同步、多选库批量同步、单库/批量/全量同步互斥；产物入库走非部分索引（0042）+ 单事务原子写差集（未变化行跳过 UPDATE、删批立即终止）、BUSY 退避重试与 503 提示、同步收尾独立 ctx。
- **读性能与缓存**：待办单用户重算按归属库 SQL 收窄候选、链加载按组预建最新 PR 索引；验收主列表与统计/进度共用 5s 缓存+single-flight。
- **问题与用例**：四类条目、确认问题、M:N 用例关联、修复轮次、图片附件、复核台账和报告。
- **修复与 PR**：commit/PR 两类修复组，PR 驱动为默认路径；pi agent 多后端预审、AI 同修复并组、PR 状态联动。
- **组织与权限**：我方 admin/viewer/dev/test，供应商 vendor_admin/dev/test；供应商库级隔离、人员别名、账号申请与首登改密。
- **待办与统计**：读时实时重算、失败降级物化结果、业务写后缓存失效；四个漏斗、成员产出和按库矩阵。
- **验收与反馈**：库级验收、验收问题、默认验收批次、库/问题反馈、多轮追加与我方复核。
- **导出**：直接下载为纯数据 Excel；附件 ZIP 和含图 Excel 通过持久化单 worker 异步生成，支持取消、重试、下载提醒和过期清理。

早期“问题族”已删除；白盒问题“测试确认”已下线；opencode 预审已替换为 pi agent。不要依据历史文档重新引入这些行为。

## 3. 代码事实速查

| 项目 | 当前事实 |
|---|---|
| 入口 | `cmd/server/main.go` |
| 路由 | `internal/api/server.go`，OpenAPI 为 `docs/openapi.yaml` |
| 数据模型 | 31 张表，最新迁移 `0041_acceptance_issue_verdict` |
| 权限策略 | `internal/api/policy.go`、`internal/store/scope.go` |
| 同步 | `internal/gitfetch/`，手动全量需二次确认，手动单库全局串行 |
| 解析 | `internal/parser/`，产物允许整类缺失，单类失败不能拖垮批次 |
| AI | `internal/precheck/`，支持 fallback 和 roundrobin |
| PR | `internal/prsync/`，支持独立时点和同步末尾拉取 |
| 待办 | `internal/store/todo.go`，无定时物化任务，读时重算 |
| 验收/反馈 | `internal/store/acceptance.go`、`internal/store/feedback.go` |
| 异步导出 | `internal/exporttask/`，任务存 `export_tasks` 表 |
| 前端 | `web/js/app.js`、`web/js/export-tasks.js`，经 `webfs.go` 内嵌 |

## 4. 本地开发与验证

```bash
cp config.example.json config.json
chmod 600 config.json
# 本地设置 server.tls_enabled=false，并填写账号和必要凭据
go run ./cmd/server -config config.json
```

常规检查：

```bash
go vet ./...
go build ./...
go test ./...
./scripts/check-diff-tests.sh --worktree
node --test 'test/**/*.test.js'
```

覆盖率、全量 E2E 和 CI 约定见 `AGENTS.md` 第 8 节。修改前端后必须重新构建并重启，磁盘文件变化不会自动更新已运行二进制中的嵌入资源。

## 5. 生产与数据边界

- 生产目录为 `/opt/scanfix/`，服务为 `scanfix`，端口为 `:8081`；公开文档中的服务器 IP 均为示例。
- 数据库为 `data/app.db`，mirror 为 `data/repos/`，附件为 `data/uploads/`，异步产物为 `data/exports/`。
- schema 变更必须同时修改 `schema.sql` 并追加迁移，禁止日常拉推整库。
- 生产同步、部署、重启、配置推送和数据库操作均需明确授权。
- Git 历史中的敏感配置、账号和真实服务器信息不得重新写入公开文档。

## 6. 文档分工

- `AGENTS.md`：开发约束、业务不变量、测试与运维操作手册。
- `docs/scanfix-design.md`：当前业务和技术设计。
- `docs/permissions-design.md`：权限模型及专项权限。
- `docs/pr-driven-fixgroups.md`：PR 驱动修复组专题。
- `docs/openapi.yaml`：API 契约，路由应与 `internal/api/server.go` 同步。
- `HANDOVER.md`：2026-08 的历史交接，仅用于理解决策背景。
- `docs/scanfix-prototype.html`：早期视觉参考，不是当前功能清单或完整交互规范。
- `test-report/README.md`：由 E2E 脚本生成的最新测试报告，不作为手工进度文档维护。
