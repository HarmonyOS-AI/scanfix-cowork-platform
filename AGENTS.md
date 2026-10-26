# AGENTS.md — scanfix

> 供 AI 编码代理阅读，假设读者对本项目一无所知。**首次接手先读 [HANDOVER.md](HANDOVER.md)**（完整交接：背景、决策原因、现状、坑点、建议动作）。本文与 HANDOVER/记忆冲突时，裁决顺序：**用户最新指示 > `.codebuddy/memory/`（事实源）> 本文**，裁决后务必回写修正文档。**`docs/scanfix-design.md` 是唯一设计依据**（权限体系另见 **`docs/permissions-design.md`**，2026-09-29 阵营化权限设计）（第 2 节是用户原话级需求全景，含完整流程叙述），**`docs/scanfix-prototype.html` 是前端视觉/交互基准**（浏览器直接打开可交互）。跨会话记忆在 `.codebuddy/memory/`（MEMORY.md 存长期事实，按日期日志存进展）。**文档与注释一律用中文。**

## 项目定位

VOD-SCAN 扫描修复协作平台：定时拉取私仓（gitcode.com/example-scan 组织）扫描分支，解析 `.ohos-scan/` 产物（白盒问题 / 白盒 Bug Demo / 黑盒用例 / 灰盒用例），网页上开发/测试**双角色分列**确认，跟踪修复 commit（跨版本分支自动聚合为修复组 + pi agent AI 预审关联 + AI 同修复并组），开发按条目登记**修复轮次**、测试复核，解析验证测试集，跟踪原库 PR，直至全链路闭环。

- 上游工具 VOD-SCAN 位于 `/Users/maintainer/Documents/GitHub/VOD-SCAN/`，**只读依赖**（拉其产物），不要改动它。
- 技术底座复制自姊妹工程 `../sister-platform`（账号运维、部署门禁等平台经验可参考其 memory）。
- 原始仓 A（如 gitcode.com/EXAMPLE-RN/...）由 VOD-SCAN 复制出备份仓 B（example-scan 组织私仓）作扫描输入；开发把修复 commit 推到 B 的扫描分支，验证后 PR 回 A。**平台只拉 B**。

## 12 项关键设计决策（已与用户对齐，勿擅改）

1. 数据接入：平台主动定时 `git fetch` 私仓 mirror 解析产物（VOD-SCAN 侧零改动）
2. 「白盒demo」= 白盒线 bug-demo 阶段产物（BUG-DEMO-{key}）
3. 批次迭代：批次独立入库确认，确认状态重新走；~~同一问题跨批次再现按规则关联「问题族」继承共性上下文~~（**问题族已删除，2026-09-24 拍板**：聚类口径与「同一问题」对不上且与修复组职责重叠，跨版本折叠职责归修复组 fix_links M:N，详见 todo/20260924.md M4）
4. 技术栈：Go + SQLite(modernc 纯 Go) + 原生 HTML/JS go:embed + 版本化迁移 + 阿里云单二进制
5. 跨版本 commit（0.72/0.77/0.82）自动聚合修复组：同作者 + 72h 窗口 + 标题/文件相似 → 组级四个多选下拉一次确认，组内各分支 commit 继承，单 commit 可覆盖（override_links）
6. AI 预审：服务器子进程调 pi agent CLI（`pi -p` 非交互），双 provider（kimi-for-coding 主 / volceapi 备，fallback 降级或 roundrobin 分路由，`opencode.backends` 可配），失败降级开发手动全选
7. 验证测试集：开发在私仓分支提交 `fix_verify/test-cases.json`（related 字段声明关联），平台解析展示、测试点选；平台提供模板下载，内容只读
8. 权限：**阵营化权限体系（2026-09-29 `docs/permissions-design.md`，G1-G4 已落地）**——两阵营七角色（我方 admin/viewer/dev/test + 供应商 vendor_admin/dev/test）；库归属 `libraries.vendor_id`（NULL=我方直管，一库一家）；三层执行：路由角色门（adminOnly）→ 对象写门（`internal/api/policy.go` resolveScope + `CanWriteLibrary`）→ 集合过滤（`store.LibScope` 可见集 ∩ 请求参数，供应商空集=恒假 1=0）；详情越权 404、写越权 403 + `authz_deny` 审计；行级 `writable` 后端下发
9. 库/批次注册：**自动发现 + 人工确认 + 手动注册三通道共存**（2026-09-14 变更）——`sync.auto_discover` 开启后随全量同步末尾执行：组织（`sync.discover_org` 默认 example-scan）新仓有日期分支（结尾 MMDD）才自动登记库+批次（无日期分支的噪音仓不登记不 clone），upstream 取 fork 父仓、类型按前缀推（rntpc_→rn、fluttertpc_/flutter_→flutter、其余→sdk）；自动登记标 `auto_registered=1`（迁移 0015），admin 页黄标「自动发现·待确认」，**编辑保存即确认**，数据照常同步解析；网页+API 手动注册通道不变。`sync.discover_exclude` 可配排除前缀
10. 原库 PR 一期人工录入；**二期已落地白名单自动拉取**（internal/prsync + `sync.pr_auto_pull` 开关，作者白名单 `sync.pr_author_whitelist`（GitCode login）+ 滚动窗口 `sync.pr_since_days`，作者命中放开分支限制；closed→已关闭；人工录入通道保留）
11. 部署：服务器已迁移 **203.0.113.10**（老 203.0.113.11 已停用），systemd 服务 `scanfix`，路径 `/opt/scanfix/`，运行用户 admin；已装 git + node v22（/opt/node）+ pi 0.74.2（admin 用户 `~/.pi/agent/models.json` 配 kimi-for-coding 主 / volceapi 备）
12. 命名：项目 scanfix，仓库 scanfix-platform

