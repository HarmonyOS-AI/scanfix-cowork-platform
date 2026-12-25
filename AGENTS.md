# AGENTS.md — scanfix

> 供首次接手本仓库的 AI 编码代理阅读。本文描述当前代码的开发与运维方式；**文档、注释和面向用户的文案使用中文**。
>
> - 事实入口：业务代码优先，其次是 `config.example.json`、`internal/db/schema.sql`、`internal/db/migrations.go`、CI 工作流和部署脚本。
> - 当前接手先读 `docs/current-status.md`；业务设计基线为 `docs/scanfix-design.md`，权限见 `docs/permissions-design.md`，PR 驱动修复组见 `docs/pr-driven-fixgroups.md`。新功能的细化决策也可能记录在本机 `todo/`。
> - `docs/scanfix-prototype.html` 仅是早期核心流程的视觉参考，不代表当前完整页面、功能清单或交互契约；当前行为以源码和主设计为准。
> - `README.md` 提供当前快速开始和架构概览；`HANDOVER.md` 是 2026-08 的一次性历史交接，其“未实现/待办”和旧环境信息不能当作现状。
> - `.codebuddy/`、`todo/` 与 `work/` 是被 git 忽略的本机资料，可能含长期记忆、设计拍板、业务清单或生产凭证；不是全新克隆仓库的必需依赖，凭证和业务数据绝不可提交或写入日志。
> - API 以 `internal/api/server.go` 路由表和 `docs/openapi.yaml` 为准，在线文档为 `/api/docs`。不要另维护容易漂移的手工端点清单。

## 1. 项目定位

scanfix 是 VOD-SCAN 扫描修复协作平台，把以下流程搬到线上：

**拉取扫描分支 → 解析并展示产物 → 开发/测试确认 → 修复 commit/PR 聚合与 AI 预审 → 修复轮次与测试复核 → 验证测试集 → 原库 PR 与原库测试闭环 → 项目验收与反馈复核 → 待办、统计和 Excel/附件导出。**

外部仓库关系必须先分清：

- 原始仓 **A**：如 `gitcode.com/EXAMPLE-RN/...`，最终接收修复 PR。
- 备份私仓 **B**：`gitcode.com/example-scan` 组织下的扫描输入，含扫描产物和开发修复 commit；平台只主动 mirror/fetch B，对 A 的 PR 通过 GitCode API 拉取。
- 自动发现当前按项目约定把 `upstream_repo_url` 登记为扫描仓地址，fork 父仓只辅助推断类型；存量 A 地址备份不随公开仓库发布。不要擅自改回旧推导规则。
- VOD-SCAN：本机通常位于 `/Users/maintainer/Documents/GitHub/VOD-SCAN/`，是产物生产工具；对本项目是**只读外部依赖，不要修改它**。
- 技术底座来自姊妹工程 `../sister-platform`，但业务模型和权限已经独立演进，不要直接照搬旧代码。

当前主要能力包括：五类产物及复核台账/报告解析、四类条目确认、用例转问题/关联问题、跨批次修复组、PR 驱动修复组、pi agent AI 预审与 AI 同修复并组、修复轮次、图片附件、验证测试集、PR 白名单自动拉取、人员别名、供应商隔离、状态驱动待办、过程漏斗/成员产出统计、项目验收、验收反馈复核，以及同步 Excel 和异步含图导出。早期“问题族”功能已于迁移 0022 删除，跨版本折叠职责归修复组，不要重新引入问题族。

## 2. 技术栈、配置与运行架构

### 技术栈

- 单 Go 二进制，module 为 `scanfix`，`go.mod` 指定 **Go 1.26.4**。
- HTTP 使用标准库 `net/http` 和 Go 1.22+ 的 method/path 路由，无 Web 框架、无 ORM。
- SQLite 使用 `modernc.org/sqlite` 纯 Go 驱动，WAL、外键、`busy_timeout=10s`、`_txlock=immediate`，可 `CGO_ENABLED=0` 交叉编译。
- 前端是原生 HTML/CSS/JavaScript 单页应用，无 npm 依赖、无前端构建链；`webfs.go` 通过 `go:embed` 内嵌 `web/` 和 `docs/openapi.yaml`。
- `go.mod` 当前有 5 个直接依赖：SQLite、UUID、excelize、`x/crypto`（bcrypt）、`x/image`。新增依赖前先确认标准库或现有依赖不能完成，不要凭常见框架经验假设依赖已存在。
- 本项目没有 `pyproject.toml`、`Cargo.toml`，也**没有且不应生成 `package.json`/`package-lock.json`**；Python 只用于 E2E/脚本，Node 测试只使用内置模块。

### 关键配置文件

- `go.mod` / `go.sum`：Go 工具链与依赖版本。
- `config.example.json`：完整、可提交的配置样例；复制为 `config.json` 后使用。
- `config.json`：本地/生产明文凭证，已被 `.gitignore` 排除，必须 `chmod 600`，不得提交、打入二进制或写入日志。
- `internal/db/schema.sql`：全新库的权威 DDL；`internal/db/migrations.go`：存量库的版本化迁移。
- `.github/workflows/ci.yml` / `e2e-nightly.yml`：CI 与夜间回归的真实门禁定义。
- `build-linux.sh` / `build-linux.ps1`：交叉编译和部署；`deploy/systemd/`、`deploy/nginx/`：服务与反向代理样例。
- `.gitignore`：排除配置、数据库、备份、运行产物、部署私钥、本地资料及误生成的 Node 清单。

`config.example.json` 的配置段：

