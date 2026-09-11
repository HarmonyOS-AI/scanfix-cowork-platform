# AGENTS.md — scanfix

> 供 AI 编码代理阅读，假设读者对本项目一无所知。**首次接手先读 [HANDOVER.md](HANDOVER.md)**（完整交接：背景、决策原因、现状、坑点、建议动作）。本文与 HANDOVER/记忆冲突时，裁决顺序：**用户最新指示 > `.codebuddy/memory/`（事实源）> 本文**，裁决后务必回写修正文档。**`docs/scanfix-design.md` 是唯一设计依据**（第 2 节是用户原话级需求全景，含完整流程叙述），**`docs/scanfix-prototype.html` 是前端视觉/交互基准**（浏览器直接打开可交互）。跨会话记忆在 `.codebuddy/memory/`（MEMORY.md 存长期事实，按日期日志存进展）。**文档与注释一律用中文。**

## 项目定位

VOD-SCAN 扫描修复协作平台：定时拉取私仓（gitcode.com/example-scan 组织）扫描分支，解析 `.ohos-scan/` 产物（白盒问题 / 白盒 Bug Demo / 黑盒用例 / 灰盒用例），网页上开发/测试**双角色分列**确认，跟踪修复 commit（跨版本分支自动聚合为修复组 + opencode AI 预审关联），解析验证测试集，跟踪原库 PR，直至全链路闭环。

- 上游工具 VOD-SCAN 位于 `/Users/maintainer/Documents/GitHub/VOD-SCAN/`，**只读依赖**（拉其产物），不要改动它。
- 技术底座复制自姊妹工程 `../sister-platform`（账号运维、部署门禁等平台经验可参考其 memory）。
- 原始仓 A（如 gitcode.com/EXAMPLE-RN/...）由 VOD-SCAN 复制出备份仓 B（example-scan 组织私仓）作扫描输入；开发把修复 commit 推到 B 的扫描分支，验证后 PR 回 A。**平台只拉 B**。

## 12 项关键设计决策（已与用户对齐，勿擅改）

1. 数据接入：平台主动定时 `git fetch` 私仓 mirror 解析产物（VOD-SCAN 侧零改动）
2. 「白盒demo」= 白盒线 bug-demo 阶段产物（BUG-DEMO-{key}）
3. 批次迭代：批次独立入库确认；同一问题跨批次再现按规则关联「问题族」继承共性上下文，确认状态重新走
4. 技术栈：Go + SQLite(modernc 纯 Go) + 原生 HTML/JS go:embed + 版本化迁移 + 阿里云单二进制
5. 跨版本 commit（0.72/0.77/0.82）自动聚合修复组：同作者 + 72h 窗口 + 标题/文件相似 → 组级四个多选下拉一次确认，组内各分支 commit 继承，单 commit 可覆盖（override_links）
6. AI 预审：服务器子进程调 pi agent CLI（`pi -p` 非交互），双 provider（kimi-for-coding 主 / volceapi 备，fallback 降级或 roundrobin 分路由，`opencode.backends` 可配），失败降级开发手动全选
7. 验证测试集：开发在私仓分支提交 `fix_verify/test-cases.json`（related 字段声明关联），平台解析展示、测试点选；平台提供模板下载，内容只读
8. 权限：三角色 admin/dev/test + 按库指派 dev_owner/test_owner；开发列 dev 写、测试列 test 写、admin 兼管
9. 库/批次 admin 手动注册（网页 + API 双通道）
10. 原库 PR 一期人工录入；**二期已落地白名单自动拉取**（internal/prsync + `sync.pr_auto_pull` 开关，作者白名单 `sync.pr_author_whitelist`（GitCode login）+ 滚动窗口 `sync.pr_since_days`，作者命中放开分支限制；closed→已关闭；人工录入通道保留）
11. 部署：服务器已迁移 **203.0.113.10**（老 203.0.113.11 已停用），systemd 服务 `scanfix`，路径 `/opt/scanfix/`，运行用户 admin；已装 git + node v22（/opt/node）+ pi 0.74.2（admin 用户 `~/.pi/agent/models.json` 配 kimi-for-coding 主 / volceapi 备）
12. 命名：项目 scanfix，仓库 scanfix-platform

## 技术栈与代码组织

单 Go 二进制（module `scanfix`，go 1.26.4），直接依赖仅三个：`modernc.org/sqlite`（纯 Go SQLite，WAL 模式）、`github.com/google/uuid`（主键）、`github.com/xuri/excelize/v2`（为二期 Excel 导出预留）。前端为原生 HTML/JS，经 `webfs.go` 的 `go:embed` 内嵌，**改完前端必须重新 build 重启并浏览器强刷**。无 *_test.go 测试文件，验证靠启动+接口冒烟。