## 技术栈与代码组织

单 Go 二进制（module `scanfix`，go 1.26.4），直接依赖仅三个：`modernc.org/sqlite`（纯 Go SQLite，WAL 模式）、`github.com/google/uuid`（主键）、`github.com/xuri/excelize/v2`（Excel 导出）。前端为原生 HTML/JS（无构建链），经 `webfs.go` 的 `go:embed` 内嵌，**改完前端必须重新 build 重启并浏览器强刷**。Go 侧已有内存库实测测试（store/parser/api/gitfetch/aggregate 等 `*_test.go`），前端有纯函数测试（`test/frontend_pure.test.js`，node --test vm 源码抽取），另有全量 e2e（`test-report/e2e.py`，自播种空库，161 场景）。

```
cmd/server/main.go        装配流程：config.Load → db.Open(建库+迁移+迁移前快照) → store/auth/backup → api.NewServer → HTTP/TLS。先看这个。
webfs.go                  go:embed web/ → webui.Files（包名即 scanfix）。
internal/config/          读 config.json：server/users/tokens + git(GitCode 凭证/repos_dir/blob_filter)/sync(interval_minutes/daily_time 定点/round_timeout_minutes/concurrency/exclude_prefixes/exclude_authors/all_branches/commit_author_whitelist/commit_scan/pr_auto_pull/pr_author_whitelist/pr_since_days/pr_grouping/auto_discover/discover_org/discover_exclude)/opencode(bin/timeout/max_entries/diff_kb/debounce_minutes/backends 多后端)/aggregate(window_hours/jaccard/title_ratio)；校验至少 1 个 admin。
internal/db/              schema.sql（25 个 CREATE TABLE：23 张业务表 + audit_log + schema_migrations，权威 DDL）+ migrations.go 版本化迁移框架（当前最新 0032）。
internal/store/           纯 SQL 数据访问（25 个文件）：nz/nzi NULL 辅助、Audit/AuditLib、库/批次 CRUD（含级联软删，覆盖 fix_rounds/attachments/fix_links）、Finding/用例/修复组/测试集/PR/人员别名、修复轮次 rounds.go、图片附件 attachments.go、AI 并组判定缓存 aimerge.go、ingest 自然键 upsert（含复核台账/批次报告）、export Excel 查询、Stats/漏斗、AuditLog、users/vendors/account_requests（G1 账号体系）、scope.go（G2-G4：LibScope 可见集 + 对象→库归属解析 + 库分配）。
internal/auth/            阵营化会话（权限体系）：cookie + Bearer/X-API-Token，会话每请求回查 DB users（停用/改角色即时生效）；CanConfirmAsDev/CanConfirmAsTest 角色列门（含 vendor_admin 双修）、CanWriteLibrary 库写门（viewer 全拒、供应商仅本方库）。
internal/api/             路由（Go 1.22+ method+path 语法）+ auth 中间件 + SPA 回退；policy.go 权限策略集中（G2-G4：visibleScope 可见集、resolveScope 对象→库归属、scopeRead 详情 404 守卫、libWriteGate 写门 403、多对象同库规则、authz_deny 审计、writable 行标记）；handler 分散在 handlers.go 与 12 个专题 *_handlers.go（account/alias/attachment/backup/cases/export/fixgroup/issue/pr/round/sync/testsuite）；docs.go 内嵌 openapi.yaml 提供 /api/docs 在线文档。
internal/gitfetch/        私仓 mirror 管理（clone/update/purge、`git cat-file --batch` 长驻批读产物（catfile.go，逐文件 git show 的批量化；协议错乱自动降级单次 show）+ ls-tree、凭证 redact；clone 带 `--filter=blob:limit=1m`（git.blob_filter 可配，off 禁用）：HAP/LFS 实体等 >1M blob 不落地、读取时按需回源，存量全量 mirror 在 Ensure 时自动重克隆迁移）+ commit 识别（基线定位、三级判定（作者黑名单→作者白名单→前缀黑名单→纯产物目录）、--no-merges、unquoteGitPath）+ Syncer 调度器（定时 interval 或每天定点 sync.daily_time（如 "02:30"，设了即替代周期调度，手动同步不受影响）/手动，单轮超时 round_timeout_minutes，ParseBatch 钩子已装配 parser.ParseBatch）+ syncAllBranches 全分支增量收集（`sync.all_branches` 默认 true：登记扫描分支之外的分支按「最早基线时间之后 + 不在扫描分支上」收集增量，`git log branch --since=T ^refs/heads/<扫描分支> --no-merges`，SHA 全库去重，按分支名含框架版本归属批次）+ 单库同步端点 POST /api/libraries/{id}/sync（admin 异步）；Discover mirror 探测单轮缓存（mirrorProbeCache）；GitCode API 429/5xx 退避与仓间节流。
internal/parser/          产物解析器：whitebox（review 优先/crash+malfunction 兜底）、bugdemo（多格式：bug-demo-cases/index.json、testCases.ts+chunk、cases.ts CaseMeta、src/whiteboxCases.ts、src/cases/caseMeta.ts）、blackbox（test-cases.json+demo-gen 编译状态）、graybox（graybox-cases.json 优先/报告表格行兜底）、testsuite（fix_verify）、review-ledger（复核台账 review-ledger.json）、reports（四份 md 报告原文）；ParseBatch 编排，单类失败继续。
internal/aggregate/       修复组聚合（同作者+时间窗+标题包含/编辑距离≥0.7 或文件 Jaccard≥0.5，增量归组；候选按库缓存：存活校验防幻读、新建组增量追加防拆组）。
internal/precheck/        pi agent AI 预审：新组→异步 job，全局串行+同库 debounce，多后端降级（opencode.backends：kimi-for-coding 主 / volceapi 备，fallback/roundrobin 可配；backends 空时退化为单后端 opencode 旧语义），容错解析 JSON links 落 fix_links source=ai，失败/登录过期降级 failed+admin 告警。aimerge.go：AI 同修复并组——对未完成 PR 组两两判定是否同一修复，判定走 pi，结论缓存 ai_merge_verdicts（pair 按 id 字典序归一，pair_state=双方 updated_at 拼接作失效判断，判否也缓存避免每轮重复调 AI；并组成功后清被并组缓存行）；手动 POST /api/admin/ai-merge-groups 与自动（同步末尾）统一走 TryAIMergeGroups 全局互斥。
internal/prsync/          原库 PR 白名单自动拉取（sync.pr_auto_pull 开关）：作者白名单 pr_author_whitelist（GitCode login，命中时放开分支限制；空时退化为分支白名单：目标分支∈批次 base_branch 且源分支∈扫描/base 分支）+ 滚动窗口 pr_since_days（>0 时按「最近 N 天创建」口径，open 始终收）；pr_url 自然键 upsert 不覆盖人工字段，PR URL 形态归一（/pulls/ 与 /merge_requests/ 统一）；标题归一化自动关联修复组；closed→已关闭；同步末尾清理非白名单自动 PR。多包仓 PR 归属：精确批次分支→包名包含→作者→名册→子库开发责任人→PR 改动文件路径判包→兜底库名排序稳定（pickOwnerLib 纯函数）；多候选不判。删除 PR 联动修复组：组内无其他存活 PR 时未确认组连组软删、已确认组回退修复中（审计带 group_action）。
internal/backup/          定时 VACUUM INTO 快照 + 裁剪（keep 可配；premigrate 迁移前快照也纳入裁剪，留 5 份）。
internal/tlscert/         自签名 TLS 证书签发（按 tls_hosts + 本机 IP 生成 SAN；已存在则复用，换 IP 需 --regen-cert 删旧重签）。
web/                      完整 SPA（照 docs/scanfix-prototype.html 实现）：hash 路由 #/xxx，16 页（工作台/批次四 tab/问题详情/用例详情/修复组列表+详情/问题总表(跨库)/测试集/PR/统计漏斗/列配置 listconf/使用指引 guide/admin/账号审批 accounts/供应商账号 vendor-acct/审计 audit），js/app.js 单文件（5k+ 行），cookie 会话 api() 封装 + esc() 转义 + fmtTime()。**确认交互全站页面内联**（详情页右侧吸顶确认面板 + 上一条/下一条连续确认，确认面板有输入即标脏、跳页前提示未保存（navGuard）；列表页点确认格跳详情；测试集行内展开编辑器）；批次=分支统一展示 branch_name。
deploy/                   systemd/scanfix.service + nginx/scanfix.conf（:8081）。
docs/                     scanfix-design.md（设计依据）、scanfix-prototype.html（前端基准）、openapi.yaml（API 契约）、permissions-design.md、pr-driven-fixgroups.md。
```

