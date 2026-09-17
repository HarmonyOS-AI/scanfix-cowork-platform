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
9. 库/批次注册：**自动发现 + 人工确认 + 手动注册三通道共存**（2026-09-14 变更）——`sync.auto_discover` 开启后随全量同步末尾执行：组织（`sync.discover_org` 默认 example-scan）新仓有日期分支（结尾 MMDD）才自动登记库+批次（无日期分支的噪音仓不登记不 clone），upstream 取 fork 父仓、类型按前缀推（rntpc_→rn、fluttertpc_/flutter_→flutter、其余→sdk）；自动登记标 `auto_registered=1`（迁移 0015），admin 页黄标「自动发现·待确认」，**编辑保存即确认**，数据照常同步解析；网页+API 手动注册通道不变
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
internal/parser/          产物解析器：whitebox（review 优先/crash+malfunction 兜底）、bugdemo（三格式：bug-demo-cases/index.json、testCases.ts+chunk、cases.ts CaseMeta）、blackbox（test-cases.json+demo-gen 编译状态）、graybox（graybox-cases.json 优先/报告表格行兜底）、testsuite（fix_verify）、review-ledger（复核台账 review-ledger.json）、reports（四份 md 报告原文）；ParseBatch 编排，单类失败继续。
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
- **多包仓（monorepo）**：产物不在仓根而在包目录下（flutter_plus_plugins → `packages/<pkg>/.ohos-scan`；openharmony_tpc_samples → `<包名>/.ohos-scan`）。两种模型：① flutter 多包仓=一个库+批次带 `product_path`（迁移 0016，同步时自动探测，优先分支名命中的包目录）；② SDK samples 型仓（`master_<包>_<日期>` 分支）= **每包一个子库**（libraries.pkg，迁移 0017，库名=包名，唯一索引 (private_repo_url, pkg)，同仓子库共享 mirror——mirror 目录按仓 URL slug 而非库名，删库有共享守卫；prsync 同上游仓只拉一次）。
- **上游组织即类型**：EXAMPLE-RN→rn、EXAMPLE-Flutter→flutter、EXAMPLE-Application*→sdk（自动发现按 fork 父仓组织定类型，父仓未知退回仓名前缀）。
- **分支命名**（2026-09-14 全量调研）：RN 基分支 `br_rnoh<X.Y>`（修复 fix//hotfix/ 分支也存在）；Flutter 基分支 `br_<SDK版本>` 与多包 `br_<pkg>-v<包版本>_ohos[_dev]` 并存；SDK 多为 master。日期扫描分支=基分支+`_MMDD`（多包仓可能再叠包名段）。基础分支推断=剥日期段后逐级剥尾段+验证真实存在；框架版本：rnohX.Y / 裸 X.Y / master，v 前缀或含 _ohos 的是**库自身版本号**（仅 SDK 库采用）。
- 白盒（review 优先，crash/malfunction 兜底）：`.ohos-scan/review/current/manifest.json`（其 run_path 等是**扫描机绝对路径**，只用 `review_run_id` 拼相对路径 `review/runs/<id>/`）→ `stages/review-findings.json`（索引：id/finding_key/file/title/problem_type/evidence_level/finding_ref/source_scanner）→ `stages/findings/review-finding-*.json`（单条，与原始 Finding 同构 + `_review` 复核子对象）。单条关键字段：`defect_kind`（中文缺陷类别）、`checklist_category`、`primary_location{file,line,symbol,reason}`、`user_symptom/expected_behavior/actual_behavior`、根因链 = `root_cause` 字符串 + `call_chain[{order,role,file,line,symbol,description}]`（**无 failure_sink/observable_result 顶层字段**）、复现 = `verification{steps[],expected_assertions[],runtime_required}`、`fix_plan{primary_fix,...}`、**`evidence_level` 在 `_review` 子对象里不在顶层**。fallback `crash|malfunction/<run>/stages/findings/index.json`（清单式，单条在 file 指向文件，字段=review 单条去掉 _review）。**Finding id 不规整**（`C03-M05-P01-01` 两位与 `C03-M06-P01-001` 三位混用）；扫描不完整的库可能连 index.json 都没有。
- 白盒 Demo：仓库根 `bug_demo/`（modal 连目录都没有）。**三种格式并存**：① mmkv 式 `data/testCases.ts`+`data/cases/chunk_*.ts`（TestCase 含 id/displayId/title/level(可空串)/moduleCode/testSteps/expectedResult/normalExpected/reproObservation）；② sound 式极简 `data/types.ts` CaseRow + **优先解析 `bug_demo/bug-demo-cases/index.json`**（JSON 索引 + items/*.json，20 字段最全）；③ masked-view 式单文件 `data/cases.ts` CaseMeta。datetimepicker/flash-list 等**只有工程无用例数据**。HAP 在 `bug_demo/` 或仓库根 `outputs/` 下找（优先文件名含 whitebox，如 `outputs/*whitebox*.hap`；名不统一 `entry-default-unsigned.hap` 或 `*-whitebox-demo-signed.hap`，部分 signed）；排除暂存目录 `.bug_demo.building-*`。用例 key = `BUG-DEMO-{problem_type}-{finding_id}`（三格式一致）。
- 黑盒：`.ohos-scan/test-cases.json`（suite{id,name,app_package,app_card} → modules[]{moduleCode,moduleName,priority,test_cases[]} → 用例 `{id:"F-01-01",title,level,caseType,coveredApis[],coveredPaths[],coveredCompositions[],assertionStrength,defectClasses[],preconditions,test_steps[{action,checkpoint}],expected_result,postconditions}`）+ `.ohos-scan/demo-gen.json`（`compilationStatus/hapPath/statistics{modules,testCases,wiredCases(计数数字非列表),generatedFiles}/gates/moduleDefects`）。
- 灰盒：`.ohos-scan/graybox-cases.json` **优先**（flutter/sdk 新库有，classes[]→cases[] 含 public_api/trigger/expected_result/failure_result/page_path/risk_category）；md 兜底：`.ohos-scan/graybox-report.md`。**只有 5 库的报告有用例表格**（modal / orientation / doc-viewer / image-resizer / image-picker；表头 `| 用例 | 标题 | 归属公开成员 | 风险路径（源码依据） |` 4 列，行如 `| GB-C01-001 | … |`）；其余库报告无表格，用例明细散在 ohos_graybox 的 TS 里（格式各异）→ 解析策略：有表格按行提取，无表格留空，**不解析 ohos_graybox TS**（脆弱）。
- 验证测试集（开发提交）：仓库根 `fix_verify/test-cases.json`（VOD-SCAN 全库无此约定，纯 scanfix 侧约定，模板由平台提供）。
- VOD-SCAN 的 chore 提交（排除规则，config `sync.exclude_prefixes`/`exclude_authors`）：实测前缀 `chore(vodscan):`/`chore: 提交扫描 HAP 产物`/`chore: add .ohos-scan`/`chore: upload HAP outputs`/`chore: prepare br_`/`feat: add bug_demo(whitebox)`；**作者是真人不能按人过滤**；localize 库历史混入 98 个 `vodscan@local` 工具开发提交（message 无规律）→ 靠 exclude_authors 排除。
- 二期 Excel 契约：VOD-SCAN `src/vodscan_web/whitebox/export.py`，BLACKBOX 21 列、**WHITEBOX 实际 20 列**（注释自称 21 有误）。PR 自动拉取二期参考 `gitcode_pr_spy/`（导出/分析/功能点三脚本）。
- **分支命名不统一**（br_rnoh0.72_0824 / 0.72_0823dev_0824 / br_0.72_0824 混用）→ 批次的框架版本/批次日期由 admin 登记时人工标注，**不做分支名解析**

## 常用命令

- `go run ./cmd/server -config config.json` 启动（先 `cp config.example.json config.json`；本地 `tls_enabled=false`）。预置 admin/dev1/test1，密码均 123456，访问 http://localhost:8081。
- `./scripts/seed-demo.sh` 注入本地演示数据（固定 UUID + INSERT OR IGNORE，幂等；2 库/3 批次/四类条目/修复组/测试集/PR 各若干，覆盖各种确认状态）。**仅限本地，勿用于生产**。
- `go vet ./... && go build ./...`、`go test ./...` 冒烟（无测试用例，作编译级检查）。
- `./build-linux.sh` 交叉编译（CGO_ENABLED=0，linux/amd64）→ `scanfix-linux-x86_64`；`--push --restart` 编译+推送+重启远端 systemd 服务（自动过迁移门禁；`--skip-migration-gate` 跳过）。默认 SERVER=203.0.113.10（新机；老机 203.0.113.11 已停用，勿推）。SSH 私钥/生产配置放 `.codebuddy/scanfix/`（`sshconfig/deploy-key.pem` + 生产 config.json）。
- `--push-config` 推配置、`--push-db`/`--pull-db` 仅限播种/灾备，禁止日常改库；`--status` 只读查看远端。
- 远端运维注意：scp 后属主是 root，必须 `chown` 对齐 admin，否则 WAL 报 readonly；远端 sqlite3 3.26 不支持 VACUUM INTO，`--pull-db` 走「停服→连同 -wal/-shm 拉回→本地折叠」。

## 铁律（违反会出生产事故）

- **数据库变更**：① 改 `internal/db/schema.sql` ② `internal/db/migrations.go` 的 `migrations` 数组**末尾追加**幂等迁移 ③ `--push --restart`（重启时对生产活数据就地应用，迁移前自动快照）。**绝不拉推整库**（生产是活数据）。
- 时间列存 Unix 秒；软删 `deleted_at` + 部分唯一索引；主键 TEXT UUID；空值 `nz()/nzi()` 存 NULL；`updated_at` 触发器自动维护；排序白名单、查询全参数化。
- 审计 `store.Audit` 失败仅忽略；统计归因落业务表 `*_by/*_at` 列，不依赖可清理的 audit_log。
- **禁止自动 git commit**（用户全局规则，只有用户明确说提交才提交）。
- 确认操作必须区分角色列：`CanConfirmAsDev()`（admin/dev）/`CanConfirmAsTest()`（admin/test）。
- **安全**：config.json 是明文凭证（用户口令、API token、GitCode token）——`chmod 600`、不入 git、不打进二进制；凭证全在 config.json 不落地数据库。自动化走 `Authorization: Bearer <token>` 或 `X-API-Token`，UI 走 cookie 会话。

## 域模型（15 张业务表）

```
libraries（库：private_repo_url=B + upstream_repo_url=A + dev_owner/test_owner）
 └─ scan_batches（批次 = 库×扫描分支，framework_version/batch_date 人工标注，baseline_sha=产物基线）
     ├─ whitebox_findings / whitebox_demos / blackbox_cases / graybox_cases（四类条目，各带 dev_*/test_* 双列）
     │   └─ 用例三表有 related_finding_id（关联既有问题）/derived_finding_id（转出 case_found 问题）
     ├─ whitebox_review_ledger（复核台账：review-ledger.json，纯产物）+ batch_reports（四份 md 报告原文）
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