```
cmd/server/main.go        装配流程：config.Load → db.Open(建库+迁移+迁移前快照) → store/auth/backup → api.NewServer → HTTP/TLS。先看这个。
webfs.go                  go:embed web/ → webui.Files（包名即 scanfix）。
internal/config/          读 config.json：server/users/tokens + git(GitCode 凭证/repos_dir)/sync(interval/concurrency/exclude_prefixes/exclude_authors/all_branches/commit_author_whitelist/pr_auto_pull/pr_author_whitelist/pr_since_days)/opencode(bin/timeout/max_entries/diff_kb/debounce_minutes/backends 多后端)/aggregate(window_hours/jaccard/title_ratio)；校验至少 1 个 admin。
internal/db/              schema.sql（15 个 CREATE TABLE：13 张业务表 + audit_log + schema_migrations，权威 DDL）+ migrations.go 版本化迁移框架。
internal/store/           纯 SQL 数据访问（13 个文件）：nz/nzi NULL 辅助、Audit、库/批次 CRUD（含级联软删）、Finding/用例/修复组/测试集/PR/问题族、ingest 自然键 upsert、export Excel 查询、Stats/漏斗、AuditLog。
internal/auth/            三角色会话：cookie + Bearer/X-API-Token；CanConfirmAsDev/CanConfirmAsTest 是确认接口的权限门。
internal/api/             路由（Go 1.22+ method+path 语法）+ auth 中间件 + SPA 回退；handler 分散在 handlers.go 与 9 个专题 *_handlers.go（cases/issue/fixgroup/testsuite/pr/family/export/backup/sync）；docs.go 内嵌 openapi.yaml 提供 /api/docs 在线文档。
internal/gitfetch/        私仓 mirror 管理（clone/update/purge、git show/ls-tree 读产物、凭证 redact）+ commit 识别（基线定位、三级判定（作者黑名单→作者白名单→前缀黑名单→纯产物目录）、--no-merges、unquoteGitPath）+ Syncer 调度器（定时/手动，ParseBatch 钩子已装配 parser.ParseBatch）+ syncAllBranches 全分支增量收集（`sync.all_branches` 默认 true：登记扫描分支之外的分支按「最早基线时间之后 + 不在扫描分支上」收集增量，`git log branch --since=T ^refs/heads/<扫描分支> --no-merges`，SHA 全库去重，按分支名含框架版本归属批次）。
internal/parser/          五类产物解析器：whitebox（review 优先/crash+malfunction 兜底）、bugdemo（三格式：bug-demo-cases/index.json、testCases.ts+chunk、cases.ts CaseMeta）、blackbox（test-cases.json+demo-gen 编译状态）、graybox（仅报告表格行）、testsuite（fix_verify）；ParseBatch 编排，单类失败继续。
internal/aggregate/       修复组聚合（同作者+时间窗+标题包含/编辑距离≥0.7 或文件 Jaccard≥0.5，增量归组）+ 问题族规则自动关联（file+symbol 一致+标题相似→挂族/建族，解析后自动执行）。
internal/precheck/        pi agent AI 预审：新组→异步 job，全局串行+同库 debounce，多后端降级（opencode.backends：kimi-for-coding 主 / volceapi 备，fallback/roundrobin 可配；backends 空时退化为单后端 opencode 旧语义），容错解析 JSON links 落 fix_links source=ai，失败/登录过期降级 failed+admin 告警；暴露 RunPrompt/ParseJSONOutput 供 AI 归族复用。
internal/prsync/          原库 PR 白名单自动拉取（sync.pr_auto_pull 开关）：作者白名单 pr_author_whitelist（GitCode login，命中时放开分支限制；空时退化为分支白名单：目标分支∈批次 base_branch 且源分支∈扫描/base 分支）+ 滚动窗口 pr_since_days（>0 时按「最近 N 天创建」口径，open 始终收）；pr_url 自然键 upsert 不覆盖人工字段；标题归一化自动关联修复组；closed→已关闭；同步末尾清理非白名单自动 PR。
internal/backup/          定时 VACUUM INTO 快照 + 裁剪（keep 可配）。
internal/tlscert/         自签名 TLS 证书签发（按 tls_hosts + 本机 IP 生成 SAN；已存在则复用，换 IP 需 --regen-cert 删旧重签）。
web/                      完整 SPA（照 docs/scanfix-prototype.html 实现）：hash 路由 #/xxx，14 页（工作台/批次四 tab/问题详情/用例详情/修复组列表+详情/问题总表(跨库)/问题族/测试集/PR/统计漏斗/admin），js/app.js 单文件，cookie 会话 api() 封装 + esc() 转义 + fmtTime()。**确认交互全站页面内联**（详情页右侧吸顶确认面板 + 上一条/下一条连续确认，列表页点确认格跳详情；测试集行内展开编辑器）；批次=分支统一展示 branch_name。
deploy/                   systemd/scanfix.service + nginx/scanfix.conf（:8081）。
docs/                     scanfix-design.md（设计依据）、scanfix-prototype.html（前端基准）、openapi.yaml（API 契约）。
```