- `server`：监听地址、DB/备份路径、备份周期与保留数、审计归档（`audit_archive_dir` 默认 `<db目录>/audit-archive`、`audit_hot_days` 默认 30、`audit_auto_run` 默认 true；**归档目录不在主库 `app-*.db` 快照内，但 `backup.RunOnce`（每日定时与手动「立即备份」）已用只读 `VACUUM INTO` 把归档库镜像到 `backups/audit-archive/`（原子改名、0600，子目录不进 `List` 也不参与 `prune`/cron 清理）；仍建议定期异地冷备到 Mars**）、会话 TTL、日志、TLS 和 HTTP→HTTPS 跳转。
- `users`：**仅当 DB `users` 表为空时**作为启动种子，密码当场 bcrypt 哈希入库；已有账号后此段不再生效，可删除。日常账号管理走 admin 页面或账号 API。
- `tokens`：我方运维自动化 token，role 必须为 `admin`，不走 DB 用户停用/改密语义。
- `git`：GitCode 用户名/token、mirror 目录、partial clone 的 `blob_filter`（默认 `blob:limit=1m`，`off` 禁用）。
- `sync`：周期/每日定点同步、单轮超时、并发、commit 排除与作者白名单、全分支增量、PR 自动拉取与归组、组织自动发现。**PR 独立定时拉取 `pr_pull_times`**（HH:MM 列表，空=仅随全量同步；样例为 08:05~22:05 每小时一次，与全量同步 02:30 解耦）。
- `opencode`：历史名称保留；实际可配置多个 pi/opencode CLI 后端，支持 `fallback` 或 `roundrobin`。样例与生产均为 `volceapi` 单后端（`deepseek-v4.1-flash`，走 pi CLI；`kimi-for-coding` 模型已于 12-18 退休移除）。生产服务器 pi 1.11.0 + Node v22.24.0，provider `volceapi`（`anthropic-messages`）在 `/home/admin/.pi/agent/models.json` 配置。
- `aggregate`：commit 修复组的时间窗、文件 Jaccard 和标题相似度阈值，默认 72h / 0.5 / 0.7。

### 启动与后台任务

`cmd/server/main.go` 是装配入口，顺序为：

1. `config.Load` 读取并校验配置。
2. `db.Open` 建目录、启用 SQLite 参数、执行 schema，并应用未登记迁移；每条待应用迁移前尝试 `VACUUM INTO` 快照。
3. 重置进程重启前遗留的预审/同步中状态；必要时迁入账号种子，并拒绝在无可用账号时启动。
4. 创建 store/auth/backup，启动定时 `VACUUM INTO` 备份（写临时目录后原子 rename，互斥串行；启动延迟 2 分钟后按最新常规 `app-*.db` mtime+周期精确排程，超期/缺失立即补跑、失败 15 分钟重试，避免 NewTicker 被重启清零导致备份断档）。
5. 装配 git mirror 同步器、parser、commit 聚合器、pi 预审器；全量顺序为 **存量库同步更新 mirror → `DiscoverBatches` 自动发现 → 新批次库当轮补同步 → 末尾 PR 拉取/AI 并组（AfterSync）**，另有 PR 独立时点调度。
6. 创建 API/SPA server；创建并注入 `exporttask.Worker`，恢复/清理导出任务并启动单 worker 队列。
7. 按需准备自签名 TLS 证书，启动 HTTP/HTTPS 和可选跳转端口；收到信号后优雅关闭。

HTTP 中间件还提供安全响应头、请求 ID、访问日志、gzip、panic 兜底，以及任意非 GET/HEAD/OPTIONS 请求后的待办与统计缓存失效。服务设置 ReadHeader/Read/Idle 超时，但不设 WriteTimeout，以免截断大导出。

运行时数据默认在 `data/app.db`、`data/repos/`、`data/uploads/`、`data/exports/`，备份在 `backups/`。这些目录均不应提交。

## 3. 代码组织与模块职责

```text
cmd/server/main.go          进程装配、后台任务接线、HTTP/TLS、优雅退出
webfs.go                    go:embed 前端和 OpenAPI 规范
internal/config/            JSON 配置结构、默认值、校验、后端策略解析
internal/db/                schema.sql、数据库打开、append-only 迁移与迁移前快照
internal/store/             纯 SQL 数据访问；库/批次/条目/修复组/PR/账号/权限范围/验收/待办/导出/统计等
internal/auth/              cookie + Bearer/X-API-Token 会话、DB 用户回查、角色与库写权限
internal/api/               路由、中间件、权限策略、各业务 handler、含图工作簿、Swagger 文档、SPA 回退
internal/gitfetch/          B 仓 mirror、产物批读、commit 识别、同步调度、组织自动发现
internal/parser/            whitebox/bugdemo/blackbox/graybox/testsuite、复核台账和报告解析
internal/aggregate/         commit 相似度计算与增量修复组聚合
internal/precheck/          pi CLI 异步预审、多后端降级/轮换、AI 同修复并组与缓存
internal/prsync/            A 仓 PR 白名单拉取、PR 驱动建组、PR 归属和组联动
internal/exporttask/        附件 ZIP/含图 Excel 的持久化任务队列、单 worker、取消/重试/过期清理
internal/backup/            定时 VACUUM INTO、备份列举与保留数裁剪
internal/tlscert/           自签名证书 SAN 生成与复用
web/                        index.html + css/app.css + js/app.js + js/export-tasks.js；本地 Swagger UI vendor 文件
scripts/                    播种、覆盖率棘轮、增量测试门禁、覆盖率报告
test/                       前端 node:test 测试与语句/分支覆盖率基线
test-report/                Playwright + API 的 E2E；README/results.json 等是生成报告
docs/                       设计、权限、PR 修复组规范、OpenAPI、前端原型
deploy/                     systemd 与 nginx 配置样例
```

补充约定：

- `internal/api/policy.go` 集中对象到库归属解析、读写权限门、多对象同库校验和越权审计；新增业务端点不能只做前端按钮隐藏。
- `internal/store/scope.go` 的 `LibScope` 负责集合可见集过滤；供应商零库必须得到空集（SQL 恒假），不能退化成全量。
- `web/js/app.js` 是大型浏览器全局脚本，hash 路由覆盖工作台、批次六 tab、问题/用例详情、问题总表、修复组、测试集、PR、项目验收、待办、统计、平台配置、admin、账号、审计等页面；`web/js/export-tasks.js` 在 app.js 前加载，负责导出选择、任务页和可独立测试的纯函数。
- 前端改动后必须重新 `go build`/重启进程，并强刷浏览器；仅修改磁盘上的 `web/` 不会改变已运行二进制里的资源。

## 4. 核心域模型与业务不变量