已实现的 API 面：**以 `internal/api/server.go` 路由表（110+ 端点）+ `docs/openapi.yaml` 为准**（`/api/docs` 在线文档按业务域分组）。手工文字清单必漂移，不再维护。

## VOD-SCAN 产物结构（解析器输入；2026-09-01 逐字段二次核实）

全部在被扫仓库（分支上）。**每类产物都可能整类缺失**（datetimepicker 连 review/current、test-cases.json 都没有），解析器必须容忍缺失。
- **多包仓（monorepo）**：产物不在仓根而在包目录下（flutter_plus_plugins → `packages/<pkg>/.ohos-scan`；openharmony_tpc_samples → `<包名>/.ohos-scan`）。两种模型：① flutter 多包仓=一个库+批次带 `product_path`（迁移 0016，同步时自动探测，优先分支名命中的包目录）；② SDK samples 型仓（`master_<包>_<日期>` 分支）= **每包一个子库**（libraries.pkg，迁移 0017，库名=包名，唯一索引 (private_repo_url, pkg)，同仓子库共享 mirror——mirror 目录按仓 URL slug 而非库名，删库有共享守卫；prsync 同上游仓只拉一次）。
- **上游组织即类型**：EXAMPLE-RN→rn、EXAMPLE-Flutter→flutter、EXAMPLE-Application*→sdk（自动发现按 fork 父仓组织定类型，父仓未知退回仓名前缀）。
- **分支命名**（2026-09-14 全量调研）：RN 基分支 `br_rnoh<X.Y>`（修复 fix//hotfix/ 分支也存在）；Flutter 基分支 `br_<SDK版本>` 与多包 `br_<pkg>-v<包版本>_ohos[_dev]` 并存；SDK 多为 master。日期扫描分支=基分支+`_MMDD`（多包仓可能再叠包名段）。基础分支推断=剥日期段后逐级剥尾段+验证真实存在；框架版本：rnohX.Y / 裸 X.Y / master，v 前缀或含 _ohos 的是**库自身版本号**（仅 SDK 库采用）。
- 白盒（review 优先，crash/malfunction 兜底）：`.ohos-scan/review/current/manifest.json`（其 run_path 等是**扫描机绝对路径**，只用 `review_run_id` 拼相对路径 `review/runs/<id>/`）→ `stages/review-findings.json`（索引：id/finding_key/file/title/problem_type/evidence_level/finding_ref/source_scanner）→ `stages/findings/review-finding-*.json`（单条，与原始 Finding 同构 + `_review` 复核子对象）。单条关键字段：`defect_kind`（中文缺陷类别）、`checklist_category`、`primary_location{file,line,symbol,reason}`、`user_symptom/expected_behavior/actual_behavior`、根因链 = `root_cause` 字符串 + `call_chain[{order,role,file,line,symbol,description}]`（**无 failure_sink/observable_result 顶层字段**）、复现 = `verification{steps[],expected_assertions[],runtime_required}`、`fix_plan{primary_fix,...}`、**`evidence_level` 在 `_review` 子对象里不在顶层**。fallback `crash|malfunction/<run>/stages/findings/index.json`（清单式，单条在 file 指向文件，字段=review 单条去掉 _review）。**Finding id 不规整**（`C03-M05-P01-01` 两位与 `C03-M06-P01-001` 三位混用）；扫描不完整的库可能连 index.json 都没有。
- 白盒 Demo：仓库根 `bug_demo/`（modal 连目录都没有）。**多种格式并存**：① mmkv 式 `data/testCases.ts`+`data/cases/chunk_*.ts`（TestCase 含 id/displayId/title/level(可空串)/moduleCode/testSteps/expectedResult/normalExpected/reproObservation）；② sound 式极简 `data/types.ts` CaseRow + **优先解析 `bug_demo/bug-demo-cases/index.json`**（JSON 索引 + items/*.json，20 字段最全）；③ masked-view 式单文件 `data/cases.ts` CaseMeta；④ 另两种新 TS 结构 `src/whiteboxCases.ts` 与 `src/cases/caseMeta.ts`（已实测）。datetimepicker/flash-list 等**只有工程无用例数据**。HAP 在 `bug_demo/` 或仓库根 `outputs/` 下找（优先文件名含 whitebox，如 `outputs/*whitebox*.hap`；名不统一 `entry-default-unsigned.hap` 或 `*-whitebox-demo-signed.hap`，部分 signed）；排除暂存目录 `.bug_demo.building-*`。用例 key = `BUG-DEMO-{problem_type}-{finding_id}`（各格式一致）。
- 黑盒：`.ohos-scan/test-cases.json`（suite{id,name,app_package,app_card} → modules[]{moduleCode,moduleName,priority,test_cases[]} → 用例 `{id:"F-01-01",title,level,caseType,coveredApis[],coveredPaths[],coveredCompositions[],assertionStrength,defectClasses[],preconditions,test_steps[{action,checkpoint}],expected_result,postconditions}`）+ `.ohos-scan/demo-gen.json`（`compilationStatus/hapPath/statistics{modules,testCases,wiredCases(计数数字非列表),generatedFiles}/gates/moduleDefects`）。
- 灰盒：`.ohos-scan/graybox-cases.json` **优先**（flutter/sdk 新库有，classes[]→cases[] 含 public_api/trigger/expected_result/failure_result/page_path/risk_category）；md 兜底：`.ohos-scan/graybox-report.md`。**只有 5 库的报告有用例表格**（modal / orientation / doc-viewer / image-resizer / image-picker；表头 `| 用例 | 标题 | 归属公开成员 | 风险路径（源码依据） |` 4 列，行如 `| GB-C01-001 | … |`）；其余库报告无表格，用例明细散在 ohos_graybox 的 TS 里（格式各异）→ 解析策略：有表格按行提取，无表格留空，**不解析 ohos_graybox TS**（脆弱）。**注意**：兜底提取的灰盒行 raw 可能是 markdown/TS 原文而非 JSON——所有按 JSON 解析 raw 的列表/导出 SQL 必须加 `json_valid` 守卫（生产 42 行踩过 malformed JSON 整查询报错）。
- 验证测试集（开发提交）：仓库根 `fix_verify/test-cases.json`（VOD-SCAN 全库无此约定，纯 scanfix 侧约定，模板由平台提供）。
- VOD-SCAN 的 chore 提交（排除规则，config `sync.exclude_prefixes`/`exclude_authors`）：实测前缀 `chore(vodscan):`/`chore: 提交扫描 HAP 产物`/`chore: add .ohos-scan`/`chore: upload HAP outputs`/`chore: prepare br_`/`feat: add bug_demo(whitebox)`；**作者是真人不能按人过滤**；localize 库历史混入 98 个 `vodscan@local` 工具开发提交（message 无规律）→ 靠 exclude_authors 排除。
- 二期 Excel 契约：VOD-SCAN `src/vodscan_web/whitebox/export.py`，BLACKBOX 21 列、**WHITEBOX 实际 20 列**（注释自称 21 有误）。PR 自动拉取二期参考 `gitcode_pr_spy/`（导出/分析/功能点三脚本）。
- **分支命名不统一**（br_rnoh0.72_0824 / 0.72_0823dev_0824 / br_0.72_0824 混用）→ 批次的框架版本/批次日期由 admin 登记时人工标注，**不做分支名解析**

## 常用命令

- `go run ./cmd/server -config config.json` 启动（先 `cp config.example.json config.json`；本地 `tls_enabled=false`）。预置 admin/dev1/test1，密码均 123456，访问 http://localhost:8081。**权限 G1 起账号主源是 DB users 表**（迁移 0026；config.json `users` 段仅在 users 表为空时作启动种子、bcrypt 哈希化迁入，播种后即失效可删；日常账号管理走 admin 页「账号管理/账号审批」卡或 `/api/admin/users` 等 API；config `tokens` 保留为我方运维 token，role 必须 admin）。
- `./scripts/seed-demo.sh` 注入本地演示数据（固定 UUID + INSERT OR IGNORE，幂等；2 库/3 批次/四类条目/修复组/测试集/PR 各若干，覆盖各种确认状态）。**仅限本地，勿用于生产**。
- `go vet ./... && go build ./...` 静态检查+编译；`go test ./...` Go 内存库实测（store/parser/api/gitfetch/aggregate 等）；`./scripts/check-coverage.sh` = `go test -race` + 总语句覆盖率棘轮（基线 `test/coverage-baseline.txt`）；`./scripts/check-branch-coverage.sh` = gobco 分支（条件双侧）覆盖棘轮（基线 `test/branch-coverage-baseline.txt`，约 100s 放夜间）；`./scripts/coverage-report.sh` 生成本地 HTML 逐行报告。基线均只升不降，提升后手动更新提交。前端纯函数测试 `node --test 'test/**/*.test.js'`（vm 源码抽取）；全量 e2e `SCANFIX_BASE=http://localhost:8082 /opt/homebrew/bin/python3.11 test-report/e2e.py`（自播种，全新空库可跑，161 场景）。
- **CI 门禁**（.github/workflows）：`ci.yml` push/PR 必过（gofmt 增量变更文件 + vet + 双平台 build + race 测试 + 覆盖率棘轮 + 前端测试）；`e2e-nightly.yml` 每晚 02:17 北京时间空库全量 e2e（不挡合入，报告 artifact）。main 分支保护未启用（私有仓+免费组织下规则不生效，2026-10-26 用户拍板不做；靠 CI 红绿约束，红了必须修）。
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
- **SQLite 并发**：曾试 `MaxOpenConns(1)` 修 SQLITE_BUSY——「rows 迭代中再查库」模式（导出等）在单连接下自死锁、登录全局卡死，**已回退**；现靠 `busy_timeout=120s` 吸收写竞争。新增代码注意别在 rows 未关闭时再查库。