已实现的 API 面（`internal/api/server.go` 路由表）：health、登录/me、库与批次 CRUD（admin 写）+ `POST /api/libraries/assign-owners`（统一委派负责人）、白盒问题 `GET /api/batches/{id}/findings` + 全局问题总表 `GET /api/findings`（跨库检索+筛选分页）+ `PUT /api/findings/{id}/dev-confirm|test-confirm` + 详情 `GET /api/issues/{id}`（四 tab 聚合+时间线）、用例三表 `GET /api/batches/{id}/cases?tab=demo|blackbox|graybox` + `GET /api/cases/{type}/{id}` + `PUT /api/cases/{type}/{id}/dev-confirm|test-confirm` + `POST .../to-issue`（转问题/关联）、修复组 `GET/PUT/DELETE /api/fix-groups[/...]`（四多选关联+状态+reopen+人工并组移出）+ `PUT /api/fix-groups/{id}/commits` + `PUT /api/fix-commits/{id}/links`（单 commit 覆盖）+ `POST|DELETE /api/fix-groups/{id}/links`（问题详情挂/摘组）+ `POST /api/fix-groups/{id}/precheck`（单组重试）+ `GET /api/libraries/{id}/link-candidates`、测试集 `GET /api/batches/{id}/test-suites` + `PUT /api/test-suite-cases/{id}/verify|dev-verify` + 模板下载 + `GET /api/test-suites/counts`、目标库 PR `GET|POST /api/upstream-prs` + `PUT|DELETE /api/upstream-prs/{id}`（状态 dev/admin，原库测试结果三角色）、统计 `GET /api/stats` + `/api/stats/funnel`（三线漏斗+按库矩阵）+ `/api/stats/members`（按人产出，?from/to）+ `/api/libraries/{id}/progress` + `GET /api/libraries-progress`（全库进度一次算齐）、问题族 `GET|POST /api/libraries/{id}/families` + `POST /api/libraries/{id}/families/ai-merge`（AI 归族）+ `PUT|DELETE /api/families/{id}` + `PUT /api/families/{id}/findings` + `DELETE /api/families/{id}/findings/{findingId}`（挂摘自动重算 cross_versions）、`GET /api/meta/filters`、Excel 导出 `GET /api/export/whitebox.xlsx|blackbox.xlsx`（二期；`?batch_id=`/`?library_id=` 限定范围，登录即可，列契约对齐 VOD-SCAN export.py：白盒 20 列/黑盒 21 列）、同步 `POST /api/sync/run`(admin)/`POST /api/batches/{id}/reset-baseline`/`GET /api/sync/status`、`POST /api/admin/reaggregate` + `POST /api/admin/precheck-retry-failed`（批量重试失败/未预审组）、admin 备份/审计接口。

## VOD-SCAN 产物结构（解析器输入；2026-09-01 逐字段二次核实）