当前 schema 有 **32 张表**（`schema.sql` 建 32 张，含 `schema_migrations` 台账、`audit_log`、`auth_sessions` 登录会话表），迁移注册表最新为 **0045_auth_sessions**（0042~0044 为索引优化迁移）。结构关系速查：

```text
libraries（A/B 仓、类型、标签、dev/test owner、reviewer、pkg、vendor_id、default_batch_id）
 └─ scan_batches（库×扫描分支；base_branch/product_path/baseline_sha/pushed_by）
     ├─ whitebox_findings / whitebox_demos / blackbox_cases / graybox_cases
     │   ├─ case_issue_links（三类用例 ↔ 白盒问题，对称 M:N）
     │   ├─ fix_rounds（多态挂载四类条目，多轮修复与测试复核）
     │   └─ attachments（四类条目、fix_round 或 feedback_message 的图片元数据）
     ├─ whitebox_review_ledger / batch_reports
     ├─ test_suites → test_suite_cases
     └─ fix_commits → fix_groups
                       └─ fix_links（group/commit ↔ 四类条目）
upstream_prs → fix_groups
users / vendors / account_requests / user_aliases / app_settings / todo_items
library_acceptances（1:1）/ acceptance_issues（N:1）—— 项目验收，均挂库
feedback_threads → feedback_messages —— 库/验收问题反馈
export_tasks / ai_merge_verdicts / audit_log / schema_migrations
```

必须保持的业务口径：

- **有效问题唯一口径是 `whitebox_findings.dev_verdict='是问题'`**。白盒问题只由开发确认，测试确认接口已下线；DB 的 test 列仅保留历史数据。`非问题` 进入非问题关闭。
- 三类用例保留开发/测试双列。用例不通过可关联既有问题，或转出 `problem_type='case_found'` 的新问题；转出问题使用批次内 `P-NNN` 编号。
- `case_issue_links.role`：`source`=转出，`related`=关联；允许一转多及两种角色共存，只防同用例+同问题+同角色重复。该表无 `deleted_at`，批次级联删除时直接 DELETE。
- 修复轮次 `fix_type` 为 `lib`/`用例`/`无需修复`/`未修复`。编辑已复核轮次会重置为“待测试复核”；测试只复核最新一轮。问题最新轮次会反哺综合状态。
- 修复组有两个来源：`commit` 组由 B 仓修复 commit 按作者+时间窗+标题/文件相似度聚合；`pr` 组由 A 仓 PR 驱动。`sync.commit_scan` 默认关，`sync.pr_grouping` 默认开。
- 组级 `fix_links` 被组内 commit 继承，单 commit 可覆盖。PR 组天然可以没有 `fix_commits`，详情应展示 PR 卡而不是误报“组内暂无 commit”；清理空组时必须排除仍存活的 PR 驱动组。
- PR 状态只对应 GitCode 三态：评审中/已合入/已关闭，不再有人工“被拒”。merged 可使组修复完成，closed 回到修复中；原库测试不通过会回退问题和关联组，其他重开由开发手动执行。
- 删除 PR 时，若组内无其他存活 PR：未确认组连组软删，已确认组回退修复中，并记录审计。
- 白盒 L0/L1/L2 来自开发人工选择的 `dev_severity`，不是 Finding 原始字段；黑盒 level 才是扫描产物字段。
- 删库/删批必须走 `store.cascadeDeleteBatches` 所在单事务级联软删，覆盖轮次、附件、链接、验收、反馈等子数据；删除默认验收批次会把 `libraries.default_batch_id` 置空。
- 统计归因存业务表 `*_by/*_at`，不能依赖可清理的审计表；自动拉取 PR 的“录入产出”归 PR 作者；成员统计支持开发/测试/双角色视图。统计页四个漏斗、成员产出、按库矩阵共用归属方/类型/标签/开发/测试责任人筛选，后端与原可见库求交集，空匹配返回零统计；Excel 导出仍只按原归属方口径。工作台进度用条件聚合（问题一次、每类用例一次）。进度/概览/漏斗/成员统计及**项目验收主列表 `/api/acceptance`**有 API 5 秒短缓存（scope+筛选为 key；`cachedValue` 带 single-flight），业务写后主动失效，重算正常时后台直写最多延迟 5 秒；重算失败/超时（10s）时降级返回同代次旧缓存并刷新服务时间，但距原始成功加载超过 5 分钟（`responseCacheMaxStale`）或发生业务写失效（清 map+epoch++）则不再兜底。改统计逻辑时注意缓存语义。
- **待办功能已于 2026-12-25 从产品入口下线（代码暂留）**：移除侧栏「待办事项」导航（`data-nav=todos`/`navTodoBadge`）与顶栏铃铛（`todoBell`/`bellTodoBadge`/`toggleTodoPanel` 按钮），`#/todos` 路由经 `location.replace('#/dash')` 替换历史项重定向到 `#/dash`；前端不再调用任何 `/api/todos*`（`refreshTodoBadge` 函数名保留但改为只请求 `/api/export-tasks` 的 `ready` 字段维护「导出任务」角标 `navExportBadge`，导出任务页直接调 `updateExportBadge(d.ready)` 复用列表响应不重复拉取）；`main.go` 不再启动 `StartResolvedTodoPruner`，待办计算/重算不再运行（后端 `/api/todos*` 路由与 store/handler 代码、测试暂时保留未删）。下述待办机制仅为保留代码说明：状态驱动，**无定时任务、读时重算**，失败降级读物化 `todo_items` 表；业务写后调用 `InvalidateTodoCache`（仅清内存 map，不占 DB）。**归属=库开发/测试责任人，未指派或无法匹配活跃账号的库完全不产生普通待办（不兜底）**。生效类型 D2 修复未启动 / D3 用例开发确认 / D4 修复组待确认 / D5 复核失败 / D6 原库回退 / T1 用例待执行 / T2 轮次待复核 / R1 PR 待评审（reviewer 未指派归 admin）/ R2 账号申请，以及反馈 F1/F2；D1/T3/R3/A1 已裁剪、存量自动消除，勿重新引入。读端点强制本人；admin 可调 `/api/admin/todos/run` 手动全量补算。`RefreshUserTodos` 按当前用户归属库在 SQL 过滤生成候选（`todoCandidates(..., onlyUser)`，只回传本人相关行与本人有效问题的链；`onlyUser=""` 为 admin 全量 `ComputeTodos`），量大类型下推库过滤，R2/F1/F2 小集合留在 Go 侧过滤；**传给 `applyTodoType` 前必须按 `c.username==username` 兜底过滤本人**（R2/F1/F2 未下推 SQL，混入他人 username 会撞 `dedup_key` 唯一索引）。链加载 `loadChainsBatch` 最新 PR 用预建「组→最新 PR」map 查，**禁止按问题循环全量 PR（O(N×M) 曾单次吃 1.5s CPU，同时拖慢漏斗）**。本人读时重算的归属解析器（别名表）与库信息由 `loadTodoBaseLocked` 做 5s 只读快照共享（随 `todoFresh` 同步失效；**`ComputeTodos` 全量补算不用快照，每次实时取最新库归属**），别名查询在 `newTodoAssigner` 内一条 SQL 批量取最新（不再逐用户调 `UserDisplayName` 全表扫 `account_requests`）；R1 统一排除已软删库上的孤儿 PR。先在库外读快照算差集，**无增/改/消不开写事务**；`last_seen_at` 最多每小时刷新一次，标题/链接/状态变化仍立即写；写锁冲突经 `store.RetryBusy` 做 2 次尝试退避重试（仅包整体回滚的单事务）。`resolved` 行仅作近 7 天留痕（对齐前端「保留 7 天」口径，`summary.TodayDone` 只算今日），由 `StartResolvedTodoPruner` 后台协程启动延迟 30s 后及每小时分批异步删除（`PruneResolvedTodosBatch`，单批 5000 行、批间 100ms 停顿、仅删 `status='resolved' AND resolved_at>0` 超期行，索引 `idx_todo_resolved_at` 在 0044），绝不删 `open` 行；清理存量不要塞进启动迁移里做长事务。
- 项目验收（`internal/store/acceptance.go`，迁移 0034+0035+0036+0041，设计见本机 `todo/20261104-acceptance.md`）：库验收状态（`library_acceptances` 1:1，三态 未验收/通过/不通过）与验收问题（`acceptance_issues`）均挂**库**不挂批次。**编辑=admin/我方 test（`canManageAcceptance`，不走 CanWriteLibrary）；vendor_admin 本方库只读；vendor dev/test 也只读本方库并可导出，无编辑按钮、写仍 403**。置「通过」自动记验收人/时间，改回其他态清空；已通过的库仍可记录问题或打回。问题闭环不单独记人/时间（闭环变化即刷 updated_at/updated_by）。问题带 `issue_type`（交付件问题/用例问题）；用例问题另带分支/demo/用例编号，均存文本，批次删除不影响历史，最终类型非用例问题时后端自动清空三者。**验收判定 `verdict=是问题|非问题`、理由 `verdict_note`**：非问题理由必填并自动 `closed=1`，改回是问题自动 `closed=0`；非问题不计入问题总数、未闭环数和验收阻塞，但列表全部展示。非问题行只保留编辑/删除，所有改判经编辑表单完成，不另设按钮。admin 可批量指派测试验收人（`assignee`），指派独立于验收动作；「验收人」统一口径为指派优先、回退实际验收人。默认验收批次属库元数据，在「库与批次」页人工确认；未设置时前端按 确认数>批次日期>四类完整 挑显示候选并提示未确认。验收页主列表库为行，钻取 `#/acceptance/{libId}`，首次进入默认筛选标签「第一批」；导出行=库×问题，无问题库补空行。
- 验收反馈与复核（`internal/store/feedback.go`，迁移 0037，设计文档不随公开仓库发布）：统一叫「反馈」，对象为库/验收问题；库级列表只含未关联问题的综合反馈，问题关联反馈只在对应问题详情展示。主题按最新更新时间降序，`feedback_no` 为库内创建序号。供应商对应责任人、vendor_admin 可提交和回复，admin/我方 test 可要求补充和完成复核。状态仅 待复核/待供应商反馈/已复核，消息只追加不可编辑删除，复核不自动改验收问题闭环或库验收状态。验收问题详情路由 `#/acceptance/{libId}/issues/{issueId}`；反馈图片用 `owner_type='feedback_message'`。F1=待复核（仅 admin/平台 test，动态读 指派的平台验收人→实际平台验收人→admin，历史反馈随改派迁移，**禁止回退供应商 test_owner**）；F2=待供应商补充（最近供应商作者→按作者角色回退库 dev/test 责任人→本方管理员）。创建/回复/复核审计必须带正文与关联对象。

