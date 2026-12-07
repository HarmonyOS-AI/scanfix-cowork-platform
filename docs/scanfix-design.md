# scanfix 平台设计文档

> VOD-SCAN 扫描修复协作平台。项目名 `scanfix`，仓库名 `scanfix-platform`。
> 技术底座复用 sister-platform（Go + SQLite 单二进制 + go:embed 前端 + 阿里云单文件部署）。

## 1. 背景与目标

VOD-SCAN 对 flutter / RN / 原生 SDK 三方库的鸿蒙化原始仓 A 的备份仓 B 进行问题扫描与测试用例生成，产出四类结果：**白盒问题、白盒 Bug Demo、黑盒用例、灰盒用例**。扫描基于某个框架版本分支（如 0.72），产物推送到私仓（gitcode.com/example-scan 组织）的扫描分支（命名如 `br_rnoh0.72_0824` = 框架版本 + 批次日期）。

当前痛点：产物确认（是否是问题 / 用例是否通过）、修复跟踪（commit 关联）、验证闭环（测试集 → PR → 原库测试结果）全靠线下沟通，无可视化、无状态沉淀。

scanfix 平台目标：

1. **拉取展示**：定时拉取私仓扫描分支，解析 `.ohos-scan/` 产物，网页展示每个库每个扫描批次的四类结果（四个标签页）。
2. **双角色确认**：开发 / 测试两个角色**分列**确认（白盒问题：是否是问题 + 类型 + 等级 + 说明；用例：通过 / 不通过），纵览只看两列最终结果。
3. **修复闭环**：拉取开发推送到扫描分支的修复 commit，AI 预审 + 人工校正 commit 与问题 / 用例的关联，跨版本分支自动聚合为修复组，跟踪修复状态。
4. **验证闭环**：解析开发提交的结构化验证测试集，测试逐条点验证结果；跟踪提交到原仓 A 的 PR 状态与原库测试结果，直至全链路闭环。

## 2. 需求全景（业务流程总览）

VOD-SCAN 是对 Flutter / React Native / 原生 SDK 三方库已鸿蒙化的原始仓 A 进行问题扫描和生成测试用例的工具，业务上分为四条线：白盒问题扫描、白盒 Bug Demo、黑盒用例、灰盒用例。原始仓 A 的备份仓 B 作为扫描输入源（VOD-SCAN 的 `repos/` 目录），四类产物全部生成在 B 的 `.ohos-scan/` 目录下。扫描基于某个框架版本分支进行（当前以 RN 0.72 为主，未来扩展 0.77/0.82），扫描完成后将 B 推送到私仓（gitcode.com/example-scan 组织）的扫描分支——分支名在基础分支上追加批次日期（如 `0.72_0824`），目前由人工通过脚本推送。scanfix 平台要做的，就是围绕这些已推送的扫描分支，把后续的**展示 → 确认 → 修复 → 验证 → 合入**整条协作链搬到线上，完整流程如下：

**① 拉取与展示。** 平台把已推送的扫描分支拉取下来（定时 `git fetch` 私仓 mirror + 解析 `.ohos-scan/` 产物），在网页上展示每个库每个扫描分支的扫描与用例情况：白盒问题、白盒 Demo、黑盒用例、灰盒用例各一个标签页——「一个库的一个扫描分支」即一个协作单元（批次）。

**② 双角色分列确认。** 开发和测试人员对每条问题/用例进行确认，且**两种角色分开填**，不是一个人填完即结束：白盒问题上，开发确认「是否是问题」并填写分析说明、问题类型、问题等级；测试同样独立确认是否是问题。三类用例（Demo/黑盒/灰盒）上，开发与测试各自点选执行结果（通过/不通过/待测试）。纵览全局时只看开发、测试两列最终结果（宏观两列）：白盒问题呈现「是问题 / 非问题 / 待确认」，用例呈现「通过 / 不通过 / 待测试」× 开发/测试两列。

**③ 修复跟踪与 AI 预审。** 确认之后，开发基于这些问题进行修复，将修复 commit 推送到私仓的扫描分支上。平台定期拉取这些 commit 记录，并初步分析每条 commit 与之前确认的问题/用例的关联：调用 AI（opencode CLI）生成**预审关联**——例如 commitA 经分析关联到白盒问题 a、b、c、d 与用例 g、h、j、k。平台为每条 commit（组）展示预审结果，开发人员通过**四个多选下拉**（白盒问题 / 白盒 Demo / 黑盒用例 / 灰盒用例）校正关联。commit 还要标记修复状态（修复完成 / 修复中）——可能要下个 commit 才完全修复，此时多条 commit 自动合并为一组来分析。由于平台定期拉取，只要出现新的 commit，就需要开发人员确认。

**④ 多版本共性与跨分支聚合。** 一个问题可能在 RN 的多个框架版本（0.72/0.77/0.82）上都出现，需要字段记录「是否跨版本共性问题」。开发原则上每个版本分支都要提交一次修复，但不可能每个分支的 commit 都逐条点一遍——因此平台自动把跨分支的相似 commit（同作者 + 时间窗口 + 标题/文件相似）聚合为一个**跨版本修复组**，开发在组级一次确认即可，组内各分支明细可展开、个别差异可单独修正；实际修复覆盖了哪些版本分支也在组内可见（不一定所有分支都改）。

**⑤ 测试验证闭环。** 修复需要测试验证：开发人员构造**结构化的验证测试集**（约定路径 `fix_verify/test-cases.json`），提交到私仓各分支；平台拉取解析并展示，测试人员逐条点验证结果（通过/不通过），确认开发修复是否闭环验证 OK。

**⑥ 原库 PR 与最终闭环。** 测试验证通过后，开发正式提交 PR 到原始仓 A 的各个对应分支并参与评审；PR 状态（评审中/已合入/已关闭，对齐 GitCode 三态）由开发在平台更新，PR 同样关联之前的白盒问题、黑盒/灰盒用例等条目。合入之后，等待原库 A 自己的测试角色出测试结果（我们的测试只管私仓），通过情况也记录在平台上——至此一条问题从扫描发现到原库验证的全链路闭环。

贯穿全程的平台能力：三角色权限（admin / 开发 / 测试，按库指派责任人）、批次迭代（新扫描批次出现时旧批次独立入库、同一问题跨批次关联）、数据统计（扫描 → 发现 → 确认 → 修复 → 验证 → 合入的漏斗流向，白盒/黑盒/灰盒分线可见）。以下章节是各环节的详细设计。



## 3. 已确认的关键决策