全部在被扫仓库（分支上）。**每类产物都可能整类缺失**（datetimepicker 连 review/current、test-cases.json 都没有），解析器必须容忍缺失。
- 白盒（review 优先，crash/malfunction 兜底）：`.ohos-scan/review/current/manifest.json`（其 run_path 等是**扫描机绝对路径**，只用 `review_run_id` 拼相对路径 `review/runs/<id>/`）→ `stages/review-findings.json`（索引：id/finding_key/file/title/problem_type/evidence_level/finding_ref/source_scanner）→ `stages/findings/review-finding-*.json`（单条，与原始 Finding 同构 + `_review` 复核子对象）。单条关键字段：`defect_kind`（中文缺陷类别）、`checklist_category`、`primary_location{file,line,symbol,reason}`、`user_symptom/expected_behavior/actual_behavior`、根因链 = `root_cause` 字符串 + `call_chain[{order,role,file,line,symbol,description}]`（**无 failure_sink/observable_result 顶层字段**）、复现 = `verification{steps[],expected_assertions[],runtime_required}`、`fix_plan{primary_fix,...}`、**`evidence_level` 在 `_review` 子对象里不在顶层**。fallback `crash|malfunction/<run>/stages/findings/index.json`（清单式，单条在 file 指向文件，字段=review 单条去掉 _review）。**Finding id 不规整**（`C03-M05-P01-01` 两位与 `C03-M06-P01-001` 三位混用）；扫描不完整的库可能连 index.json 都没有。
- 白盒 Demo：仓库根 `bug_demo/`（modal 连目录都没有）。**三种格式并存**：① mmkv 式 `data/testCases.ts`+`data/cases/chunk_*.ts`（TestCase 含 id/displayId/title/level(可空串)/moduleCode/testSteps/expectedResult/normalExpected/reproObservation）；② sound 式极简 `data/types.ts` CaseRow + **优先解析 `bug_demo/bug-demo-cases/index.json`**（JSON 索引 + items/*.json，20 字段最全）；③ masked-view 式单文件 `data/cases.ts` CaseMeta。datetimepicker/flash-list 等**只有工程无用例数据**。HAP 在 `bug_demo/` 或仓库根 `outputs/` 下找（优先文件名含 whitebox，如 `outputs/*whitebox*.hap`；名不统一 `entry-default-unsigned.hap` 或 `*-whitebox-demo-signed.hap`，部分 signed）；排除暂存目录 `.bug_demo.building-*`。用例 key = `BUG-DEMO-{problem_type}-{finding_id}`（三格式一致）。
- 黑盒：`.ohos-scan/test-cases.json`（suite{id,name,app_package,app_card} → modules[]{moduleCode,moduleName,priority,test_cases[]} → 用例 `{id:"F-01-01",title,level,caseType,coveredApis[],coveredPaths[],coveredCompositions[],assertionStrength,defectClasses[],preconditions,test_steps[{action,checkpoint}],expected_result,postconditions}`）+ `.ohos-scan/demo-gen.json`（`compilationStatus/hapPath/statistics{modules,testCases,wiredCases(计数数字非列表),generatedFiles}/gates/moduleDefects`）。
- 灰盒：`.ohos-scan/graybox-report.md`。**只有 5 库的报告有用例表格**（modal / orientation / doc-viewer / image-resizer / image-picker；表头 `| 用例 | 标题 | 归属公开成员 | 风险路径（源码依据） |` 4 列，行如 `| GB-C01-001 | … |`）；其余库报告无表格，用例明细散在 ohos_graybox 的 TS 里（格式各异）→ 解析策略：有表格按行提取，无表格留空，**不解析 ohos_graybox TS**（脆弱）。
- 验证测试集（开发提交）：仓库根 `fix_verify/test-cases.json`（VOD-SCAN 全库无此约定，纯 scanfix 侧约定，模板由平台提供）。
- VOD-SCAN 的 chore 提交（排除规则，config `sync.exclude_prefixes`/`exclude_authors`）：实测前缀 `chore(vodscan):`/`chore: 提交扫描 HAP 产物`/`chore: add .ohos-scan`/`chore: upload HAP outputs`/`chore: prepare br_`/`feat: add bug_demo(whitebox)`；**作者是真人不能按人过滤**；localize 库历史混入 98 个 `vodscan@local` 工具开发提交（message 无规律）→ 靠 exclude_authors 排除。
- 二期 Excel 契约：VOD-SCAN `src/vodscan_web/whitebox/export.py`，BLACKBOX 21 列、**WHITEBOX 实际 20 列**（注释自称 21 有误）。PR 自动拉取二期参考 `gitcode_pr_spy/`（导出/分析/功能点三脚本）。
- **分支命名不统一**（br_rnoh0.72_0824 / 0.72_0823dev_0824 / br_0.72_0824 混用）→ 批次的框架版本/批次日期由 admin 登记时人工标注，**不做分支名解析**

## 常用命令

- `go run ./cmd/server -config config.json` 启动（先 `cp config.example.json config.json`；本地 `tls_enabled=false`）。预置 admin/dev1/test1，密码均 123456，访问 http://localhost:8081。
- `./scripts/seed-demo.sh` 注入本地演示数据（固定 UUID + INSERT OR IGNORE，幂等；2 库/3 批次/四类条目/修复组/测试集/PR 各若干，覆盖各种确认状态）。**仅限本地，勿用于生产**。
- `go vet ./... && go build ./...`、`go test ./...` 冒烟（无测试用例，作编译级检查）。
- `./build-linux.sh` 交叉编译（CGO_ENABLED=0，linux/amd64）→ `scanfix-linux-x86_64`；`--push --restart` 编译+推送+重启远端 systemd 服务（自动过迁移门禁；`--skip-migration-gate` 跳过）。**推送须显式 `SERVER=203.0.113.10`**（脚本内默认值仍是老 IP 203.0.113.11）。SSH 私钥/生产配置放 `.codebuddy/scanfix/`（`sshconfig/deploy-key.pem` + 生产 config.json）。
- `--push-config` 推配置、`--push-db`/`--pull-db` 仅限播种/灾备，禁止日常改库；`--status` 只读查看远端。
- 远端运维注意：scp 后属主是 root，必须 `chown` 对齐 admin，否则 WAL 报 readonly；远端 sqlite3 3.26 不支持 VACUUM INTO，`--pull-db` 走「停服→连同 -wal/-shm 拉回→本地折叠」。

## 铁律（违反会出生产事故）

- **数据库变更**：① 改 `internal/db/schema.sql` ② `internal/db/migrations.go` 的 `migrations` 数组**末尾追加**幂等迁移 ③ `--push --restart`（重启时对生产活数据就地应用，迁移前自动快照）。**绝不拉推整库**（生产是活数据）。
- 时间列存 Unix 秒；软删 `deleted_at` + 部分唯一索引；主键 TEXT UUID；空值 `nz()/nzi()` 存 NULL；`updated_at` 触发器自动维护；排序白名单、查询全参数化。
- 审计 `store.Audit` 失败仅忽略；统计归因落业务表 `*_by/*_at` 列，不依赖可清理的 audit_log。
- **禁止自动 git commit**（用户全局规则，只有用户明确说提交才提交）。
- 确认操作必须区分角色列：`CanConfirmAsDev()`（admin/dev）/`CanConfirmAsTest()`（admin/test）。
- **安全**：config.json 是明文凭证（用户口令、API token、GitCode token）——`chmod 600`、不入 git、不打进二进制；凭证全在 config.json 不落地数据库。自动化走 `Authorization: Bearer <token>` 或 `X-API-Token`，UI 走 cookie 会话。

## 域模型（13 张业务表）

```
libraries（库：private_repo_url=B + upstream_repo_url=A + dev_owner/test_owner）
 └─ scan_batches（批次 = 库×扫描分支，framework_version/batch_date 人工标注，baseline_sha=产物基线）
     ├─ whitebox_findings / whitebox_demos / blackbox_cases / graybox_cases（四类条目，各带 dev_*/test_* 双列）
     │   └─ 用例三表有 related_finding_id（关联既有问题）/derived_finding_id（转出 case_found 问题）
     ├─ test_suites → test_suite_cases（验证测试集，(batch_id,path) 唯一，重提交=更新）
     └─ fix_commits ──归属──> fix_groups（跨批次聚合；完成组关闭不再聚合）
                                └─ fix_links（group/commit ↔ 四类条目；commit 行=覆盖组级）