## 5. 同步、修复组与 AI

- mirror 按**仓 URL slug**共享，不按库名；同仓多子库删库时有共享守卫。读取产物不 checkout，优先 `git cat-file --batch`，协议异常降级单次 `git show`。
- partial clone 默认不落地大于 1M 的 blob，读取时按需回源；存量全量 mirror 可自动重克隆迁移。Git 凭证和 URL 日志必须 redact。
- commit 识别包括产物基线、作者黑/白名单、message 前缀黑名单、纯产物目录/元文件排除、`--no-merges`；非 ASCII 路径必须经 `unquoteGitPath` 解码。
- `sync.all_branches` 默认开，收集登记扫描分支之外的增量修复，SHA 全库去重；`sync.daily_time` 非空时替代周期 interval，手动同步不受影响。
- 手动全量「立即同步」必须二次确认；库列表支持多选后「同步选中」，`POST /api/libraries/sync` 在一个任务内逐库串行并记录 `library_batch` 进度。全量、手动单库与批量任务启动互斥，**手动单库和批量任务也全局串行**（409，不排队），防止多个 force 重解析任务打满 SQLite 写锁。批量内单库失败继续后续，不得并发调用单库接口。四类产物/台账/测试集 upsert + prune 在**单事务原子提交**（不拆小事务），内容未变化的活行跳过 UPDATE，prune 用 `json_each(?)` 传键集规避 SQLite 变量上限；事务内 `batchAliveTx` 发现批次已软删时返回哨兵错误 `store.ErrBatchDeleted`，`ParseBatch` 收到后立即终止本批剩余类别。`ParseBatch` 上游类别失败时跳过依赖它的 Demo/测试集写入（测试集保留上一版完整数据，批次标 failed 下轮重试）。入库 upsert 经 `store.RetryBusy`（2 次尝试）吸收 BUSY；API `writeErr` 将锁错误统一映射为 **503「数据库正忙，请稍后重试」**。同步收尾 `finish` 用独立 25s ctx + `RetryBusy` 落库防卡 `syncing`，`failBatches` 单条批量 UPDATE 一次落库，`RunOnce` 汇总库级错误。前端按钮仅做状态提示，互斥以 `Syncer.taskMu` 为准。
- commit 修复组默认同作者、72h 窗口，标题包含/编辑距离相似度 ≥0.7 或文件 Jaccard ≥0.5；已完成组不再聚合。
- pi 预审异步执行，全局串行、同库 debounce；输出容错解析为 `fix_links source=ai`。失败/超时/登录过期必须降级为人工确认，不能阻塞同步。
- AI 同修复并组处理未完成 PR 组；判定缓存按组 id 字典序归一，`pair_state` 由双方 `updated_at` 组成，判否也缓存。手动端点和同步末尾自动任务共用互斥。
- PR 自动拉取支持作者白名单、滚动天数和 PR 归组；人工录入仍保留，标题/目标分支留空时可从 GitCode 补全。PR URL 的 `/pulls/` 与 `/merge_requests/` 形态需归一，避免双行。
- 库/批次注册支持手动、自动发现、人工确认三通道。**自动发现时序（2026-12-24 起）**：全量 `RunOnce` 先同步已登记库（更新 mirror）→ `DiscoverBatches` 自动发现（已登记库第②步读本地 mirror refs，必须在 `m.Update` 后才能看到新推分支；独立 `discoverSyncBudget` 10 分钟子超时隔离慢 API，失败/超时仅记日志且**不取消外层 ctx**）→ 对返回的库 IDs 里仍为 `pending` 的批次直接调 `syncBatch` **当轮补同步**（复用主轮已更新 mirror，不重跑老 `ok`/已失败批次、不二次 `m.Update` 连坐老批次；只同步 pending 批次，mirror 拉取失败只标这批 `pending` 为 failed）→ 最后 `AfterSync`（PR 拉取/AI 并组）。这样既解决新分支 `pending` 挂一天，又不会让自动发现慢/失败饿死存量库或挤掉 `AfterSync`。手动单库/多选批量同步只跑指定库，不触发自动发现。自动发现只登记组织内带合法结尾 MMDD 日期的分支，**排除前缀 `APP_` 的应用工程分支**；多包拆分由真实包目录、分支 token 和 `.ohos-scan` 是否存在共同判断。`auto_registered=1` 表示待确认，编辑保存即确认；确认前仍可同步解析，未确认自动批次可回填推断元数据，人工确认后不再覆盖。