| 决策点 | 结论 |
|---|---|
| 数据接入 | 平台主动定时 `git fetch` 私仓扫描分支，解析 `.ohos-scan/` 产物入库；VOD-SCAN 侧零改动 |
| 「白盒demo」含义 | 白盒线 bug-demo 阶段产物（`BUG-DEMO-{key}` 用例 + HAP） |
| 批次迭代 | 批次独立入库确认；~~同一问题跨批次再现时按规则关联到「问题族」，继承共性上下文，~~确认状态重新走（**问题族已删除（2026-09-24 拍板）**，跨版本折叠职责归修复组，见第 11 节） |
| 技术栈 | 沿用 autofix：Go + SQLite(modernc 纯 Go) + 原生 HTML/JS go:embed + 版本化迁移 |
| 跨版本 commit 确认 | 自动聚合修复组：同作者 + 时间窗口 + 标题/文件相似 → 一组，组级一次确认，组内各分支 commit 继承，可单独覆盖 |
| AI 预审 | 服务器起子进程调 pi agent CLI（`pi -p` 非交互，多 provider 降级；一期为 opencode，2026-09 已替换） |
| 验证测试集 | 开发直接在私仓分支提交约定格式/路径的结构化文件，平台拉取解析展示，测试网页点验证；平台只读，提供模板下载 |
| 权限 | 三角色 admin / dev / test + 按库指派 dev_owner / test_owner（「只看我的」） |
| 库与分支注册 | admin 手动注册（网页表单 + API 双通道，同 autofix 流水线接口思路） |
| 原库 PR 跟踪 | 一期人工录入 + 点击更新状态（自动拉取会混入非我方 PR，过滤不可靠，二期再评估白名单方案） |
| 部署 | 与 autofix 同服务器（203.0.113.11）新端口 :8081，独立 systemd 服务 `scanfix` 与数据库 |
| 命名 | 项目 `scanfix`，仓库 `scanfix-platform`，服务 `scanfix`，部署路径 `/opt/scanfix/` |

## 4. 总体架构

```text
cmd/server/main.go            装配：config → db.Open(建库+迁移) → store/auth/backup/syncer → api.NewServer
internal/config               读 config.json（账号/Token/GitCode 凭证/同步周期与白名单/precheck 多后端配置/聚合参数）
internal/db                   schema.sql + 版本化迁移（铁律同 autofix：append-only、幂等；当前到 0003）
internal/store                纯 SQL 数据访问（软删/自然键 upsert/派生状态/统计；含 export.go 的 xlsx 导出查询、loadChainsBatch 批量链式加载消 N+1）
internal/auth                 三角色会话（cookie + Bearer token，凭证不入库）
internal/api                  路由/handler/中间件/在线文档（含 export_handlers.go 导出接口）
internal/gitfetch             私仓 mirror 克隆与 fetch、git show 读文件、commit log 解析（登记扫描分支 + 全分支增量收集）
internal/parser               产物解析器（whitebox / bugdemo / blackbox / graybox / testsuite，接口化）
internal/aggregate            修复组聚合（跨批次 commit 相似度聚类；~~问题族规则自动关联~~已随删族移除）
internal/precheck             AI 预审（pi agent 子进程，多后端降级，异步 job）
internal/prsync               原库 PR 自动拉取（作者白名单 + 滚动窗口，sync.pr_auto_pull 开关）
internal/backup               定时备份（VACUUM INTO，同 autofix）
web/                          内嵌前端 SPA（原生 HTML/CSS/JS）
```

> 实现偏差追认：无独立 `internal/models` 包（实体随 store 定义）；Excel 导出亦无独立 `internal/export` 包——查询在 `internal/store/export.go`、接口在 `internal/api/export_handlers.go`，列契约对齐 VOD-SCAN export.py 为 **WHITEBOX 20 列 / BLACKBOX 21 列**（export.py 注释自称 21 有误）。

**同步器**是新增核心：定时任务遍历已登记批次 → fetch → 检测新 commit → ① 产物变化则重新解析（自然键 upsert）② 产物之后的 commit 进入修复池 → 聚合 → AI 预审 → 待确认。

## 5. 角色与权限

凭证全在 `config.json`（users + tokens，role=admin/dev/test），不入库；会话内存滑动续期。UI 走 cookie，自动化走 Bearer / X-API-Token。

| 操作 | admin | dev | test |
|---|---|---|---|
| 注册库 / 批次、触发同步、指派 owner、purge、审计、备份 | ✓ | | |
| 白盒问题「开发确认」列（是否是问题 + 类型 + 等级 + 说明） | ✓ | ✓ | |
| 白盒问题「测试确认」列（是否是问题） | ✓ | | ✓ |
| 四类标签页「开发」列（用例通过 / 不通过） | ✓ | ✓ | |
| 四类标签页「测试」列（用例通过 / 不通过） | ✓ | | ✓ |
| 修复组确认（关联 + 修复状态 + 人工并组/移出） | ✓ | ✓ | |
| 测试集验证结果（测试列） | ✓ | | ✓ |
| 测试集开发自验列（可选填） | ✓ | ✓ | |
| 用例「转问题 / 关联问题」（不通过时） | ✓ | ✓ | ✓ |
| PR 录入与状态更新 | ✓ | ✓ | |
| 原库测试结果录入 | ✓ | ✓ | ✓ |

- dev / test 登录后可见全部库；「只看我的」按 dev_owner / test_owner 过滤（admin 可批量指派）。
- 每次确认落 `*_by / *_at` 归因列（同 autofix 统计归因落业务表的约定），纵览与导出据此判定阶段完成。

## 6. 领域模型

```text
libraries 库
 └─ scan_batches 扫描批次（= 库 × 私仓扫描分支，如 br_rnoh0.72_0824 → 0.72 / 0824）
     ├─ whitebox_findings 白盒问题 ──┐
     ├─ whitebox_demos  白盒BugDemo ─┤ 四类确认条目（开发列 + 测试列）
     ├─ blackbox_cases  黑盒用例 ────┤
     ├─ graybox_cases   灰盒用例 ────┘
     ├─ test_suites → test_suite_cases 验证测试集（解析自分支文件）
     └─ fix_commits 修复commit（该分支上产物之后的新提交）
          └─ 归属 fix_groups 修复组（跨批次聚合，组级关联四类条目）

~~issue_families 问题族（跨批次/跨版本关联，共性标记）~~（已删除，2026-09-24 拍板）
upstream_prs 原库PR（人工录入，关联修复组与四类条目，跟踪评审/合入/原库测试结果）
```

### 6.1 表结构要点

**libraries**：`id`(UUID) `name` `private_repo_url`(私仓B) `upstream_repo_url`(原仓A) `project_type`(flutter/rn/sdk) `dev_owner` `test_owner` + 软删/时间戳。

**scan_batches**：`library_id` `branch_name` `framework_version`(0.72) `batch_date`(0824) `base_branch`(基础分支，可选) `head_sha` `last_commit_at` `last_synced_at` `sync_status` `sync_error`。唯一索引 `(library_id, branch_name)`。分支命名现状不统一（`br_rnoh0.72_0824` / `0.72_0823dev_0824` / `br_0.72_0824` 混用），**框架版本与批次日期由 admin 登记时人工标注，不做名称解析**。