issue_families（问题族：cross_versions 由族内批次自动计算）+ upstream_prs + audit_log
```

关键口径（2026-08-31 二次评审定稿，详见设计文档 6.2 状态推进事件表）：
- 有效问题 = 任一方（dev/test）判「是问题」；双方确认非问题 → 非问题关闭；漏斗统计两口径（任一方有效 / 测试确认有效）并存不混用。
- 用例测试不通过 → 可关联既有问题或转出 `problem_type='case_found'` 问题（转出后 test_verdict 预填「是问题」），走同一状态机。
- 回退：原库测试不通过 → 问题与关联修复组自动回「修复中」；PR 未合入被拒 → 开发在修复组手动「重开」。
- 删库/删批单事务级联软删全部子表（`store.cascadeDeleteBatches`）。
- 白盒问题的 L0/L1/L2 等级 = 开发确认时人工选的 `dev_severity`（Finding JSON 本身无等级字段，只有 evidence_level/checklist_category）；黑盒用例的 level L0/L1 才是扫描产物自带。

## 当前进度（一期 6 项 + 二期 3 项全部完成；2026-09-04 持续迭代中）

**一期（MVP）6 项全部完成**：① gitfetch 同步器（mirror + 基线定位 + 三级判定 + 调度）② 五类解析器 + `store/ingest.go` 自然键 upsert（人工确认保留、needs_review）③ aggregate 修复组聚合（同作者+72h+标题/文件相似，增量归组 + `POST /api/admin/reaggregate`）④ precheck AI 预审（pi 多后端、异步 job、串行+debounce、JSON 容错、失败降级）⑤ 前端 hash 路由 SPA（照原型）⑥ 测试集解析+测试验证、PR 管理、问题族闭环。

**二期 3 项亦完成**：问题族规则自动关联（`aggregate/families.go`，解析后自动执行）、PR 白名单自动拉取（`internal/prsync` + `sync.pr_auto_pull`，人工录入保留）、Excel 导出（`store/export.go` + `api/export_handlers.go`，白盒 20 列/黑盒 21 列契约）。

**三轮集中审查修复完成**：六路审查（安全/状态机/并发/可靠性/前端 24 项）→ 生命周期/UX 走查（可靠性 3 项+交互 10 项）→ 元素级交互图谱评审（断点清零+约 30 处）。

**2026-09-03/04 集中迭代（已上生产 203.0.113.10）**：pi agent 替换 opencode（双 provider kimi 主 volceapi 备）；PR 作者白名单 + 滚动窗口 + 作者命中放开分支限制 + closed→已关闭纠偏（迁移到 0003）；修复 commit 作者白名单（`sync.commit_author_whitelist`）；全分支增量收集（`sync.all_branches`，修复分支/基分支直推也入池）；批次=分支展示层统一；问题族专页 + AI 归族 + 族成员管理；确认交互全站内联（吸顶确认面板，弹窗移除）；问题/用例详情上一条/下一条；commit/PR 链接化跳转 GitCode；全实体 CRUD 补齐（删组/删 PR/改族名/编辑库批次）；预审批量重试；性能优化（`loadChainsBatch` 消除 N+1，funnel 生产 1123ms→51ms；`AllLibraryProgress` 全库进度单请求）；统一委派负责人 + 工作台字段筛选；全局问题总表（`GET /api/findings`）；按人产出统计（`GET /api/stats/members`）。

**2026-09-07/08 筛选体系全量对齐姊妹工程**：前端列表全部改为**列定义驱动**（`tableHTML` + 每页 `*_COLUMNS`，整行可点 rowAttrs）+ **列配置页 `#/listconf`**（localStorage 显隐+顺序，12 个列表注册进 `LISTCOLS`）+ **多选下拉 `msHTML`**（枚举多值，「筛选」按钮应用制 + 输入框回车）+ **表头排序**（总表走后端 `findingSorts` 白名单，其余页 `applyClientSort` 客户端）+ **分页器**（每页 20/50/100/200）+ filterbar 控件全部带小 label。责任人/确认人/时间全站可见（`ownerCell` 堆叠、`confirmSub` 小字、更新时间列）。问题总表后端多值筛选（`derived_status/severity/verdict` 逗号分隔 IN，`verdict=待确认` 含 NULL 口径修复）+ 负责人筛选 + **导出跟随筛选**（`/api/export/whitebox.xlsx` 与 `/api/findings` 同参数 `parseFindingFilter`）。工作台统一委派从弹窗改为**行勾选 + 工具栏**（指派开发/测试 + 批量删除二次确认，admin）。问题类型全站中文（崩溃/功能异常/用例发现），case_found 详情带来源用例反链（`GetIssue` 反查三表 `derived_finding_id`）。问题总表「框架版本」筛选按实际流程改为「问题族」（none/any/cross）。问题确认面板对齐姊妹工程字段：开发侧加**根因分析 + 相关资料**（迁移 0004 `dev_root_cause/dev_ref_links`，保存/撤销/详情只读展示/导出不动），资料链接可点击（`refLinksHTML`）。