## 6. VOD-SCAN 产物解析与导出约定

所有产物都可能整类缺失，parser 必须容错，单类失败不能拖垮整个批次。多包仓有两类模型：Flutter 多包仓用批次 `product_path` 指向包目录；SDK samples 型仓按包拆子库（`libraries.pkg`），共享 mirror。上游组织可辅助判断 rn/flutter/sdk 类型。

主要输入：

- **白盒问题**：优先 `.ohos-scan/review/current/manifest.json`，只用其中 `review_run_id` 拼相对路径 `review/runs/<id>/`，再读 `stages/review-findings.json` 和 `stages/findings/review-finding-*.json`；crash/malfunction/fault-analysis 的 findings index 作兜底（每个扫描器取最新 run、按 id 去重）。fault-analysis 单条的 `fault_pattern` 回填问题类别、`actual_behavior` 回填描述；缺失 `problem_type` 时不得把目录名写成非法枚举。扫描机绝对路径不能直接使用。
- Finding 单条含 `defect_kind`、`checklist_category`、`primary_location`、症状/预期/实际、`root_cause+call_chain`、`verification`、`fix_plan`；复核后的 `evidence_level` 在 `_review` 子对象。Finding id 两位/三位编号混用，不要自行规整。
- **白盒 Demo**：仓库根 `bug_demo/`，兼容 `bug-demo-cases/index.json + items/*.json`、`data/testCases.ts + chunk_*.ts`、单文件 `data/cases.ts`、`src/whiteboxCases.ts`、`src/cases/caseMeta.ts`。key 为 `BUG-DEMO-{problem_type}-{finding_id}`。HAP 可在 `bug_demo/` 或 `outputs/`，排除 `.bug_demo.building-*`。
- **黑盒**：`.ohos-scan/test-cases.json`（suite→modules→test_cases）和 `demo-gen.json`。`statistics.wiredCases` 是计数，不是列表。
- **灰盒**：优先 `.ohos-scan/graybox-cases.json`，再以 `graybox-report.md` 的四列表格行兜底；没有表格就留空，不解析格式各异且脆弱的 `ohos_graybox` TS。
- **复核台账/报告**：`review-ledger.json` 和四份 Markdown 报告原文分别入库。
- **验证测试集**：开发提交仓库根 `fix_verify/test-cases.json`，`related` 声明关联；平台提供模板、解析展示，产物内容只读，验证结果由平台列记录。

其他注意事项：