**whitebox_findings**：`batch_id` `finding_key`(如 C03-M01-P01-005；用例转出为批次内 P-NNN) `title` `problem_type`(crash/malfunction/**case_found**——第三种为用例转出的问题，见 6.2) `checklist_category` `file` `line` `symbol` `description` `raw`(JSON 快照) `needs_review`(产物更新且已有确认时置 1) + 开发列（`dev_verdict` 是问题/非问题/待确认、`dev_problem_type`、`dev_severity`、`dev_note`、`dev_confirmed_by/at`，另加分析四列 `dev_ptype_analysis`/`dev_impact_analysis`/`dev_priority_analysis`/`dev_fix_plan`，迁移 0020）+ 测试列（`test_verdict`、`test_note`、`test_confirmed_by/at`——**只读保留历史，写入口已随单一口径下线**）~~+ `family_id`~~（列已随删族 DROP）。唯一 `(batch_id, finding_key)`。

**whitebox_demos / blackbox_cases / graybox_cases**：结构同 6.1 表定义，均带 `dev_result/test_result` 双列，另含两个问题引用列：`related_finding_id`（测试执行不通过时**关联既有白盒问题**，展示用）与 `derived_finding_id`（**转出为新问题**——在 whitebox_findings 建一条 `problem_type='case_found'` 的问题，`test_verdict` 预填「是问题」，进入统一状态机与修复流程；转出动作由测试/开发在用例详情发起）。

> 修订（2026-09-28，迁移 0023/0025，todo/20260924.md M8/M9/M11）：上述两列已 DROP（存量未投产不搬运），用例↔问题改 **M:N 关联表 `case_issue_links`**（`case_type/case_id/finding_id/role/created_by/created_at`；role=source 转出、role=related 关联既有问题）。**对称 M:N（0025）**：转出/关联只是来源标记、基数一致——允许一转多、source+related 共存，仅防呆「同用例+同问题+同角色不重复」；最小关联原则（一条用例的失败通常只归因一个问题）由前端软提示引导，不做硬限制。转出问题改批次内 **P-NNN** 独立编号（不再 `CASE-{case_key}`，存量 CASE-* key 不回改），判定默认开发操作=「是问题」/测试操作=「待确认」，**不再写 test 三列**；转出弹窗当场可编辑问题字段（标题/描述/判定/类型/等级/根因/资料/4 分析字段/确认类型）。三用例表新增 `dev_confirm_type`（开发确认类型：库问题/用例问题/非问题）。`whitebox_demos.finding_id`（产物直关联）保留。解除关联 `DELETE /api/cases/{type}/{id}/links/{findingId}`（零关联 case_found 当场提示可删除）；删除转出问题 `DELETE /api/findings/{id}`（仅 case_found、须先解除全部用例关联，fix_links 一并清理、行软删）。

~~**issue_families**：`library_id` `title` `is_cross_version`(是否跨版本共性) `cross_versions`(JSON，如 ["0.72","0.77"]) `note`。问题条目挂 `family_id`；`is_cross_version / cross_versions` **由族内问题所在批次的 framework_version 集合自动计算维护**（集合大小 >1 即共性），不手工填写。~~（**表已删除（2026-09-24 拍板，迁移 0022）**，跨版本折叠职责归修复组 fix_links M:N。）

**fix_groups**：`library_id` `title`(代表 commit 标题) `status`(待确认/修复中/修复完成) `dev_confirmed_by/at` `ai_precheck_status`(pending/done/failed) `ai_precheck_result`(JSON) `ai_precheck_at`。**组生命周期**：新建即「待确认」；开发确认后转「修复中/修复完成」；**「修复完成」的组关闭，不再接收新 commit 聚合**（后续 commit 一律开新组）；admin/组确认人可重开（完成→修复中）。

**fix_commits**：`fix_group_id` `batch_id` `sha` `author_name` `author_email` `message` `committed_at` `files_changed`(JSON) `diff_stat`。唯一 `(batch_id, sha)`。**关联统一走 fix_links 表**（组级 + commit 级都在一张表），fix_commits 不存关联字段。

**fix_links**：`owner_type`(group/commit) `owner_id` `target_type`(whitebox_finding/whitebox_demo/blackbox_case/graybox_case) `target_id` `source`(ai/dev) `confidence`。语义：**group 行 = 组级关联（四个多选下拉）；commit 行 = 单 commit 覆盖/补充**（读取时：组内某 commit 有 commit 行 → 该 commit 用自己的关联替代组级，否则继承组级）。

**test_suites / test_suite_cases**：suite 存 `batch_id` `path` `commit_sha` `parsed_at`；case 存 `case_key` `title` `related`(JSON，开发在文件里声明的关联问题/用例 key) `raw` + 测试验证列（`test_verdict` 通过/不通过/待测试、`test_note`、`verified_by/at`）+ 开发自验列（可选填）。

**upstream_prs**：`library_id` `pr_url` `pr_title` `target_branch`(原库目标分支) `status`(评审中/已合入/已关闭) `submitted_by/at` `updated_by/at` `upstream_test_result`(通过/不通过/待定/无结果) `upstream_test_note` `upstream_test_at` + 关联（`fix_group_id` + fix_links 多选）。

### 6.2 派生状态（纵览口径）

> **修订（2026-09-28，R4 终版单一口径，todo/20260924.md）**：「任一方/双方都」双列口径已废弃。有效问题 = **`dev_verdict='是问题'`**（单一规则无特例：白盒问题=开发判、用例=测试判；白盒 test-confirm 接口已下线，DB test 列只读保留历史）；`dev='非问题'` → 非问题关闭；其余 → 待确认。case_found 转出问题不再有「转出即有效」特例——转出表单里开发操作默认判「是问题」、测试操作默认「待确认」。漏斗只保留「确认有效」一行。

- **白盒问题综合状态**（判定按序短路）：
  1. ~~任一方（dev/test）=「是问题」~~ → **开发判「是问题」**→ `有效问题`（进入修复流程，沿链推进）；
  2. ~~双方都确认过且均=「非问题」~~ → **开发判「非问题」** → `非问题关闭`（终态）；
  3. 其余 → `待确认`。
- **有效问题链路推进**：`待修复(即有效问题初始) → 修复中(挂修复组) → 修复完成 → 验证通过(测试集) → PR已提交 → 已合入 → 原库测试通过(终态)`。**推进事件表**（谁的动作触发哪次推进）：

| 状态跃迁 | 触发事件 |
|---|---|
| → 修复中 | 修复组确认时关联了该问题（组级或 commit 级 fix_link 建立） |
| → 修复完成 | 关联的修复组 status=修复完成 |
| → 验证通过 | 该问题关联的验证测试集条目（`related` 含其 key）≥1 条且全部 `test_result=通过` |
| → PR已提交 | 有 PR 关联该问题所在修复组/条目且 PR 已录入 |
| → 已合入 | 该问题关联的全部 PR 中最新一个 status=已合入 |
| → 原库测试通过 | 已合入 PR 的 `upstream_test_result=通过`（终态） |
| **回退** → 修复中 | 原库测试不通过（自动）；或 PR 未合入被拒时开发在修复组手动「重开」 |

- **用例综合**：开发列 + 测试列两列并排展示；双方均通过 → 通过；任一不通过 → 不通过；否则待测试。**不合并成单列**。用例（Demo/黑盒/灰盒）**测试执行不通过**时：可「关联既有白盒问题」或「转出新问题」（`problem_type='case_found'`，走上面同一状态机），转出后用例自身状态保持「不通过」，修复验证后由测试改判「通过」闭环——这是黑盒/灰盒用例失败进入修复流程的机制。（修订 2026-09-28：关联/转出关系落 `case_issue_links` 表，转出问题编号 P-NNN，判定默认按操作角色，详见 6.1 修订注记。）
- 派生逻辑集中在 store 层拍平视图（同 autofix `issueRowBase` 模式），供列表 / 导出 / 统计复用。
- **统计漏斗口径对齐**：~~漏斗中「确认有效」=任一方是问题（同上）；「测试确认有效」=`test_verdict=是问题` 的子集，两个口径并存展示、不混用。~~（修订 2026-09-28：单一口径后漏斗只有「确认有效」一行，`test_verdict` 口径行已删，DB test 列只读保留历史。）

### 6.3 问题生命周期与页面层次（2026-09-28 新增，todo/20260924.md M5）

**四种条目都是「问题发现渠道」**（白盒扫描/白盒 Demo/黑盒用例/灰盒用例），汇聚为统一的问题单实体（`whitebox_findings` 表，扫描发现 + 用例转出 case_found 同住一表、同一状态机）。流水线：

```
四渠道发现（候选/inbox）→ 确认问题（批次级正式问题单）→ 问题总表（全局明细）→ 修复组（M:N 关联问题，跨版本折叠）→ PR 闭环
```

**各层基数关系**：

| 关系 | 基数 | 说明 |
|---|---|---|
| 批次 → 渠道条目 | 1:N | 四 tab 各管各的 |
| 扫描候选 → 确认问题 | 1:1 | 同一行状态「毕业」（开发判「是问题」），不新建 |
| 用例 → 问题 | M:N | `case_issue_links` 对称关联：转出=role source、关联=role related，一转多+共存，仅防同角色重复；转出编号 P-NNN |
| 确认问题 → 问题总表 | 视图 | 无实体，全局平铺投影（默认只显示确认问题，口径下拉可看候选/全部） |
| 问题/条目 ↔ 修复组 | M:N | `fix_links`（组级默认 + commit 行 override）；跨版本折叠职责在修复组（问题族实体已删除） |
| commit/PR → 修复组 | N:1 | 相似聚合为一组 |
| 修复组 → PR | 1:N | 跨版本组每分支一条 PR，组状态由 PR 联动 |

**页面映射**：批次页 tab 顺序 = 渠道顺序 + 产出——白盒问题 / 白盒 Demo / 黑盒用例 / 灰盒用例 / 报告 / **确认问题**（四渠道平级，确认问题独立成 tab，口径=开发判「是问题」，可切候选/全部）；问题总表（#/allfindings）= 全局确认问题明细。问题详情页：case_found 的「AI 扫描分析与确认」tab 左栏放全部关联用例内容卡（无扫描产物），白盒问题放扫描分析；修复与验证/时间线两类问题共用。

**「白盒问题」一词三层含义的约定**：表/数据层=whitebox_findings（含 case_found）；页面层=批次页「白盒问题」tab（仅扫描发现，不含转出）；扫描类型列=产物分类（crash/malfunction），开发确认的「问题类型」是人工判定枚举（dev_problem_type），两者不同字段不同语义。

## 7. 数据接入：同步与产物解析

### 7.1 git 拉取

- 每库一个 mirror 克隆：`data/repos/<library>.git`（`git clone --mirror`），同步时 `git remote update --prune`。
- 读产物用 `git show <branch>:<path>` 逐文件读，**不 checkout**，省磁盘且避免工作区污染。
- 凭证：GitCode 用户名 + Access Token（https），配 `config.json`，chmod 600。
- 周期：默认 30 分钟（可配），admin 可手动触发；单库串行、多库并行（并发上限可配）。
- **凭证卫生**：GitCode token 只进 mirror 的 remote URL，日志输出一律 redact（`https://user:***@...`）；删库（admin purge）时同步删除 `data/repos/<library>.git` 物理目录。备份只备 DB——mirror 可由私仓重建，不备份。
- **软删级联范围**：删库 → 级联软删其 scan_batches、四类条目、test_suites/test_suite_cases、fix_commits（经批次）、fix_groups、~~issue_families~~（已删表）、upstream_prs；删批次 → 级联软删该批次的四类条目、test_suites/cases、fix_commits。fix_links 无软删列（物理行，随 owner/target 软删后不再展示）。级联在单事务内执行。

### 7.2 产物解析器（接口化，Go 实现）

| 解析器 | 输入（分支上路径） | 产出 |
|---|---|---|
| WhiteboxParser | `.ohos-scan/review/current/manifest.json` → `review/runs/<id>/stages/review-findings.json`（索引）→ `review/runs/<id>/stages/findings/review-finding-*.json`（单条，与原始 Finding 同构，**含 defect_kind 中文缺陷类别**）；无 review 时 fallback `crash|malfunction|fault-analysis/<run>/stages/findings/index.json`（`{count, findings:[{id,file,title,problem_type,source_phase}]}` 清单，各取最新 run、按 id 去重）→ 单条 file；fault-analysis 单条的 `fault_pattern`/`actual_behavior` 分别回填类别/描述 | whitebox_findings（复核优先，原始兜底） |
| BugDemoParser | 仓库根 `bug_demo/` 工程。**三种用例格式并存**（解析按 ②→①→③ 优先级兼容）：① `data/testCases.ts` + `data/cases/chunk_*.ts`（**TS 常量非 JSON**，TestCase 含 id/displayId/title/level/moduleCode/testSteps/expectedResult/normalExpected/reproObservation）；② `bug-demo-cases/index.json` + `items/*.json`（JSON 索引，20 字段最全，**优先解析**）；③ 单文件 `data/cases.ts`（CaseMeta）。HAP 在 `bug_demo/` 或仓库根 `outputs/*whitebox*.hap`（**部分 signed**，名不统一），排除 `.bug_demo.building-*` 暂存目录。注意：实测 `.ohos-scan/` 下**无** bug-demo stage 目录；datetimepicker/flash-list 等**只有工程无用例数据**（容忍缺失） | whitebox_demos（case_key=`BUG-DEMO-{type}-{finding-id}`，三格式一致） |
| BlackboxParser | `.ohos-scan/test-cases.json` + `demo-gen.json` | blackbox_cases（含 demo 编译状态） |
| GrayboxParser | `.ohos-scan/graybox-report.md` | graybox_cases（**用例在 markdown 表格行**：`\| GB-Cxx-nnn \| 场景 \| APIs \| 断言 \|`，按行提取；详情展示报告原文） |
| TestSuiteParser | 约定路径（建议仓库根 `fix_verify/test-cases.json`，一期与开发约定后固化） | test_suite_cases |

- 解析以 `revision_fingerprint` / 产物文件内容哈希判断新鲜度；同批次产物更新时按自然键 upsert，**人工确认字段保留**，产物内容变化的条目打 `needs_review` 标记提示复核。
- 解析器统一接口 `Parse(ctx, fileReader) ([]Entity, error)`，新增产物类型只加解析器不动同步框架。

### 7.3 修复 commit 识别

- 批次首次同步时记录「产物基线 commit」（`git log -1 --format=%H -- <产物目录>` 中最后一个），存 `scan_batches.baseline_sha`。**基线一经记录不前移**——防止后续 VOD-SCAN 补推产物导致漏收修复 commit。**force push / 分支重建导致基线祖先校验失败时，由 admin `POST /api/batches/{id}/reset-baseline` 清空基线与 head，下次同步重新定位产物基线**。
- 基线之后的新 commit 逐条判定（`git log --no-merges`——**merge commit 无 numstat，不入池**），**判定优先级**：
  1. 作者命中黑名单（`sync.exclude_authors`，如 `vodscan@local` 工具开发提交，message 无规律前缀挡不住）→ **跳过**；
  2. **作者白名单**（`sync.commit_author_whitelist`，git author name 或 email，大小写不敏感；2026-09-03 新增）——**非空时未命中即跳过**，同步末尾并清理存量非白名单 commit（级联软删空组）；为空则放行；
  3. message 命中前缀黑名单（`sync.exclude_prefixes`，默认 6 前缀：`chore(vodscan):` / `chore: 提交扫描 HAP 产物` / `chore: add .ohos-scan` / `chore: upload HAP outputs` / `chore: prepare br_` / `feat: add bug_demo(whitebox)`）→ **跳过**（纯工具提交）；
  4. 改动文件**全部**位于产物目录（8 个：`.ohos-scan/`、`outputs/`、`bug_demo/`、`example_scan/`、`ohos_graybox/`、`signed-hap/`、`fixed-hap/`、`fix_verify/`；仅改 `.gitattributes`/`.gitignore` 也算非源码）→ **跳过**（纯产物提交，如 VOD-SCAN 补跑阶段）；
  5. 其余（含混合提交：既改产物又改源码）→ **入修复池**。
- `git log --numstat` 对非 ASCII 路径输出 C 风格八进制转义（`core.quotepath`，如 `"signed-hap/\347\201\260...hap"`），解析时须先 `unquoteGitPath` 解码再做目录归属判断，否则误判入池。
- 产物新鲜度检测**独立于基线**：每次同步对比 head 上产物文件内容哈希，变化即触发重解析（见 7.2）。
- commit 元数据（sha/author/message/time/files/diff_stat）入库 `fix_commits`，diff 全文不落库（预审时按需 `git show`）。
- **收集范围（2026-09-03 扩展）**：`sync.all_branches`（默认 true）时，除登记扫描分支外，对库内其余分支做增量收集（`git log branch --since=T ^refs/heads/<扫描分支> --no-merges`——`^ref` 必须在 `--` 之前），SHA 全库去重，按分支名所含框架版本归属批次（fix_0.72→0.72 批次，无匹配归最早批次），入池后走同一聚合/预审通道。

## 8. 修复闭环：聚合 → AI 预审 → 确认

### 8.1 跨版本聚合（解决「不能每个分支都点一遍」）

同库内跨批次（0.72/0.77/0.82 扫描分支）的 commit 聚合规则：

1. 同作者（email 归一）；
2. commit 时间窗口 ≤ 72h（可配）；
3. 标题相似（归一后包含/编辑距离）**或** 改动文件集合 Jaccard ≥ 0.5。

满足 → 并入同一 `fix_group`（已存在**未完成**组优先并入，否则新建；「修复完成」的组已关闭，不参与聚合——后续 commit 开新组）。组级一次确认：**四个多选下拉**（白盒问题 / 白盒Demo / 黑盒用例 / 灰盒用例）+ 修复状态（修复中 / 修复完成）。组内各分支 commit 自动继承组级关联；个别分支差异可展开单 commit 覆盖（commit 级 fix_links 行替代组级，语义见 6.1）。开发还可**人工调整归组**（把 commit 并入既有组 / 移出成新组），修正自动聚合的偏差。

聚合在每次同步后增量重算；参数（窗口/阈值）配 `config.json`。

> **2026-09-03 追认**：commit 收集口径已从「仅登记扫描分支」扩为**全分支增量收集**（`sync.all_branches` 默认 true）——开发推到独立修复分支（fix_0.72 等）或版本基分支直推的修复也入池；并新增**修复 commit 作者白名单**（`sync.commit_author_whitelist`，git author name/email）挡住上游维护类噪音提交（docs/README/release 等），同步末尾自动清理非白名单存量并级联软删空组。

### 8.2 AI 预审（pi agent；一期为 opencode CLI，2026-09 已替换）

- 新建修复组 → 异步 job 起子进程 `pi -p "<prompt>"`（`@earendil-works/pi-coding-agent`，非交互，超时可配）。
- **多后端降级/分路由**：`opencode.backends` 配置多 provider（生产：kimi-for-coding 主 / volceapi 备，fallback 降级或 roundrobin 分路由）；backends 为空时退化为单后端 `{bin: opencode, args: [run]}`（一期旧语义，向后兼容）。模型配置在服务器 `~/.pi/agent/models.json`。
- **Prompt 输入（规模控制，防 token 爆炸）**：commit message + diff（截断，默认 24KB 可配）+ 该库**未闭环**条目清单（key + title + file:line）。条目先按相关度初筛：commit 的 `files_changed` 与条目的 `file`/`coveredApis`/`module` 文本重叠优先，最多送 80 条（可配），超出截断并注明。单个库有效条目通常 <150，初筛后可控。
- 要求输出 JSON：`{links: [{target_type, target_key, confidence, reason}], fix_status_hint}`。
- **输出解析容错**：剥可能包裹的 \`\`\`json 代码块、截取首个完整 JSON 对象再解析；解析失败按 `failed` 处理。
- **频控**：全局预审队列**串行**（并发 1，可配）；同库 10 分钟窗口内多次同步产生的组变化合并为一次预审（debounce）；预审结果写 `ai_precheck_result`，作为四个下拉的**预选值**。
- 失败 / 超时 → `ai_precheck_status=failed`，开发手动全选（降级路径保证可用）；预审 `pending` 时不阻塞人工确认（UI 标注「AI 预审进行中」）。
- 失败组可单组重试（`POST /api/fix-groups/{id}/precheck`）或批量重试（`POST /api/admin/precheck-retry-failed`，2026-09-03 新增）。
- 服务器需装 pi 并配好 models.json；后端不可用时预审批量失败，admin 页面可见告警 + 一键重试。

### 8.3 确认与推进

- 开发在「修复组」页处理待确认组（新组出现即高亮，定期同步保证及时性）。
- 修复状态流转：`修复中 → 修复完成`；多 commit 部分完成的场景由聚合组表达（组内 commit 齐了才点完成）。
- 关联建立后，反向更新问题条目综合状态（`待修复 → 修复中`）。

## 9. 验证测试集

- 开发在私仓各扫描分支提交结构化文件（建议路径 `fix_verify/test-cases.json`，格式沿用 test-cases.json 风格）：

```json
{
  "suite": {"id": "fix-verify-0.72_0824", "name": "react-native-modal 修复验证"},
  "cases": [
    {"id": "FX-001", "title": "边缘手势除零验证",
     "related": ["C03-M01-P01-005", "F-01-01"],
     "steps": [{"action": "...", "checkpoint": "..."}],
     "expected_result": "..."}
  ]
}
```

- 平台拉取时解析入库：suite 按 `(batch_id, path)` 唯一——**同批次同路径重复提交（测试集迭代）时更新** `commit_sha/parsed_at` 而非新建；case 按 `(suite_id, case_key)` upsert，**人工验证结果保留**；文件中已消失的 case 软删（审计留痕，已填验证结果的行保留历史可查）。
- `related` 字段自动建立与问题/用例的展示关联；key 在库内匹配不到时记入 raw 的 `unmatched_related` 并在前端展示警告（提示开发笔误或跨批次引用）。
- 测试在网页逐条点验证结果（通过/不通过/待测试 + 备注）；**问题推进「验证通过」的判定**：`related` 含该问题 key 的条目 ≥1 条且全部 `test_result=通过`（见 6.2 事件表）。
- 平台提供**空模板下载**（约定格式的 JSON），辅助开发「创建测集」；内容本身平台只读。

## 10. 原库 PR 与最终闭环

- 开发修复验证通过后，将修复合入/提交 PR 到**原仓 A 对应基础分支**（如 br_rnoh0.72），并在平台录入 PR 链接、标题、目标分支，多选关联修复组与四类条目（fix_links）。
- PR 状态由开发点击更新：`评审中 → 已合入 / 已关闭`（对齐 GitCode open/merged/closed 三态，不再设人工「被拒」）。**PR 未合入被拒 → 开发在关联修复组手动「重开」**（修复完成→修复中，重走修复）；之后可重新录入新 PR 并关联原修复组（或新修复组）。
- **二期已实现白名单自动拉取**（`internal/prsync`，开关 `sync.pr_auto_pull`，在同步流程末尾执行；人工录入通道保留并存）：
  - **白名单规则（2026-09-03 演进）**：主口径改为**作者白名单** `sync.pr_author_whitelist`（我方开发的 GitCode login，逗号分隔，大小写不敏感）；作者命中时**放开分支限制**（跨版本全分支跟踪，0.72/0.77/0.82/master 都收）；无作者白名单时退化为分支白名单兜底（目标分支 ∈ 该库登记批次的 `base_branch` 且源分支 ∈ 扫描分支/base 分支）。非白名单作者的自动 PR 不收，且同步末尾自动清理存量（人工录入行不动）。
  - **滚动窗口**：`sync.pr_since_days`（>0 时收「最近 N 天创建」+ 全部 open 的 PR；0=按库登记时间口径）。生产配 7。
  - 以 `pr_url` 为自然键 upsert，**不覆盖人工字段**（原库测试结果等人工录入保留）；
  - 标题归一化后自动匹配关联修复组（只关联未删除组）；
  - **状态语义修正（迁移 0003_pr_closed_status）**：GitCode PR 只有 open/closed/merged 三态，`closed`（未合入）多为重发替代 → 映射「已关闭」；存量 auto 行的「被拒」已纠偏为「已关闭」。
  - **「被拒」状态移除（迁移 0013_pr_status_drop_rejected）**：人工「被拒」语义在实践中与「已关闭」易混、判定成本高，状态收敛为 GitCode 三态映射；存量人工「被拒」归并「已关闭」。回退触发改为：**原库测试不通过 → 自动重开关联修复组**（修复完成 → 修复中，对应 6.2 回退规则）；PR 被拒场景由开发在修复组手动「重开」。
- PR 合入后，等待**原库 A 测试人员**出测试结果（我们的测试只管私仓）；结果由平台任一角色录入：`通过 / 不通过 / 待定 / 无结果` + 备注。
- 全链路终态：问题综合状态 = `原库测试通过`。原库测试不通过 → 问题回退到 `修复中`，走下一轮修复（新 commit 开新修复组，关联沿用）。

## 11. 跨批次关联与共性问题

> **本节已废弃（2026-09-24 拍板删除问题族实体）**：问题族的「位置+症状相似」聚类口径与「同一个问题」对不上，且与修复组的跨版本聚合职责重叠；当前流程以单分支扫描+人工确认为主，属过度设计。**跨版本同一问题折叠职责归修复组**（经 `fix_links` M:N 直接关联各版本问题）；共性上下文继承放弃（后续真痛可补「疑似重复」提示或轻量 `duplicate_of` 指针）；跨版本共性统计改走报表视图不落实体。以下为历史设计存档。

- ~~**问题族（issue_families）**：同库内，跨批次（0.72_0824 → 0.72_0829）或跨版本（0.72 → 0.77）再现的同一问题挂到同一族。~~
- ~~**规则自动关联（已实现 2026-09-01，`internal/aggregate`）**：同库 + `file + symbol` 一致 + 标题相似度 ≥0.7 → 命中则挂既有族、无命中族则自动建族；**白盒解析入库后自动执行**。**挂族/建族/摘族时自动重算**族内问题覆盖的 `framework_version` 去重集合 → 维护 `is_cross_version`（集合 >1）与 `cross_versions`，不手工填写。人工建族/挂族/摘族 API 通道保留。~~
- ~~二期增强（待做）：AI 关联~~ → ~~**AI 归族已实现（2026-09-03）**：`POST /api/libraries/{id}/families/ai-merge`（dev/admin）复用 pi 预审通道——既有族清单 + 未挂族问题（上限 50/100）送 pi，输出 assignments 挂既有族或建 NEW 族。族成员支持页面增删（挂入弹窗搜索本库未挂族问题 / 成员行摘出）。~~
- **确认状态不继承**：新批次条目重新走双角色确认（已确认决策，删族后仍然成立——同问题跨批次再现是独立行，各自走确认）。
- ~~修复原则对齐：优先修共性问题（跨版本），族视图按 `cross_versions` 覆盖度排序提示开发。~~

## 12. 页面设计

（视觉与交互的完整基准是 `docs/scanfix-prototype.html`，此处列结构。）

1. **工作台（库列表）**：库卡片/表格，每库显示各批次进度概览（问题确认率、用例通过率、修复组待确认数、PR 状态）；「只看我的」过滤。
2. **批次详情（库 × 扫描分支）**：四个标签页——
   - **白盒问题**：列表（编号/标题/类型/等级/文件:行号/开发确认列/测试确认列/综合状态），行内点击确认（开发：是否是问题 + 问题类型 + 问题等级 + 说明；测试：是否是问题）。等级列确认前显示「—」（等级是 `dev_severity` 人工值，非扫描产物）。
   - **白盒 Demo**：BUG-DEMO 列表（关联问题、编译状态、HAP 下载、开发/测试两列）。
   - **黑盒用例**：按模块（F-01…）分组，用例详情含步骤/预期；开发/测试两列。
   - **灰盒用例**：按类（C01…）分组（GB-C01-NNN）；开发/测试两列。
   - **问题/用例详情页**：编号点击进入——问题详情四 tab（**AI 扫描分析**：描述/Checklist/根因链（root_cause→failure_sink→observable_result）/复现步骤；**确认记录**：开发/测试双卡片含归因；**修复与验证**：关联修复组各分支 commit + 验证链（Demo/测试集/PR）；**时间线**：从扫描发现到原库测试的全事件竖轴）；用例详情页（步骤表/预期/前置 + 执行记录 + 关联问题与修复组 + **「转问题/关联问题」入口**，不通过时高亮）。
3. **修复组页**：待确认组高亮列表 → 组详情（各分支 commit 明细、AI 预审结果、四个多选下拉、修复状态、单 commit 覆盖编辑、**人工并组/移出**）。
4. **测试集页**：批次内验证测试集列表 + 逐条验证点选（含 unmatched 警告）。
5. **PR 页**：原库 PR 列表（状态/关联/原库测试结果）。
6. **数据统计页**：三线漏斗（白盒 10 阶段：扫描发现→复核→开发确认→测试确认→挂修复组→修复完成→测试集验证→PR 提交→合入→原库测试通过；黑盒/灰盒/白盒用例：生成→开发执行→测试执行→不通过关联问题→关联问题修复完成→验证通过→已合入→原库测试通过（2026-10-27 尾段展开，与白盒问题漏斗对齐））+ 按库过程矩阵（发现/确认/修复/验证/合入/原库通过/用例通过率横向对比）。口径见 6.2。
7. **admin 页**：库/批次注册、同步触发与日志、指派、审计、预审批量失败告警。

> **2026-09-03/04 页面与交互追认**（实现为准，原型为视觉基准）：
> - 新增~~**问题族专页**~~（已随删族移除）与**问题总表**（#/allfindings：跨库检索 + 库/版本/状态/等级/判定筛选 + 分页）。
> - **确认交互全站页面内联，弹窗移除**：白盒问题/三类用例详情页统一为「左内容 2/3 滚动 + 右侧 1/3 吸顶确认面板」（sticky，开发/测试两节纵列，有权限内联编辑、无权限只读归因）；列表页点确认格直接跳详情；测试集（无详情页）行内展开编辑器。问题详情「确认记录」tab 已并入右侧面板删除。
> - 问题/用例详情页头部支持「‹ 上一条 / 下一条 › + i/N」连续确认，导航口径沿用列表页筛选。
> - **批次=分支展示统一**：全站以 branch_name 标识批次（framework_version/batch_date 保留驱动统计与 cross_versions，不做分支名解析）。
> - commit/PR 一律链接化跳 GitCode 详情；工作台加字段筛选（类型/负责人/待办/搜索）与统一委派入口；修复组/PR 列表加多维筛选；全实体 CRUD 补齐（编辑库批次/删组/删 PR/改族名）。

> **2026-09-28 问题域重构追认**（todo/20260924.md，迁移 0022-0025）：
> - **批次页六 tab**：白盒问题（仅扫描发现，含「问题列表/复核台账」子视图）/ 白盒 Demo / 黑盒用例 / 灰盒用例 / 报告（四份产物报告，名称显化白盒/黑盒/灰盒归属、按渠道序）/ **确认问题**（顶级 tab，口径=开发判「是问题」，可切候选/全部）。
> - **单方口径**：白盒问题=开发判、用例=测试判；问题详情确认面板仅开发节；「测试确认」列全站下线（DB 列保留历史）。
> - **用例↔问题对称 M:N**：转出问题弹窗（宽弹窗 modal-lg）可当场编辑问题全字段（标题/描述/判定/类型/等级/根因/资料/4 分析字段/确认类型），判定默认按操作角色；关联/转出后可就地「解除」，零关联的转出问题当场提示可删除；问题详情 case_found 左栏放全部关联用例内容卡；关联提交留在用例页、转出跳新问题详情；最小关联原则软提示。
> - **列表单元格单一内容原则**：结果/类型/操作人/时间全部独立列（确认人/确认时间/判定类型/确认类型/各操作人时间列），全部进 #/listconf 列配置。
> - **导出**：批次页「导出全量」单按钮（5 sheet：白盒问题[契约+平台确认列]/白盒Demo/黑盒[契约+等级步骤预期]/灰盒/确认问题）；原契约导出保留给总表筛选导出。

## 13. API 设计（REST，风格同 autofix）

认证：UI cookie（`POST /api/auth/login`），自动化 Bearer / X-API-Token。

- `POST|GET /api/libraries`，`GET|PUT|DELETE /api/libraries/{id}`（admin 写）
- `POST /api/libraries/{id}/batches`（登记扫描分支，admin；支持 API 批量注册，同 autofix ingest 思路）
- `POST /api/sync/run`（手动触发，admin）、`GET /api/sync/status`
- `GET /api/batches/{id}/findings`（**纯白盒问题**列表 + 筛选/分页）；三类用例独立走 `GET /api/batches/{id}/cases?tab=demo|blackbox|graybox`（实现偏差追认：不再是 findings 的 tab 参数）
- `PUT /api/findings/{id}/dev-confirm`、`PUT /api/findings/{id}/test-confirm`（白盒问题双列）
- `PUT /api/cases/{type}/{id}/dev-confirm`、`PUT /api/cases/{type}/{id}/test-confirm`（demo/blackbox/graybox 统一用例接口）
- `GET /api/fix-groups?status=待确认|修复中|修复完成`（**中文取值**，非 pending）、`GET|PUT /api/fix-groups/{id}`（关联 + 状态 + 重开）、`PUT /api/fix-groups/{id}/commits`（人工并组/移出）、`PUT /api/fix-commits/{id}/links`（单 commit 覆盖关联）
- `GET /api/batches/{id}/test-suites`、`PUT /api/test-suite-cases/{id}/verify`（测试列）、`PUT /api/test-suite-cases/{id}/dev-verify`（开发自验列）
- `POST /api/cases/{type}/{id}/to-issue`（用例转问题：body 带 `finding_id`=关联既有；不带=新建 `problem_type='case_found'` 问题；修订 2026-09-28：关系落 case_issue_links，转出编号 P-NNN，可带 M9 编辑字段，契约以 docs/openapi.yaml 为准）
- `GET /api/issues/{id}`（问题详情：raw 快照 + 根因链 + 确认记录 + 关联修复组/commit + 验证链 + 时间线聚合）
- `GET /api/stats/funnel`（三线漏斗 + 按库矩阵，口径见 6.2）
- `POST|GET /api/upstream-prs`、`PUT /api/upstream-prs/{id}`（状态 + 原库测试结果）
- `GET /api/stats`（进度/质量统计）、`GET /api/export/*.xlsx`（二期）
- `GET /api/meta/filters`、在线 OpenAPI 文档（同 autofix docs.go 模式）
- **2026-09-03/04 新增**（完整契约以 `docs/openapi.yaml` 为准）：`GET /api/findings`（问题总表）、`GET /api/stats/members`（按人产出）、`GET /api/libraries-progress`（全库进度单请求）、`POST /api/libraries/assign-owners`（统一委派）、`DELETE /api/fix-groups/{id}`、`DELETE /api/upstream-prs/{id}`、~~`PUT /api/families/{id}`~~（已随删族移除）、`POST|DELETE /api/fix-groups/{id}/links`（问题详情挂/摘组）、~~`POST /api/libraries/{id}/families/ai-merge`（AI 归族）~~（已随删族移除）、`POST /api/fix-groups/{id}/precheck`（单组重试）、`POST /api/admin/precheck-retry-failed`（批量重试）、`POST /api/batches/{id}/reset-baseline`。

## 14. 部署方案

- 服务器：~~与 autofix 同台阿里云（203.0.113.11）~~ **已迁移 203.0.113.10（2026-09-03，老机已停用）**，端口 :8081，自签 TLS（复用 tlscert 思路）。
- 目录 `/opt/scanfix/`：`scanfix`（二进制）、`config.json`（chmod 600）、`data/app.db`、`data/repos/`（mirror 克隆）、`backups/`。运行用户 admin。
- systemd 服务 `scanfix.service`（复用 autofix 单元模板改端口/路径）。
- 服务器依赖：`git`（GitCode 凭证拉私仓）、node v22（/opt/node）+ **pi 0.74.2**（AI 预审，`~/.pi/agent/models.json` 配 kimi-for-coding 主 / volceapi 备；一期为 opencode，已替换）。
- `build-linux.sh` 从 autofix 复制改造：服务名/路径/端口参数化，保留迁移门禁、`--push --restart`、`--status` 等开关；`--push-db/--pull-db` 同样仅限播种/灾备。
- 数据库变更铁律照搬 autofix：schema.sql + migrations.go append-only 幂等迁移，绝不拉推整库。

## 15. 一期 / 二期划分

**一期（MVP）**：✅ **已全部完成（2026-09-01）**——库/批次注册（网页+API）、定时同步 + 四类产物解析、四标签页双角色确认、修复 commit 拉取 + 聚合修复组 + 人工确认（四多选）、AI 预审（含降级；一期 opencode，2026-09 已换 pi agent 多后端）、测试集解析 + 测试验证、PR 人工录入 + 状态 + 原库测试结果、基础统计、~~问题族人工建族/挂族~~（已随删族移除，2026-09-24）。

**二期**：
- ~~✅ 问题族规则自动关联（2026-09-01）：同库 file+symbol 一致 + 标题相似 ≥0.7 → 挂既有族或自动建族，白盒解析入库后自动执行（见第 11 节）。~~（已随删族移除，2026-09-24）
- ~~✅ AI 归族（2026-09-03）：复用 pi 通道，见第 11 节；问题族专页 + 成员增删同步落地。~~（已随删族移除，2026-09-24）
- ✅ PR 自动拉取（2026-09-01；2026-09-03 升级为作者白名单 + 滚动窗口 + closed→已关闭语义）：详见第 10 节。
- ✅ Excel 导出（2026-09-01）：列契约对齐 VOD-SCAN export.py——**WHITEBOX 20 列 / BLACKBOX 21 列**（export.py 注释自称 21 有误）：来源/编号/库名/责任人/AI判定/测试判定/issue/PR 闭环字段；`GET /api/export/whitebox.xlsx|blackbox.xlsx`。
- ✅ 2026-09-03/04 集中迭代：全分支增量收集 + commit 作者白名单、批次=分支展示统一、确认全站内联（吸顶面板+上一条/下一条）、全实体 CRUD 补齐、预审批量重试、性能优化（loadChainsBatch 消 N+1，生产漏斗 1123ms→51ms；全库进度单请求）、统一委派 + 工作台筛选、问题总表、按人产出统计。
- ⏳ feature-gap（暂缓）、待确认通知提醒、表头排序、图片附件+灯箱（可移植 autofix attachments）、导出筛选联动、审计清理：仍为待办。

## 16. 风险与开放问题

| 风险 | 应对 |
|---|---|
| 分支命名不统一（br_rnoh0.72_0824 / 0.72_0823dev_0824 / br_0.72_0824 混用） | 登记时人工标注 framework_version / batch_date，不做名称解析 |
| 灰盒用例在 markdown 报告中，结构化弱 | 解析 GB-C01-NNN 编号清单，详情展示报告原文 |
| bug-demo 用例三种格式并存（① `testCases.ts`+`cases/chunk_*.ts` TS 常量非 JSON；② `bug-demo-cases/index.json`+`items/*.json` JSON 索引；③ 单文件 `cases.ts` CaseMeta） | 解析器按 ②→①→③ 优先级兼容三格式；HAP 在 `bug_demo/` 或仓库根 `outputs/*whitebox*.hap`（部分 signed），排除 `.bug_demo.building-*` 暂存目录；长期可推动 VOD-SCAN 统一 JSON 导出 |
| 私仓 mirror 磁盘占用（25+ 库） | mirror 不 checkout；必要时评估 `--filter=blob:none`（GitCode 支持性待验证） |
| AI 预审后端不可用（pi provider 失效/登录过期） | 多后端自动降级（kimi 主 volceapi 备）；全挂则预审失败降级手动；admin 页告警 + 批量重试 |
| VOD-SCAN chore 提交混入修复池 | message 前缀黑名单可配 |
| 同批次产物重扫覆盖 | 自然键 upsert + 人工确认保留 + needs_review 标记 |
| 测试集路径/格式未与开发约定 | 一期固化 `fix_verify/test-cases.json` 约定 + 平台模板下载 |
| 预审 prompt 规模失控（大库条目多） | 只送未闭环 + 相关度初筛 + 80 条上限（可配）；diff 截断 24KB |
| fallback 双扫描器 finding_key 撞车 | crash(C 前缀)/malfunction(MF 前缀) 天然错开；仍冲突时以 scanner 目录名前缀消歧 |
| bug-demo 用例 key 引用的 finding 未入库（如 review 重跑后 id 变化） | finding_id 容错置空 + needs_review 标记 |
| 测试集 related 引用笔误 | unmatched_related 记录 + 前端警告 |
| 自动聚合误判（不相似却归组 / 相似却未归组） | 组可人工重开/并组/移出；聚合参数可配 |
| 混合提交（产物+源码同 commit）误判 | 判定规则见 7.3：黑名单优先，纯产物目录跳过，混合入池 |

## 17. 与 sister-platform 的复用清单

直接复制改造：`internal/db`（迁移框架）、`internal/auth`（会话，扩 dev/test 角色）、`internal/api`（路由/中间件/SPA/docs 骨架）、`internal/backup`、`internal/tlscert`、`build-linux.sh`、`deploy/systemd`、前端 SPA 壳（登录/列表/详情布局）。全新实现：gitfetch 同步器、五类产物解析器、聚合器、AI 预审（pi agent）、四标签页与修复组交互。