**2026-09-09 PR 驱动修复组 M1+M2 完成**（spec：`docs/pr-driven-fixgroups.md`，先写 spec 并对照代码核验后实施）：`fix_groups` 加 `source/pr_url/pr_number/pr_base_branch/pr_commit_count`（迁移 0005，**索引只能在迁移里建**——schema 先于迁移执行）；prsync 白名单 PR 自动建/并组（同 pr_url 去重 → 过渡期 sha 命中存量扫描组挂接 → 标题相似并 PR 组 → 新建），PR merged→组「修复完成」、closed→回退「修复中」；`sync.commit_scan` 老 B 仓 commit 扫描总开关（默认关）、`sync.pr_grouping` 建组开关（默认开）。M2 预审升级：PR 组 diff 走 GitCode files API（**patch 字段双形态**——字符串或 `{"diff":...}` 对象，`PRFile.PatchText()` 兼容）、prompt 加候选问题族上下文（输出契约加 `family_id`/`new_family_title`，仅预选/提示不自动生效）、建组后经 SyncAll 事件自动触发预审、重试接口兼容无 commit 的 PR 组。真实数据实测：32 个 PR 组生成；PR#37（MMKV）预审输出 7 条高置信 links（跨 crash/malfunction 线同缺陷双关联）落 `source='ai'` 预选。注意：白名单作者的 docs/release PR 也会成组（预期内，人工删组处理）。M3 前端：修复组列表来源列+筛选（PR/扫描）、详情页 PR 卡片+commit 清单代理端点（5min 缓存）、族卡片「关联修复组」行（反查成员组级 links）；修复组详情 editable 对 PR 组放行（无 commit 也可确认/预审）。人员别名映射（`user_aliases` 表，迁移 0006）：GitCode login/git author → 平台用户名，admin 页「账户映射」卡片在线配置（4 端点 admin 写/登录读）；修复组+PR 作者列映射显示（aliasName「中文名（login）」）、统计 StatsMembers 加 PR 作者维度并按别名归并、前端登录后 loadAliases 缓存。坑：go:embed 改前端/脚本忘了 write 导致运行时 ReferenceError——验证失败先重启服务再查控制台。

**2026-09-09 体验修复 P0 + 灰盒 JSON 解析 P1**：导航 sticky 吸顶；列表整行可点回退为仅编号/标题蓝色链接（约定：蓝色 link=详情入口）；问题详情加归属行（库名跳批次 + 库类型 + 来源线 tag + 版本·分支，`GetIssue` 联表带出）。灰盒解析器改 **JSON 优先**（`.ohos-scan/graybox-cases.json`，classes[]→cases[]，raw 存单条 JSON 快照含 trigger/expected/failure）**md 表格兜底**（老库不变）；真实产物实测 fluttertpc_image_preview 解析出 42 条。flutter/sdk 四库（image_preview/pdf_viewer/pull_to_refresh/aki）产物结构与 RN 同构可零改动接入（待 B 仓分支就位后注册）。

**2026-09-10 库标签筛选推广**：标签筛选（多选下拉）除工作台外，已加到问题总表（后端 `tags` CSV 参数，`(,||tags||',') LIKE` 逗号边界匹配，导出跟随）、修复组、PR（客户端 libHasTag）。

**2026-09-09 库标签（对齐姊妹工程）**：`libraries.tags`（迁移 0007，逗号分隔）——注册/编辑库弹窗录入，工作台+admin 库管理加「标签」列（tagsHTML pill），工作台标签多选筛选。人员别名映射见上节（S1-S4）。