- 手工登记批次的框架版本/批次日期由 admin 标注；自动发现可以对**未确认**批次按现有规则推断并回填版本、日期和基础分支，基础分支必须验证真实存在。不要把某套分支命名规则扩散成新的业务硬编码。
- VOD-SCAN chore 提交通过 `sync.exclude_prefixes`/`exclude_authors` 排除。修复判定的纯产物路径必须完整覆盖 `.ohos-scan/`、`outputs/`、`bug_demo/`、`example_scan/`、`ohos_graybox/`、`signed-hap/`、`fixed-hap/`、`fix_verify/`、`.bug_demo.building-`，以及仅改 `.gitattributes`/`.gitignore` 的元文件提交。
- 灰盒兜底行的 `raw` 可能是 Markdown/TS 而非 JSON；所有 `json_extract(raw,...)` 查询必须先用 `json_valid(raw)` 守卫。
- Excel 表头与列序以 `internal/api/export_handlers.go` 的 `*Headers` 常量及对应测试为准，不要沿用旧的固定列数。批次全量导出是单工作簿 5 sheet；demo/灰盒独立导出会补库名、扫描批次、归属方上下文。
- **直接下载的 Excel 均为纯数据；含图片 Excel 和附件 ZIP 只允许经 `export_tasks` 异步生成**（迁移 0038+0039+0040，`output_type=zip|xlsx`），共用 `internal/exporttask` 单 worker，任务页 `#/exports`，设计见本机 `todo/20261109-export-tasks.md`。任务快照必须完整保存 `LibScope{Scoped,IDs}`，空供应商可见集绝不能退化为全量；下载时重验当前权限，产物 7 天过期。本人首次下载写 `downloaded_at` 并清除导航提醒，admin 代下载不清创建人提醒；任务可重复下载并保留至过期。编译状态目前不在前端展示，但 DB 字段、解析和导出契约仍保留。

## 7. 权限与安全约定

权限体系为两阵营七种角色：我方 `admin/viewer/dev/test`，供应商 `vendor_admin/dev/test`。`libraries.vendor_id=NULL` 表示我方直管，一库最多归属一家供应商。

执行层次不能缺：

1. 路由角色门（如 `adminOnly`）及 handler 内开发/测试角色门；
2. 对象写门：`resolveScope` + `CanWriteLibrary`，写越权 403 并记 `authz_deny`；
3. 集合过滤：`store.LibScope` 可见集与请求参数求交；详情越权返回 404，避免泄露对象是否存在。

`viewer` 全站只读，但可按设计查看 admin/账号/审计等只读页面和备份列表，备份下载仍仅 admin。`vendor_admin` 可管理本方账号、名册和责任人，同时具备开发/测试确认能力。行级 `writable` 由后端下发，前端结合角色控制展示；`dual_libs` 是库级双责任人豁免，login/me 必须统一返回。项目验收是独立权限门，不要误套普通库写权限。

安全细则：

- UI 使用 HttpOnly、SameSite=Lax cookie，HTTPS 或反向代理声明 `X-Forwarded-Proto=https` 时加 Secure；自动化用 `Authorization: Bearer` 或 `X-API-Token`。
- 会话持久化在 SQLite `auth_sessions` 表（只存 token 的 SHA-256 哈希 + Unix 秒 `expires_at`）并以内存 map 做缓存：内存未命中（重启后）查表恢复、登出/停用/过期同步删表，重启不掉登录；滑动续期节流 5 分钟回写一次 DB。每请求回查 DB 用户，停用/改角色即时生效。首登强制改密时只放行 me/logout/change-password。
- 部署升级前端过渡态：`api()` 遇到连接失败（fetch 抛错）或「无 JSON `error` 字段」的 502/503/504（代理网关错误页等）时进入 `waitForServiceReady`（单飞共享一次循环，非破坏性 `#upgradeMask` 遮罩，不销毁 DOM、不动表单），轮询免登录 `/api/health`；恢复后 **GET 幂等自动重试、非 GET 写请求绝不自动重放**（抛 `err.transient`，提示内容已保留让用户手动重试保存）。**带 JSON `{error}` 的业务 502/503（如 `SQLITE_BUSY` 的「数据库正忙」、上游拉取失败、服务未启用）必须原样报错、不弹遮罩、不重试**。重启会话保留依赖 `auth_sessions` 已落库。
- DB 只存用户密码 bcrypt 哈希；GitCode token、运维 token 等明文凭据留在 config，不落业务表。
- 所有 SQL 参数化，排序字段使用白名单；动态表名只能来自代码内固定映射。
- 输出 HTML 用 `esc()`，URL 用 `safeUrl()`；不要把不可信字符串直接拼进 HTML/onclick。
- 附件仅从文件头识别 JPEG/PNG/GIF，单文件 ≤10MB，**不收 WebP**（excelize 嵌图不兼容）。文件以 UUID 名称存 `data/uploads/`，存储名不外发，读取也需库可见性校验；删除是 DB 软删，磁盘文件保留。
- 导出任务列表/操作按本人隔离，admin 可管理全部；下载除所有权校验外还要重验当前可见范围，不能仅凭历史任务快照放行。
- 公网必须 HTTPS。自签证书按 `tls_hosts` 和本机 IP 生成 SAN，换 IP/主机后需重签。

## 8. 本地开发、构建与测试

### 启动与演示数据

```bash
cp config.example.json config.json
# 修改账号、token、GitCode 凭证；本地保持 server.tls_enabled=false
chmod 600 config.json
go run ./cmd/server -config config.json
# http://localhost:8081；样例种子 admin/dev1/test1 密码均为 123456
```

服务首次启动后再运行 `./scripts/seed-demo.sh [db路径]` 可幂等注入 2 库/3 批次及各类演示数据；需要本地 `sqlite3`，**仅限本地，禁止用于生产**。

### 常规检查

```bash
gofmt -w <改动的 Go 文件>
go vet ./...
go build ./...
go test ./...
./scripts/check-diff-tests.sh --worktree
node --test 'test/**/*.test.js'
```

- Go 测试使用内存/临时 SQLite、临时 git 仓库和 httptest，覆盖 store、parser、api/policy、gitfetch、aggregate、precheck、prsync、exporttask、迁移重放等。改业务逻辑必须补或更新邻近测试。
- 前端测试分两类：`test/frontend_pure.test.js` 通过 `node:vm` 从真实 `web/js/app.js` 抽取函数执行，不维护复制实现，修改函数声明形态时同步检查抽取器；`test/export_tasks.test.js` 直接加载 `web/js/export-tasks.js` 暴露的纯函数。
- 增量测试门禁：改非测试 Go 文件必须带 `*_test.go` 改动；改 `web/js/`、`web/css/` 或 `web/index.html` 必须带 `test/*.js` 或 `test-report/e2e.py` 改动。纯文档/配置/脚本豁免，紧急例外可在 commit message 加 `[no-test]`，不要滥用。
- **禁止自动 git commit**；只有用户明确要求提交时才提交。

### 覆盖率