## 当前进度（一期 6 项 + 二期 3 项全部完成，持续迭代中）

**一期（MVP）**：① gitfetch 同步器（mirror+基线定位+三级判定+调度）② 五类解析器 + `store/ingest.go` 自然键 upsert（人工确认保留、needs_review）③ aggregate 修复组聚合 ④ precheck AI 预审（pi 多后端、异步 job）⑤ 前端 hash 路由 SPA ⑥ 测试集+PR 管理+问题族闭环。
**二期**：问题族规则自动关联（`aggregate/families.go`）、PR 白名单自动拉取（`internal/prsync`）、Excel 导出（`store/export.go`，白盒 20 列/黑盒 21 列契约）。
**三轮集中审查修复**：安全/状态机/并发/可靠性/前端 → 生命周期/UX 走查 → 元素级交互图谱评审。

**2026-09 迭代要点**（细节见 git log 与 `.codebuddy/memory/` 日期日志；此处只留影响后续开发的结论）：
- **预审引擎**：pi agent CLI 替换 opencode（`pi -p` 非交互），双 provider kimi-for-coding 主 / volceapi 备（`opencode.backends` fallback/roundrobin 可配）。
- **PR 驱动修复组**（spec `docs/pr-driven-fixgroups.md`）：迁移 0005 加 source/pr_* 列（**索引只能在迁移里建**——schema 先于迁移执行）；`sync.commit_scan` 老 commit 扫描默认关、`sync.pr_grouping` 默认开；PR 组 diff 走 GitCode files API（patch 双形态，`PRFile.PatchText()` 兼容）；PR merged→组修复完成、closed→修复中；`POST /api/admin/regroup-prs` 重排存量 PR 组。
- **同步**：修复 commit 作者白名单 `sync.commit_author_whitelist`；全分支增量收集 `sync.all_branches` 默认开。
- **人员别名映射**：`user_aliases`（迁移 0006）GitCode login/git author → 平台用户名，admin 页在线配置；作者列/统计归并全走 `aliasName`。
- **库标签**：`libraries.tags`（迁移 0007）逗号分隔，工作台/总表/修复组/PR 均可筛选。
- **确认字段对齐**：迁移 0004（问题加 dev_root_cause/dev_ref_links）、0008（三类用例补齐同四字段，转出 case_found 继承）；问题类型枚举在线可配（迁移 0009 `app_settings` 表 + admin 卡片，确认面板全走动态枚举）。
- **筛选体系**：列定义驱动（`tableHTML` + 每页 `*_COLUMNS`）+ 列配置页 `#/listconf`（localStorage）+ 多选下拉 `msHTML`（按钮应用制+回车）+ 表头排序（总表走后端 `findingSorts` 白名单）+ 分页器；导出跟随筛选（与 `/api/findings` 同参 `parseFindingFilter`）。
- **交互定调**：确认交互全站页面内联（详情页右侧吸顶面板 + 上一条/下一条），弹窗只留表单/管理类；蓝色 `.link`=详情入口，表格行不可点；批次=分支统一展示 branch_name。
- **跨框架**：RN/Flutter/SDK 通用——prsync base 分支合成兜底仅对 RN 生效（其他靠登记时人工标 base_branch）；灰盒解析 JSON 优先（`graybox-cases.json`）md 表格兜底；框架版本 datalist 候选按库类型区分。
- **性能（09-11）**：GetFixGroup 按 id 直查；迁移 0012 补 fix_commits/upstream_prs/fix_groups 关联索引；ListFamilies 消 N+1；问题总表 SQL 分页下推；HTTP gzip + 静态资源内容 ETag/304；`/api/batches`、`/api/families` 聚合端点收敛前端扇出；全站页面请求链并发化 + `/api/stats` 5s 缓存在途合并。
- **问题族（09-11）**：建族不写套话备注（迁移 0010 清理存量）；自动建族标题不截断（迁移 0011 回填存量）。
- **PR 状态（09-11）**：移除人工「被拒」，对齐 GitCode 三态（迁移 0013）；回退=原库测试不通过自动重开组，PR 被拒由开发手动「重开」。
- **UX 评审**：100 条问题清单在 `todo/20260911.md`（P0 三条已修：#25 转问题默认选中、#30 被拒预告、#86 口径——其中 #30 即被拒移除）。