## 域模型（25 张表：23 业务 + audit_log + schema_migrations）

```
libraries（库：private_repo_url=B + upstream_repo_url=A + dev_owner/test_owner/reviewer 评审人 + tags 标签 + vendor_id 归属）
 └─ scan_batches（批次 = 库×扫描分支，framework_version/batch_date 人工标注，baseline_sha=产物基线，pushed_by=推送人[基线 commit 作者，同步回填空值]）
     ├─ whitebox_findings / whitebox_demos / blackbox_cases / graybox_cases（四类条目，各带 dev_*/test_* 双列）
     │   ├─ case_issue_links（用例↔问题 M:N，迁移 0023；对称 M:N 迁移 0025：转出=role source / 关联=role related，一转多+共存，仅防同角色重复）
     │   └─ fix_rounds（修复轮次，迁移 0028：多态挂载四类条目；开发新增/编辑/删除轮次（fix_type 取值 lib/用例/无需修复/未修复 + fix_plan/fix_result + issue_url/pr_url），编辑已复核轮次重置回「待测试复核」；测试复核最新一轮；问题最新轮状态反哺综合状态 deriveFindingStatus；时间线纳入轮次提交/复核事件）
     ├─ whitebox_review_ledger（复核台账：review-ledger.json，纯产物）+ batch_reports（四份 md 报告原文）
     ├─ test_suites → test_suite_cases（验证测试集，(batch_id,path) 唯一，重提交=更新）
     └─ fix_commits ──归属──> fix_groups（跨批次聚合；完成组关闭不再聚合）
                                └─ fix_links（group/commit ↔ 四类条目；commit 行=覆盖组级）
attachments（图片附件，迁移 0029：多态挂载四类条目 + fix_round 复核附图；文件本体存 data/uploads/（store.UploadDir，main 按 DB 路径推导），表存元数据，读取走 /api/attachments/{id}/file，文件名不外发）
ai_merge_verdicts（AI 同修复并组判定缓存，迁移 0032，见 internal/precheck/aimerge.go）
upstream_prs + audit_log + user_aliases（人员别名）+ app_settings（运行期配置）+ vendors/users/account_requests（G1 账号体系）
```