```bash
./scripts/check-coverage.sh          # go test -race + 总语句覆盖率棘轮
./scripts/check-branch-coverage.sh   # gobco 条件真假双侧覆盖棘轮，较慢
./scripts/coverage-report.sh         # 本地 HTML 逐行报告
```
- 测试维护原则：**优先复用改造已有测试文件/测试函数（用子测试覆盖新分支），不盲目堆新增测试函数数量**；确需新断言时先挂到现有同类测试下。

基线分别在 `test/coverage-baseline.txt` 和 `test/branch-coverage-baseline.txt`，只升不降；提升后应手动更新基线并随代码提交。分支覆盖脚本会 `go run github.com/rillig/gobco@latest`，需要可用网络/模块缓存和 Python 3。

### 全量 E2E

E2E 需要 Python 3.11+、Playwright Chromium，以及一个监听 `SCANFIX_BASE`（默认 `http://localhost:8082`）的独立测试服务：

```bash
python3 -m pip install playwright
python3 -m playwright install chromium
SCANFIX_BASE=http://localhost:8082 python3 test-report/e2e.py
```

脚本通过 API 自播种最小账号/供应商/库/批次夹具，Playwright 做真实 UI 点击并用 API 断言；产物类数据不存在时相关场景会 SKIP。它会写入、还原或清理测试数据，**不要指向生产环境**。报告自动覆盖写入 `test-report/README.md` 和 `test-report/results.json`，当前规模与结果以最新报告为准。

另有 `test-report/export_tasks_e2e.py` 专门验证纯表格、附件 ZIP、含图片 Excel 和任务页。它固定访问 `http://127.0.0.1:8082`，依赖 `export-demo-batch` 及三类图片附件的专用夹具，**不是全新空库可直接运行的通用套件**，也未接入 nightly；运行后会在 `test-report/` 留下截图、工作簿、ZIP 和 `export-e2e-results.json`，需按任务需要清理。

### CI

- `ci.yml`：main push 与所有 PR 必跑增量 gofmt、增量测试门禁、vet、本机+linux/amd64 build、race 测试与语句覆盖棘轮、前端 node 测试；Codecov 上传失败不挡门禁。
- `e2e-nightly.yml`：北京时间每晚 02:17 在全新空库起服务，跑分支覆盖棘轮和全量 E2E，上传 14 天 artifact；不挡合入，但失败后必须处理。
- main 未启用平台分支保护，依赖 CI 红绿约束；CI 红了不能带着失败继续合入。

## 9. 前端与代码风格约定

- Go 使用标准库和现有包结构，store 保持纯 SQL；遵循周边命名、错误处理与中文日志/注释风格，新 Go 文件必须 gofmt。
- 确认交互采用页面内联：详情页右侧吸顶面板、上一条/下一条连续确认；表单和管理操作才用弹窗。输入后标脏，跳页前用 `navGuard` 提醒未保存。
- 蓝色 `.link` 是详情入口，表格行本身不可点；批次统一展示 `branch_name`。列表采用列定义驱动、列配置 localStorage、多选筛选和分页；后端排序必须走白名单。
- JS 字符串嵌入 `onclick` 必须用 `jsStr()`（JS 转义后再 HTML 转义），包括换行；只用 `esc()` 会被属性解码还原并破坏脚本。
- 多接口数据先 `Promise.all` 取齐再渲染，避免模板引用后声明 const 导致 TDZ。`renderInto` 用序号防慢请求覆盖新页面；原地刷新用 `reloadKeepScroll(() => pageXxx())`，不要直接传已执行 promise。
- 固定列表格需同时设置 `table-layout:fixed`、显式列宽和 `table{width:100%}`。按钮列不要挂 `.mono`。
- **表格列默认只展示一个主字段**：新增/修改列不得擅自堆叠版本、时间、提示、责任人、链接等附加信息；确需复合列必须由用户明确提出或沿用已确认设计，并分别说清主/子行折行规则。历史页面已确认的复合列不因此返工，但不得复制到未要求的新页面。
- **表格视觉改动必须做真实浏览器验收**：除纯函数/契约测试外，用现网代表性或等效极端数据检查整行高度、各列折行、长文本、相邻列挤压和横向滚动；不能只凭 HTML 断言或测试全绿判定通过。按场景覆盖长库名、多包链接、多标签、多批次等组合。
- 正文/等宽字体栈都要带 PingFang SC、Microsoft YaHei 等中文回退；等宽字体没有中文字形。
- 四类条目展示顺序统一为黑盒→灰盒→白盒用例→白盒问题。编译状态不在 UI 展示，不要仅因历史字段存在就重新加回页面。
- **展示口径变更必须同步检查所有消费方**：工作台列定义（`DASH_COLUMNS`）、`ExportLibraryRows`（库列表导出）、统计页/矩阵、其他导出。同一语义不得在两处独立拼格式而不加契约测试。已有 `test/frontend_pure.test.js` 的「工作台列 ⇄ 库列表导出 关联契约」测试钉住两边字段映射与行序，改任何一边必须同步另一边并通过该测试。

## 10. 数据库与 SQLite 铁律

任何 schema 或批量数据整形都必须同时完成：

1. 修改 `internal/db/schema.sql`，让全新库直接建成最新结构；
2. 在 `internal/db/migrations.go` 的 `migrations` 数组**末尾追加**有序、幂等迁移（已发布条目不修改、不删除、不重排）；
3. 补迁移/重放测试，并做全新库和存量库首次启动冒烟；
4. 通过 `./build-linux.sh --push --restart` 部署，生产重启时就地应用并自动尝试迁移前快照。

具体规则：