**遗留待办**：commit_author_whitelist 待用户提供我方 git author 清单配生产；feature-gap（暂缓）；待确认通知提醒；图片附件+灯箱（可移植 autofix attachments）；PR 驱动修复组 M4 灰度观察；UX 清单 `todo/20260911.md` 剩余 97 条按批修。

**前端约定（2026-09-09 定，09-11 补字体回退）**：
- **字体栈**：正文 `"Segoe UI",-apple-system,"Helvetica Neue",Arial,"PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif`；等宽 `ui-monospace,Menlo,Consolas,monospace` **末尾必须接正文中文字体回退**（mono 里的中文如「无待确认」无等宽字形，否则回退浏览器默认字体跨机不一致）；`pre,code` 同样。按钮列不要挂 `.mono`（按钮 font-family:inherit 会继承等宽栈）。
- **批次删除**：入口在 admin「同步状态」表每行（级联软删 `cascadeDeleteBatches`），批次详情页头部也有（admin）。
- **链接约定**：蓝色 `.link` = 详情页入口；表格行本身不可点（误触+文本选择问题）。左侧导航 sticky 吸顶。
- **JS 字符串嵌 onclick**：用 `jsStr()`（先 JS 转义再 esc），直接 `esc()` 的 `&#39;` 会被属性解码还原断句。
- **问题/用例详情归属行**：库名（跳批次）+ 库类型 tag + 来源线 tag + 版本·分支；后端 `GetIssue` 联表带出。
- **多卡片表格列宽对齐**（问题族成员表）：`table-layout:fixed`（`LISTCOLS[x].tableCls='fixed-tbl'`）+ 各列 `thStyle` 显式宽度 + `table{width:100%}`，缺任一都会退回按内容自适应。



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
- **schema.sql 里被迁移 DROP/替换过的索引或列，必须同步从 schema.sql 删除**——否则迁移 DROP 后每次启动 schema 的 CREATE INDEX IF NOT EXISTS 又尝试重建，数据已不兼容新约束时直接启动失败崩溃循环（0017 换索引后生产炸过）。schema 先于迁移执行，二者要当成一个整体改。
- 迁移 append 时注意数组升序（误插 0003 到 0002 前过）；`git log` 的 `^ref` 与路径顺序同上。
- 外网访问必须 `https://<ip>:8081`（http:// 打 8081 会报「Client sent an HTTP request to an HTTPS server」；TLS 自签，浏览器需过证书警告）。
- GitCode 的 PR 只有 open/closed/merged 三态：closed 多为重发替代；平台 PR 状态对齐三态（评审中/已合入/已关闭），不再设人工「被拒」（迁移 0013）。