关键口径（2026-08-31 二次评审定稿 + 2026-09-24 终版修正，详见设计文档 6.2 状态推进事件表与 todo/20260924.md）：
- **有效问题 = `dev_verdict='是问题'`（终版单一口径，无特例）**：白盒问题=开发判、用例=测试判；白盒的 test-confirm 接口已下线（DB test 列保留历史数据不迁移）；`dev='非问题'` → 非问题关闭；漏斗只有「确认有效」一行。批次页「确认问题」顶级 tab（排报告后，2026-09-28 用户定：四渠道 tab 平级不变）与问题总表默认口径同此表达式。「需复核」并入综合状态列与筛选（导出对齐）。
- 用例测试不通过 → 可关联既有问题或转出 `problem_type='case_found'` 问题（关联表 case_issue_links：related/source；转出用批次内 P-NNN 独立编号，判定默认开发=「是问题」/测试=「待确认」，不再写 test 三列——2026-09-24 终版口径），走同一状态机。
- 回退：原库测试不通过 → 问题与关联修复组自动回「修复中」；PR 未合入被拒 → 开发在修复组手动「重开」。
- 删库/删批单事务级联软删全部子表（`store.cascadeDeleteBatches`，覆盖 fix_rounds/attachments/fix_links）。
- 白盒问题的 L0/L1/L2 等级 = 开发确认时人工选的 `dev_severity`（Finding JSON 本身无等级字段，只有 evidence_level/checklist_category）；黑盒用例的 level L0/L1 才是扫描产物自带。