- 主键 TEXT UUID，时间列 Unix 秒；软删 `deleted_at`，自然键用部分唯一索引；**若 upsert 为软删复活故意不带 `deleted_at IS NULL` 查自然键，必须另配同列非部分普通索引（迁移 0042 `idx_*_lookup`），否则部分唯一索引不命中 → 每行全表扫描+临时排序 → 单批写锁超 120s（2026-12-23 生产 SQLITE_BUSY 实证根因）**；空值用 `nz()/nzi()` 存 NULL；`updated_at` 由触发器维护。统计 `COUNT`/`GROUP BY batch_id` 若 `deleted_at` 不在索引列中，即使命中 `WHERE deleted_at IS NULL` 的部分唯一索引也会被判为非覆盖而逐行回大表（1.66GB 库 5.5 万行 COUNT 实测 110ms）；工作台进度/验收摘要/概览统计/漏斗/成员统计统一走迁移 0043/0044 收敛的 `idx_*_stats_cov` 覆盖索引并配合 `INDEXED BY`（固定覆盖计划，防优化器因部分唯一索引预估行数偏小误选 `uq_*` 回表索引），按 `batch_id` 单遍聚合再归并，禁止改回多子查询或 JOIN 分组全扫。问题列表用两段式 rowid 分页与窄覆盖列筛选；修复组列表走预聚合 map。
- schema 先于迁移执行。被迁移 DROP/替换的列或索引必须同步从 schema 删除；依赖后加列的索引只能放迁移里，否则老库启动会先炸在 schema。
- `Up` 与迁移登记不在同一事务，因此 `Up` 必须能安全重跑（如容忍 duplicate column/no such column）。迁移前快照失败只告警、不阻断启动，不能把“已尝试快照”误当成绝对保障。
- 不要用 `--push-db/--pull-db` 做日常结构变更或数据回填，整库覆盖会丢生产增量。
- 不要设置 `MaxOpenConns(1)`：代码存在 rows 迭代中再查库的模式，单连接会自死锁。写竞争靠索引毫秒级短事务 + `busy_timeout=10s` + `_txlock=immediate` 吸收；**modernc 的 BeginTx 等锁期间不响应 ctx 取消，不要把 busy_timeout 再调回 120s**（曾导致请求卡 300s 后集体 SQLITE_BUSY）。新代码仍应避免在 rows 未关闭时查询同一 DB。
- `store.Audit` 失败只记录/忽略，不阻断主业务；越权审计按现有 `AuditLib`/`authz_deny` 模式写入。

## 11. 构建、部署与运维

```bash
./build-linux.sh                         # CGO_ENABLED=0，linux/amd64 → scanfix-linux-x86_64
./build-linux.sh --arch arm64            # linux/arm64
./build-linux.sh --push --restart        # 编译、迁移门禁、原子替换、重启远端 scanfix
./build-linux.sh --status                # 只读查看远端状态
./build-linux.sh --push-config           # 推送 .codebuddy/scanfix/config.json，需确认
./build-linux.sh --push-config --regen-cert --restart  # 换 IP/证书 SAN 后重签
```

GitHub 推送固定使用本机凭据和既有代理，不要改成直连或切换 HTTP 版本；凭据不得打印、写入 remote URL 或保存到仓库：

```bash
CRED=$(printf 'protocol=https\nhost=github.com\n\n' | git credential fill 2>/dev/null) || exit 1
USERNAME=$(printf '%s\n' "$CRED" | sed -n 's/^username=//p')
PASSWORD=$(printf '%s\n' "$CRED" | sed -n 's/^password=//p')
if [ -z "$USERNAME" ] || [ -z "$PASSWORD" ]; then echo 'GitHub 凭据不可用'; exit 1; fi
AUTH=$(printf '%s' "$USERNAME:$PASSWORD" | base64 | tr -d '\n')
GIT_TERMINAL_PROMPT=0 git -c credential.helper= \
  -c http.https://github.com/.proxy=http://127.0.0.1:7897 \
  -c https.https://github.com/.proxy=http://127.0.0.1:7897 \
  -c http.extraHeader="Authorization: Basic $AUTH" push origin main
```

- 公开仓库使用 RFC 5737 文档保留地址 `203.0.113.10/11` 代替真实服务器；实际部署必须通过 `SERVER` 显式指定。远端目录 `/opt/scanfix/`，systemd 服务 `scanfix`，运行用户 `admin`，服务端口 `:8081`。
- **生产部署以 `build-linux.sh` 为准**。`build-linux.ps1` 仍保留旧服务器默认值和不同的本地配置/私钥路径；Windows 使用时必须显式核对并覆盖参数，不能直接沿用其默认值。
- 部署私钥和生产配置默认在本机 `.codebuddy/scanfix/`，均不得提交。`--push` 前迁移门禁只读取远端 `schema_migrations` 台账并预告待应用迁移；`--skip-migration-gate` 仅用于明确需要跳过的场景。
- `--restart` 在纯代码部署中隐含 `--push`；二进制先上传 `.new` 再原子 rename。scp 后必须对齐 admin 属主，否则 SQLite WAL 可能报 readonly。
- 配置/整库推送、拉库、停服等操作有交互确认和高爆炸半径，不能替用户擅自执行。`--push-db`/`--pull-db` 只用于首次播种、灾备或明确授权的取数调试，会停服，不能作为日常发布手段。远端 sqlite3 3.26 不支持 `VACUUM INTO`，pull-db 走停服后连同 WAL/SHM 拉回再本地折叠。
- nginx 样例在 `deploy/nginx/scanfix.conf`，导出/备份下载需放宽超时；公网直连自签 HTTPS 时使用 `https://<ip>:8081`，不要用 http 打 TLS 端口。

## 12. 已知坑点速查

- macOS BSD sed 不支持 `\b`，批量替换可能静默失败；改名后必须 grep 验证残留。长文档宜分段写入并检查完整性。
- schema 报 duplicate column 时，可按 CREATE TABLE 块提取列名查重；改 schema 后必须做一次全新库和存量迁移启动冒烟。
- `git log` 的 `^ref` 排除必须放在路径分隔符 `--` 前，否则会被当成路径过滤并静默返回空；`git log --numstat` 的非 ASCII 路径要反转义。
- `store.loadChainsBatch` 这类 UNION ALL 两段都含占位符的 SQL，参数必须按段重复提供。
- Playwright 不用 `file://` 验证页面；静态原型验证可起 `python3 -m http.server`，完整 SPA 应通过 Go 服务和真实浏览器测试。
- bash `set -e` 下，`cond && cmd` 在 cond 为假时整行返回 1，可能静默终止脚本；关键流程用显式 if。
- 解析 `raw` JSON 前始终考虑非 JSON 历史数据；一行坏数据不应让整列表/导出查询失败。