**2026-09-10 登记批次表单完善**：框架版本 select 改 **datalist 候选 + 自由输入**（分支命名不统一兜底），候选按库类型区分（RN：0.61/0.72/0.77/0.82/0.84/master；Flutter：3.7/3.22/3.27/3.32/3.35/master；SDK：填库自身版本号），选库后显示仓类型 tag 并刷新候选；编辑批次弹窗同口径。同日生产接入 5 个 flutter 库（record/pdf_render/http_proxy/gallery_saver/open_filex，目标仓 EXAMPLE-Flutter/*，标签 flutter高优先级）并同步解析成功（record 83 白盒问题等）。

**2026-09-10 关联点清扫（举一反三）**：commit 作者显示全部走 aliasName（问题详情 fix tab + 修复组详情 commit 卡两处同构，之前漏了）；用例详情页补归属行（库名跳批次 + 库类型 + 用例类 tag + 版本·分支，与问题详情同口径；前端取批次→库两跳）；修复组列表 hint 文案更新为双来源（PR 驱动/扫描聚合存量）。

**2026-09-10 跨框架适配清扫（flutter/rn/sdk 通用）**：RN 硬编码残留修复——prsync base 分支合成兜底（`br_rnoh+版本`）仅对 RN 库生效（flutter/sdk 分支命名无统一约定，不猜，靠登记时 base_branch 人工标注）；前端示例文案去 RN 化。核查过无需改的：五类解析器走 `.ohos-scan/` 同构产物（框架无关，flutter 库实测已解析）；bugdemo 解析的 `bug_demo/data/*.ts` 是 VOD-SCAN 的 RN demo 约定（flutter demo 无此目录则安全留空）；修复 commit 产物目录清单 8 项是 VOD-SCAN 约定（框架无关）；预审 prompt 文案已是「鸿蒙化三方库」中性表述。

**2026-09-10 统计按人产出拆四类条目**：`StatsMembers` 的用例执行数从「三表合并的 cases_dev/test」拆为白盒用例 demo（demo_dev/test）+ 黑盒（bb_dev/test）+ 灰盒（gb_dev/test），统计页表头四线分列（白盒问题/白盒用例/黑盒用例/灰盒用例 各开/测两列）+ 排序口径同步。

**2026-09-10 修复组/工作台/族卡片补强**：① PR 组作者列从关联 PR 聚合（`ListFixGroups` 作者子查询 fix_commits → upstream_prs 兜底）+ aliasName 映射显示；② prsync 并组从「归一化包含」升级为 `aggregate.TitleSimilar`（编辑距离≥0.7，跨版本后缀（RN 0.72）/（0.82）也能并上——此前互相包含规则并不了）；③ PR 组详情加「组内 PR（按目标分支）」卡（分支/状态/作者映射/链接），commit 组仍显旧「关联 PR」块；④ 工作台用例列拆四类（白盒问题确认 + 白盒用例/黑盒/灰盒 各开/测，`LibraryProgress`/`AllLibraryProgress` 加 demo/bb/gb 分表计数字段，Case* 合计保留兼容）；⑤ 族卡片标题截断修复（`.card-h` flex-wrap + b min-width:0）。

**2026-09-10 PR 组重排**：`POST /api/admin/regroup-prs`（admin）+ 修复组页「重排 PR 组」按钮——存量 PR 组按创建时间升序逐组与先创建的相似组并组（`store.MergeGroupInto`：links 随迁去重、PR 随迁、代表 PR 信息刷新、源组软删、人工确认保留在目标组）。并组相似度：TitleSimilar 0.7 + 剥版本注记（`0.72/master/72分支` 等）后 0.6 宽松二比（单测含跨版本正例+不相关负例）。

**2026-09-10 用例确认字段对齐白盒（迁移 0008）**：三类用例表（whitebox_demos/blackbox_cases/graybox_cases）加 `dev_ptype/dev_severity/dev_root_cause/dev_ref_links`，用例详情开发执行面板补齐 问题类型/等级/根因分析/相关资料（与白盒问题确认面板同款），转出 case_found 问题时四字段继承；测试侧维持 结果+备注（白盒测试侧同口径）。

**2026-09-10 问题类型枚举在线可配（迁移 0009）**：新增 `app_settings` 键值表；`GET /api/meta/problem-types`（登录读）+ `PUT /api/admin/problem-types`（admin 写）；admin 页「问题类型枚举」卡片（加/删，删除不影响存量展示）；白盒问题 + 三类用例的确认面板下拉全部走动态枚举（`ptypeSelectHTML`，存量自定义值自动并入选项不丢）。「用例发现」已从人工选项移除（回归系统来源标记）。同批：PR 组重排 `POST /api/admin/regroup-prs` + 用例确认字段对齐（迁移 0008）。

**遗留待办**：commit_author_whitelist 等用户提供我方 git author 清单后配生产；feature-gap（暂缓）；待确认通知提醒；图片附件+灯箱（可移植 autofix attachments）、审计清理（姊妹工程盘点 P1/P2）；PR 驱动修复组 M4（生产灰度：`commit_scan=false` 已默认，观察一周 PR 组建组质量）；`build-linux.sh` 的 SERVER 默认值仍是老 IP（推送时须 `SERVER=203.0.113.10` 显式指定）。

**前端约定（2026-09-09 定）**：
- **字体栈**：正文字体统一 `"Segoe UI",-apple-system,"Helvetica Neue",Arial,"PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif`（Windows 落 Segoe UI/YaHei、mac 落 SF/PingFang，消除跨机差异）；等宽统一 `ui-monospace,Menlo,Consolas,monospace`（补 Consolas 覆盖 Windows）。中文渲染仍随平台原生字体，要完全统一需内嵌 webfont（思源黑体子集 MB 级，暂不做）。
- **批次删除**：入口在 admin「同步状态」表每行（级联软删四类条目/测试集/修复 commit，`cascadeDeleteBatches`），批次详情页头部也有删除按钮（admin）。
- **链接约定**：蓝色 `.link` = 详情页入口（编号/标题列）；表格行本身不可点（2026-09-09 从整行可点退回，误触+文本选择问题）。左侧导航 `.side` sticky 吸顶（top:0, 100vh, 自滚）。
- **问题详情归属行**：库名（跳批次）+ 库类型 tag + 来源线 tag（白盒·崩溃线/白盒·功能异常线/用例转出）+ 版本·分支；后端 `GetIssue` JOIN libraries/scan_batches 带出（复用内嵌 Finding 的 library_name/branch_name/framework_version 字段）。
- **字体兜底**：除 body/表单继承外，`pre,code` 也要显式等宽栈（`pre.raw` 曾漏声明吃浏览器默认，跨机不一致的根因）。
- **多卡片表格列宽对齐**（问题族成员表）：`table-layout:fixed`（列定义注册表 `LISTCOLS[x].tableCls='fixed-tbl'`）+ 各列 `thStyle` 显式宽度 + `table{width:100%}`，缺任一都会退回按内容自适应。

## 坑点（踩过的）

- macOS BSD sed 不支持 `\b`（`\bstj\b` 静默失败）；批量改名/重编号后必须 grep 验证残留。
- schema 首启报 duplicate column name：用 python 按 CREATE TABLE 块逐表查重复列定位；**改 schema 后必跑一次启动冒烟**。
- 前端验证：Playwright 禁 file://，需 `python3 -m http.server` 起临时服务。
- `build-linux.sh` 的 `--push-db`/`--pull-db` 统计语句仍查从 autofix 继承的 `issues` 表（本项目无此表），有 `|| echo '?'` 兜底仅显示 `?`，不影响流程；用到时再改。
- bash `set -e` 下 `cond && cmd` 在 cond 为假时整行返回 1 会静默杀脚本（迁移门禁里已规避）。
- 长文档分段写入，防单次写入截断。
- `git log --numstat` 对非 ASCII 路径输出 C 风格八进制转义（`core.quotepath`），必须 `unquoteGitPath` 解码后再做目录归属判断，否则中文文件名 commit 误判入修复池。
- 修复 commit 判定的产物目录必须含全部 8 个（`.ohos-scan/` `outputs/` `bug_demo/` `example_scan/` `ohos_graybox/` `signed-hap/` `fixed-hap/` `fix_verify/`），漏了会让 VOD-SCAN 的 HAP chore 提交混入修复池。
- 登录接口是 `POST /api/auth/login`（body `{username,password}`，种 cookie）；别去找 `/api/login`。
- `store.loadChainsBatch` 的 UNION ALL 两段各含占位符时，参数必须给两份（漏一份报「missing argument with index 2」，只在有 dev 关联数据的批次暴露）。
- `git log` 的 `^ref` 排除必须放在路径分隔符 `--` 之前，放之后会被当路径过滤静默返回空。
- JS 模板里引用后声明的 const 会 TDZ ReferenceError 静默 pageError（pageAdmin 踩过）；多接口数据先 `Promise.all` 取齐再渲模板。
- 阿里云 Workbench 网页终端粘贴长文本会吞字符（base64 损坏）：用 paste.rs 中转 + `curl` 拉取；写入 authorized_keys 后需 `restorecon -Rv ~/.ssh`（宝塔镜像 SELinux 上下文）。
- 迁移 append 时注意数组升序（误插 0003 到 0002 前过）；`git log` 的 `^ref` 与路径顺序同上。
- 外网访问必须 `https://<ip>:8081`（http:// 打 8081 会报「Client sent an HTTP request to an HTTPS server」；TLS 自签，浏览器需过证书警告）。
- GitCode 的 PR 只有 open/closed/merged 三态：closed 多为重发替代；平台 PR 状态对齐三态（评审中/已合入/已关闭），不再设人工「被拒」（迁移 0013）。