## 当前进度（一期 6 项 + 二期 3 项全部完成，持续迭代中）

**一期（MVP）**：① gitfetch 同步器（mirror+基线定位+三级判定+调度）② 五类解析器 + `store/ingest.go` 自然键 upsert（人工确认保留、needs_review）③ aggregate 修复组聚合 ④ precheck AI 预审（pi 多后端、异步 job）⑤ 前端 hash 路由 SPA ⑥ 测试集+PR 管理闭环。
**二期**：~~问题族规则自动关联~~（已随删族移除，2026-09-24）、PR 白名单自动拉取（`internal/prsync`）、Excel 导出（`store/export.go`，白盒 20 列/黑盒 21 列契约；**批次全量导出** `/api/export/batch.xlsx` 单工作簿 5 sheet——白盒问题[契约+平台确认列]/白盒Demo/黑盒[契约+等级步骤预期]/灰盒/确认问题，批次页「导出全量」单按钮，原契约导出保留给总表筛选导出）。
**三轮集中审查修复**：安全/状态机/并发/可靠性/前端 → 生命周期/UX 走查 → 元素级交互图谱评审。

**2026-09 迭代要点**（细节见 git log 与 `.codebuddy/memory/` 日期日志；此处只留影响后续开发的结论）：
- **预审引擎**：pi agent CLI 替换 opencode（`pi -p` 非交互），双 provider kimi-for-coding 主 / volceapi 备（`opencode.backends` fallback/roundrobin 可配）。
- **PR 驱动修复组**（spec `docs/pr-driven-fixgroups.md`）：迁移 0005 加 source/pr_* 列（**索引只能在迁移里建**——schema 先于迁移执行）；`sync.commit_scan` 老 commit 扫描默认关、`sync.pr_grouping` 默认开；PR 组 diff 走 GitCode files API（patch 双形态，`PRFile.PatchText()` 兼容）；PR merged→组修复完成、closed→修复中；`POST /api/admin/regroup-prs` 重排存量 PR 组。PR 组天生无 fix_commits——白名单清理空组软删必须排除 PR 驱动组（否则每轮同步误删重建、PR 挂已删组 id 详情 404，生产 2026-10-22 实证）。
- **同步**：修复 commit 作者白名单 `sync.commit_author_whitelist`；全分支增量收集 `sync.all_branches` 默认开。
- **人员别名映射**：`user_aliases`（迁移 0006）GitCode login/git author → 平台用户名，admin 页在线配置；作者列/统计归并全走 `aliasName`；供应商人名不套映射（前端 isVendor() 时透传原名）。dev/test 可自助登记 GitCode 映射（未建映射的开发登录后顶部提醒条，登录/改密/刷新三入口评估，会话内可关）；供应商名册匹配键含中文用户名（gitcode 新账号 login 为中文名场景），aliasName 中文名反向补括号 login。
- **库标签**：`libraries.tags`（迁移 0007）逗号分隔，工作台/总表/修复组/PR 均可筛选；标签分色（优先级橙/第一批绿/第二批蓝灰/中灰），SDK 角标靛蓝。
- **确认字段对齐**：迁移 0004（问题加 dev_root_cause/dev_ref_links）、0008（三类用例补齐同四字段，转出 case_found 继承）；问题类型枚举在线可配（迁移 0009 `app_settings` 表 + admin 卡片，确认面板全走动态枚举）；问题类型预置标注+说明。
- **筛选体系**：列定义驱动（`tableHTML` + 每页 `*_COLUMNS`）+ 列配置页 `#/listconf`（localStorage）+ 多选下拉 `msHTML`（按钮应用制+回车）+ 表头排序（总表走后端 `findingSorts` 白名单）+ 分页器；导出跟随筛选（与 `/api/findings` 同参 `parseFindingFilter`）。归属方/推送人列默认隐藏（工作台/修复组/问题总表/PR 四页一致）。
- **交互定调**：确认交互全站页面内联（详情页右侧吸顶面板 + 上一条/下一条），弹窗只留表单/管理类；蓝色 `.link`=详情入口，表格行不可点；批次=分支统一展示 branch_name。
- **跨框架**：RN/Flutter/SDK 通用——prsync base 分支合成兜底仅对 RN 生效（其他靠登记时人工标 base_branch）；灰盒解析 JSON 优先（`graybox-cases.json`）md 表格兜底；框架版本 datalist 候选按库类型区分。
- **性能（09-11）**：GetFixGroup 按 id 直查；迁移 0012 补 fix_commits/upstream_prs/fix_groups 关联索引；问题总表 SQL 分页下推；HTTP gzip + 静态资源内容 ETag/304；`/api/batches` 聚合端点收敛前端扇出；全站页面请求链并发化 + `/api/stats` 5s 缓存在途合并。
- **问题族（09-11）**：建族不写套话备注（迁移 0010 清理存量）；自动建族标题不截断（迁移 0011 回填存量）。**⚠ 问题族功能已于 2026-09-24 拍板删除**（迁移 0022 DROP issue_families 表 + whitebox_findings.family_id 列；0010/0011 已加 sqlite_master 存在性守卫防新库重放炸；删族清单与验证记录见 todo/20260924.md Batch 1）。
- **用例↔问题 M:N 关联表（09-28，迁移 0023）**：三用例表 related/derived_finding_id 两列 DROP（存量不搬运，未投产清零重建），改 `case_issue_links`（role source=转出 / related=关联；**对称 M:N，迁移 0025**：一转多、source+related 共存，仅防同角色重复，最小关联原则由前端软提示引导）；转出改批次内 **P-NNN** 独立编号（老 CASE-* key 不回改），转出弹窗当场编辑问题字段（M9）+ 宽弹窗/候选收窄（M12）；用例加 `dev_confirm_type` 开发确认类型（M11）。漏斗/导出/验证链/SourceCase 反查全走 links 表；links 无 deleted_at，批次级联删除时直接 DELETE。解除关联 `DELETE /api/cases/{type}/{id}/links/{findingId}`（零关联 case_found 提示可删）+ 删除转出问题 `DELETE /api/findings/{id}`（仅 case_found、须先解除全部关联）。**关联用例含已删条目时标「已下架」**。
- **PR 状态（09-11）**：移除人工「被拒」，对齐 GitCode 三态（迁移 0013）；回退=原库测试不通过自动重开组，PR 被拒由开发手动「重开」。
- **权限体系 G1-G4（09-29，`docs/permissions-design.md`）**：G1 迁移 0026（vendors/users/account_requests + user_aliases 归属 + audit_log.library_id）+ DB bcrypt 账号/会话回查/首登改密/申请审批流；G2 迁移 0027 `libraries.vendor_id` + `PUT /api/libraries/assign-vendor` 批量分配/收回/改派（工作台勾选行，归属 tag「已分配：XX 公司」）+ vendors CRUD（admin）+ `GET /api/vendors`（登录下拉）；G3 `internal/api/policy.go` + 18 个业务写端点库写门（先角色门后库门）+ to-issue/unlink/deleteFinding 补 viewer 拒绝 + 多对象同库规则（修 MoveCommit/AddGroupLink 跨库 bug，ConfirmFixGroup/SetCommitLinks 顺带加同库校验）+ assign-owners 降权（admin 全库/vendor_admin 本方）+ `authz_deny` 审计（audit_log.library_id 启用）；G4 `store.LibScope` 全 GET 处置（集合过滤=可见集 ∩ 请求参数；详情/批次键/库键接口 scopeRead 404；供应商 0 库=恒假 1=0）+ 行级 `writable` 下发（前端 `row.writable && canDev()/canTest()`，老行角色门兜底）+ user-aliases 归属过滤（我方全表/供应商「我方 ∪ 本方」，vendor_admin 本方 CRUD）+ sync/status 对供应商收口 + viewer 放开 admin/审计页只读（~15 写按钮 `!isViewer()` 门）+ syncer/prsync 白名单按库归属取并集（全局 config 名册 ∪ 归属供应商 user_aliases）。**库级双责任人豁免 dual_libs**：login/me 身份响应统一下发（identityResponse 组装），行级双列放开依赖它，避免新会话缺字段不生效。

**2026-10 迭代要点**：
- **测试体系落地**：Go 内存库实测（store 级联/用例/修复组/ingest/状态/迁移重放/预审/PR、parser、api/policy 授权、gitfetch catfile/discover、aggregate）+ 前端纯函数 node 测试 + 覆盖率棘轮（`scripts/check-coverage.sh`，基线 `test/coverage-baseline.txt` 只升不降）+ e2e-nightly 161 场景。此前「无测试靠冒烟」的时代已结束。
- **修复轮次 fix_rounds（迁移 0028，`internal/api/round_handlers.go`）**：开发对四类条目登记修复轮次（fix_type=lib/用例/无需修复/未修复 + 方案/结果 + issue/PR 链接），编辑已复核轮次重置回「待测试复核」；测试复核最新一轮（修复成功/失败）；问题最新轮状态反哺综合状态 `deriveFindingStatus`；时间线纳入轮次提交/复核事件；批次级联软删覆盖。
- **图片附件 attachments（迁移 0029，`internal/api/attachment_handlers.go`）**：多态挂载四类条目详情 + fix_round 复核附图（4+1），文件本体存 `data/uploads/`，表存元数据，读取走 `/api/attachments/{id}/file`（存储文件名不外发）；级联删除覆盖。
- **AI 同修复并组（迁移 0032，`internal/precheck/aimerge.go`）**：未完成 PR 组两两 AI 判同，结论缓存 ai_merge_verdicts（判否也缓存；pair_state=双方 updated_at 拼接，任一组变化即失效重判）；手动 `POST /api/admin/ai-merge-groups` 与同步末尾自动共用 TryAIMergeGroups 全局互斥；并组成功清被并组缓存行。
- **同步调度**：`sync.daily_time` 每天定点（如 "02:30"，设了替代 interval 周期调度，手动同步不受影响）；`sync.round_timeout_minutes` 单轮超时；单库同步 `POST /api/libraries/{id}/sync`（admin 异步）；迁移 0030 改密建议、0031 `libraries.reviewer` 评审人（修复组/PR 列表评审人列+筛选，「待我评审」一键筛选+PR 导航气泡（/api/stats 带 prs_reviewing））。
- **PR 细节**：PR URL 形态归一（/pulls/ 与 /merge_requests/ 统一，消双行）；人工录入 PR 建组时即拉 commit 数（否则组 commit 列恒 0）+ 自动建组/挂组（同 URL 复用→同标题并入→新建，与自动拉取同口径）；删除 PR 联动修复组（组内无其他存活 PR：未确认组连组软删、已确认组回退修复中，审计带 group_action）；多包仓 PR 归属增强（目标分支→包名→作者→名册→子库责任人→改动文件路径判包，多候选不判，pickOwnerLib 纯函数）。
- **SQLite 并发**：SQLITE_BUSY 曾试 MaxOpenConns(1) 失败回退（自死锁），busy_timeout 30s→120s 吸收写竞争。
- **性能批（4cfdd13）**：导出 N+1 批量化、聚合候选按库缓存、git cat-file --batch 长驻批读、mirror 探测单轮缓存、GitCode 429/5xx 退避与仓间节流、listPRCommits 按需下沉、premigrate 快照纳入裁剪（留 5 份）、预审候选查询合并、列表去 raw（灰盒改 class_name 单列）；前端批次页四 tab 懒加载+客户端分页（50/页）、修复组候选面板懒渲染+防抖、四页排序纯重渲不 refetch。
- **未评审直推检测**（2026-10-26，迁移 0033/0034）：规则=非评审人开发者不允许直推，必须 PR 由评审人合入（GitCode 侧已由用户调整角色权限收口）。判定=批次分支 `rev-list --first-parent --no-merges baseline..branch` 集合 ∩ 非 chore ∩ 作者≠库评审人（`AuthorIsReviewer`，AliasMaps 映射比对）——PR 合入带入的 commit 在第二父侧不命中。PR 驱动模式 commit 不入库，批次级计数 `scan_batches.direct_push_count` 每轮同步（含 head 未变快速路径）重算自愈；commit_scan 模式下另有 `fix_commits.direct_push` 行级标记。展示：批次页头红条 + admin 批次表「未评审直推」列 + 库管理内嵌批次行/工作台批次 tag 变红 + 修复组 commit 红标与列表筛选。
- **工作台**：统计卡随筛选聚合刷新（确认问题/PR/三类用例待测试数与进度等 8 张一行）；四类条目顺序统一为黑盒→灰盒→白盒用例→白盒问题（统计卡/批次 tab/过程矩阵/文案）；库列链接行 `../` 格式折行。

**遗留待办**：commit_author_whitelist 待用户提供我方 git author 清单配生产；feature-gap（暂缓）；待确认通知提醒；PR 驱动修复组灰度观察；UX 清单 `todo/20260911.md` 按 T0（8 条正确性）→T1（4 条卡死/草稿）→T2 专项包 顺序修（#25/#86/#10 曾误标已修，实际未修，列入 T0）。

**前端约定（2026-09-09 定，09-11 补字体回退）**：
- **字体栈**：正文 `"Segoe UI",-apple-system,"Helvetica Neue",Arial,"PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif`；等宽 `ui-monospace,Menlo,Consolas,monospace` **末尾必须接正文中文字体回退**（mono 里的中文如「无待确认」无等宽字形，否则回退浏览器默认字体跨机不一致）；`pre,code` 同样。按钮列不要挂 `.mono`（按钮 font-family:inherit 会继承等宽栈）。
- **批次删除**：入口在 admin「同步状态」表每行（级联软删 `cascadeDeleteBatches`），批次详情页头部也有（admin）。
- **链接约定**：蓝色 `.link` = 详情页入口；表格行本身不可点（误触+文本选择问题）。左侧导航 sticky 吸顶。
- **JS 字符串嵌 onclick**：用 `jsStr()`（先 JS 转义再 esc），直接 `esc()` 的 `&#39;` 会被属性解码还原断句。
- **问题/用例详情归属行**：库名（跳批次）+ 库类型 tag + 来源线 tag + 版本·分支；后端 `GetIssue` 联表带出。
- **多卡片表格列宽对齐**（如批次黑盒/灰盒用例表）：`table-layout:fixed`（`LISTCOLS[x].tableCls='fixed-tbl'`）+ 各列 `thStyle` 显式宽度 + `table{width:100%}`，缺任一都会退回按内容自适应。
- **路由竞态/滚动**：`renderInto` 带 seq 代次检查（慢页面旧响应不覆盖新页面）；原地重载用 `reloadKeepScroll(() => pageXxx())` 保持滚动位置（必须传函数，直接传 promise 会先执行渲染「加载中」压塌文档高度）。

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
- SQLite 单连接（MaxOpenConns(1)）会自死锁——「rows 迭代中再查库」的模式（导出等）在单连接下全局卡死，已回退；靠 busy_timeout=120s 吸收写竞争。
- 按 JSON 解析 raw 列的 SQL（列表/导出）必须加 `json_valid` 守卫——兜底解析的行 raw 可能是 markdown/TS 原文，一行坏数据整查询报 malformed JSON。
