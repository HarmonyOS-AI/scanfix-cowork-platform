# scanfix 平台设计文档

> 本文描述当前已实现的业务与技术设计。历史方案只保留在第 18 节的简要决策沿革中；当前开发约束以 `AGENTS.md` 为准，API 契约以 `docs/openapi.yaml` 为准，数据库以 `internal/db/schema.sql` 和 `internal/db/migrations.go` 为准。

## 1. 背景与目标

VOD-SCAN 对 Flutter、React Native、原生 SDK 三方库的鸿蒙化代码进行扫描，生成白盒问题、白盒 Bug Demo、黑盒用例、灰盒用例及验证测试集等产物。原始仓 A 接收最终修复 PR，备份私仓 B 是扫描输入和产物来源；平台只主动同步 B，A 的 PR 通过 GitCode API 获取。

scanfix 的目标是把原本分散在线下和仓库中的协作过程统一沉淀到平台：

- 产物按库和扫描批次展示，人工确认状态可持续跟踪。
- 修复组、AI 预审、修复轮次和测试复核形成可回溯的修复链。
- 验证测试集、原库 PR 和原库测试结果形成最终闭环。
- 供应商隔离、项目验收、反馈复核、待办、统计和导出支撑多角色协作。

## 2. 当前业务流程总览

平台首先通过人工登记或组织自动发现建立库和批次。批次是“库 × 扫描分支”，多包仓再通过 `product_path` 指向实际产物目录。同步器定期或按需 fetch B 仓 mirror，直接读取 Git 对象中的产物，不 checkout。解析后的条目按自然键 upsert，人工确认数据在重复同步时保留；源分支没有某类产物时，该类为空不视为同步异常。

开发在白盒问题上判定“是问题/非问题”，并填写类型、等级、根因和修复分析；白盒问题的测试确认已下线。三类用例保留开发和测试两列执行结果，用例不通过时可以关联既有问题，或转出 `case_found` 问题。四类条目统一进入修复协作，但扫描发现和转出问题仍在展示层区分。

修复以修复组为中心。旧路径可聚合同库跨分支的相似 commit；当前默认路径是 PR 驱动：开发在 A 仓提交 PR，平台按白名单和定时策略拉取，创建或并入修复组。pi agent 对 PR 标题、描述、文件和 diff 进行预审，给出四类条目关联建议，开发人工确认后才形成正式关联。PR 合入、关闭、删除和原库测试结果按规则联动修复状态。

修复过程中可登记多轮修复与验证。每轮记录修复类型、说明和附件；测试只复核最新一轮，编辑已复核轮次会重新进入待复核。验证测试集仍由开发提交到 B 仓 `fix_verify/test-cases.json`，平台只读解析，测试在网页填写结果。

问题修复之外，平台还支持库级项目验收。admin/我方 test 更新验收状态和验收问题，供应商查看并针对库或验收问题提交反馈。反馈支持多轮追加、图片附件和我方复核，不自动修改验收问题闭环或库验收状态。

贯穿全程的辅助能力包括状态驱动待办、过程漏斗、成员产出、按库矩阵、纯数据 Excel，以及异步附件 ZIP 和含图 Excel。供应商只可见本方库，我方按角色拥有管理、只读或编辑能力。

## 3. 当前关键设计决策

| 决策点 | 当前结论 |
|---|---|
| 数据来源 | 产物只从 B 仓 mirror 解析；A 仓 PR 走 GitCode API |
| 批次模型 | 库 × 扫描分支；多包通过 `product_path` 定位，跨批次确认状态独立 |
| 问题口径 | 有效问题唯一口径为 `whitebox_findings.dev_verdict='是问题'` |
| 用例关联 | `case_issue_links` 对称 M:N，支持一转多和 source/related 共存 |
| 跨版本折叠 | 由修复组和 `fix_links` 承担，不再使用问题族实体 |
| 修复组来源 | `commit` 与 `pr` 两类并存，默认开启 PR 驱动、关闭老 commit 增量扫描 |
| AI | pi agent 子进程，多 provider fallback/roundrobin，失败降级人工 |
| 权限 | 两阵营七角色，供应商库级隔离；项目验收使用独立权限门 |
| 待办 | UI 入口已下线（代码暂留，`#/todos` 重定向工作台）；后端接口保留但正常页面不再触发计算，完成清理协程已停 |
| 导出 | 直接 Excel 为纯数据；含图 Excel 和附件 ZIP 必须异步执行 |
| 技术底座 | Go + modernc SQLite + 原生 SPA + go:embed + 单二进制部署 |
| 数据库 | `schema.sql` 权威 DDL，`migrations.go` 只追加幂等迁移 |

## 4. 总体架构

```text
cmd/server/main.go          配置、DB、同步、AI、导出 worker、HTTP/TLS 装配
internal/config             服务、账号、Git、同步、AI 和聚合配置
internal/db                 schema.sql + append-only migrations.go
internal/store              纯 SQL、权限范围、业务状态、统计、待办和导出
internal/auth               cookie/Bearer/X-API-Token、DB 用户回查
internal/api                路由、权限策略、业务 handler、Swagger、SPA
internal/gitfetch           mirror、Git 对象批读、同步调度、自动发现
internal/parser             五类产物、复核台账和报告解析
internal/aggregate          commit 相似度聚合
internal/precheck           pi 预审、多后端策略、AI 同修复并组
internal/prsync             PR 白名单拉取、PR 驱动建组和状态联动
internal/exporttask         异步 ZIP/含图 Excel 持久化任务队列
internal/backup             VACUUM INTO 快照与保留份数裁剪
web                         原生 HTML/CSS/JavaScript SPA
webfs.go                    go:embed 前端和 OpenAPI
```

服务启动时执行 schema 和未登记迁移，重置进程异常留下的同步/预审状态，启动备份、同步、PR、AI 和导出 worker。HTTP 中间件提供安全头、请求 ID、访问日志、gzip、panic 兜底，以及业务写后的待办和统计缓存失效。

## 5. 角色与权限

权限为两阵营七角色：

- 我方：`admin`、`viewer`、`dev`、`test`。
- 供应商：`vendor_admin`、`dev`、`test`。

核心规则：

1. `libraries.vendor_id=NULL` 表示我方直管，一库最多归属一家供应商。
2. 供应商仅能读取和操作本方库；零库供应商必须得到空集合，不能退化为全量。
3. viewer 全站只读，备份下载仍仅 admin。
4. 我方 dev/test 保留全局内容能力；vendor_admin 在本方库内兼具开发、测试和管理能力。
5. 白盒问题只走开发确认；三类用例分别走开发/测试角色门。
6. 库开发、测试责任人为同一人时可命中 `dual_libs` 双角色豁免，但供应商库门不变。
7. 项目验收不套普通库写权限：admin/我方 test 编辑，vendor_admin 和供应商 dev/test 只读。
8. 供应商可提交和回复反馈，admin/我方 test 要求补充并完成复核。

权限必须同时落实到路由角色门、对象写门和集合可见性过滤。读详情越权返回 404，写越权返回 403 并记录 `authz_deny`。完整矩阵见 `docs/permissions-design.md`。

## 6. 领域模型

当前 schema 有 **31 张表**，最新迁移为 `0044_all_read_covering`。

```text
libraries
 └─ scan_batches
     ├─ whitebox_findings / whitebox_demos / blackbox_cases / graybox_cases
     │   ├─ case_issue_links
     │   ├─ fix_rounds
     │   └─ attachments
     ├─ whitebox_review_ledger / batch_reports
     ├─ test_suites → test_suite_cases
     └─ fix_commits → fix_groups
                       └─ fix_links
upstream_prs → fix_groups

vendors / users / account_requests / user_aliases / app_settings
ai_merge_verdicts / todo_items
library_acceptances / acceptance_issues
feedback_threads → feedback_messages
export_tasks / audit_log / schema_migrations
```

关键约束：

- 主键为 TEXT UUID，时间为 Unix 秒；软删使用 `deleted_at` 和部分唯一索引。
- 库/批次删除必须在单事务中级联处理子数据，包括轮次、附件、链接、验收和反馈。
- `case_issue_links.role=source` 表示转出，`related` 表示关联既有；允许一转多及两种角色共存。
- 修复组关联分 group/commit 两级；commit 行覆盖组级默认关联。PR 组可以没有 `fix_commits`。
- 验收状态和验收问题挂库，不挂批次；反馈消息挂库或验收问题。
- 统计归因写业务表 `*_by/*_at`，不能依赖可清理的审计日志。

## 7. 状态与生命周期

### 7.1 白盒问题与用例

- `dev_verdict='是问题'`：有效问题，进入修复流程。
- `dev_verdict='非问题'`：非问题关闭。
- 其他情况：待确认。
- 三类用例保留开发/测试双列；测试不通过可关联或转出问题，转出问题编号为批次内 `P-NNN`。
- 白盒 L0/L1/L2 来自开发人工填写的 `dev_severity`，不是扫描 Finding 原生字段；黑盒 level 才是产物字段。

### 7.2 修复组与 PR

修复组状态为待确认、修复中、修复完成，来源为 commit 或 pr。完成组不再接收新的 commit 聚合。PR 状态只对应 GitCode 三态：评审中、已合入、已关闭，不再设置人工“被拒”。

- PR merged 可推动组修复完成。
- PR closed 使组回到修复中。
- 原库测试不通过会回退问题和关联组。
- 删除 PR 时，若组内无其他存活 PR：未确认组连组软删，已确认组回退修复中，并记录审计。

### 7.3 修复轮次

修复轮次挂载四类条目，`fix_type` 为库问题、用例问题、无需修复或未修复。测试只复核最新一轮；编辑已复核轮次会重置为待测试复核。问题最新轮次反哺综合状态。

### 7.4 验收与反馈

- 库验收状态：未验收、通过、不通过；置通过记录验收人和时间，改回其他状态清空。
- 验收问题分交付件问题/用例问题，闭环变化记录 `updated_by/updated_at`。
- 验收判定只有“是问题/非问题”，判定理由存 `verdict_note`。非问题理由必填并自动闭环，改回是问题自动重开；非问题不计入问题总数、未闭环数和验收阻塞，但列表全部展示。所有改判通过编辑表单完成，不新增判定人、判定时间或专用改判按钮。
- 反馈状态：待复核、待供应商反馈、已复核；消息只追加，不编辑删除。
- 反馈复核不自动改变验收问题闭环或库验收状态。

## 8. 同步与产物解析

### 8.1 mirror 与同步调度

- mirror 按仓库 URL slug 共享，同仓多子库复用，不按库名重复克隆。
- 默认 partial clone 使用 `blob:limit=1m`，大 blob 按需回源；`off` 可禁用。
- 产物优先通过 `git cat-file --batch` 读取，协议异常降级 `git show`，不 checkout。
- 同步支持每日定点和手动触发；PR 可用 `pr_pull_times` 独立定时拉取。
- 手动全量“立即同步”必须二次确认；库列表可多选后批量同步，后端在一个任务内逐库串行并记录进度，单库失败继续后续。全量、手动单库与批量任务互斥，冲突返回 409，不排队。四类产物/台账/测试集 upsert + prune 单事务原子提交（不拆小事务），活行内容未变化跳过 UPDATE，prune 经 `json_each(?)` 传集合规避变量上限；事务内校验批次未软删，已删返回 `ErrBatchDeleted` 并立即终止本批剩余类别；上游类别失败时跳过下游 Demo/测试集写入（保留上一版测试集，批次标 failed 下轮重试）。入库 upsert 与同步收尾带 `RetryBusy` 有限重试，同步收尾使用独立 25s ctx 防止业务 ctx 过期导致批次卡 `syncing`；API 写锁冲突统一返回 503。SQLite 连接 `busy_timeout=10s`（modernc `BeginTx` 等锁不响应 ctx 取消，原 120s 会放大排队雪崩）。`ParseBatch` 等写事务依赖非部分索引 `idx_*_lookup`（迁移 0042）命中软删复活查询，避免全表扫描拖长写锁。
- 自动发现只登记符合约定日期的分支，排除 `APP_` 应用工程分支；`auto_registered=1` 表示待人工确认，确认前仍可同步。全量同步顺序为 **已登记库同步（更新本地 mirror）→ `DiscoverBatches` 自动发现（独立 10 分钟子超时隔离，失败/超时仅记日志且外层轮次 ctx 不受影响）→ 对涉及库中仍为 `pending` 的批次当轮逐个 `syncBatch` 补同步（只补 `pending` 批次、复用主轮 mirror 不二次 `m.Update`，不连坐老 `ok` 批次也不重跑已失败批次）→ `AfterSync`（PR 自动拉取与 AI 并组）**。放在库同步之后是因为已登记库分支发现读本地 mirror refs，须先 `m.Update` 才能看到新推分支；放发现+补同步在 `AfterSync` 前既保证新批次当轮入库不挂 `pending`，又不让发现慢/失败影响存量库同步或 PR/AI 钩子。手动单库/多选同步不触发自动发现。
- 定时轮在 HEAD 未变且此前成功时可跳过重解析；手动单库强制重解析。`sync_status=ok` 只表示同步执行成功，不代表源分支四类产物齐全。

### 8.2 主要产物

- **白盒问题**：优先 review manifest/run/index；crash、malfunction、fault-analysis 最新 run 的 findings index 兜底，按 ID 去重。`fault_pattern` 回填类别，`actual_behavior` 回填描述。
- **白盒 Demo**：根目录 `bug_demo/`，兼容 JSON index+items、`testCases.ts+chunks`、`data/cases.ts`、`src/whiteboxCases.ts`、`src/cases/caseMeta.ts`；HAP 可在 `bug_demo/` 或 `outputs/`。
- **黑盒**：`.ohos-scan/test-cases.json` 和 `demo-gen.json`。
- **灰盒**：优先 `.ohos-scan/graybox-cases.json`，再以 `graybox-report.md` 表格行兜底。
- **验证测试集**：`fix_verify/test-cases.json`，`related` 声明关联，产物内容只读。
- **复核与报告**：`review-ledger.json` 和批次 Markdown 报告分别入库。

所有产物允许整类缺失，单类失败不能拖垮整个批次。灰盒 raw 可能不是 JSON，使用 `json_extract` 前必须先用 `json_valid` 守卫。

### 8.3 commit 识别

老 commit 路径记录产物基线，支持作者黑白名单、message 前缀黑名单、纯产物目录排除、全分支增量和 SHA 去重。非 ASCII 文件名必须先反转义。`sync.commit_scan` 默认关闭，PR 驱动成为主要修复来源；保留该路径用于历史数据和明确的兼容场景。

## 9. 修复组、AI 与 PR

### 9.1 commit 聚合

同库 commit 按作者、72 小时窗口、标题相似度或文件 Jaccard 聚合。完成组不参与后续聚合；开发可人工并组、移出和重开。组级关联由组内 commit 继承，单 commit 可覆盖。

### 9.2 PR 驱动

- PR 白名单支持作者过滤和滚动天数；人工录入仍保留。
- `pr_grouping` 默认开启，按 PR 建组或跨目标分支并组。
- PR commits 不要求写入 `fix_commits`；详情可由后端代理 GitCode 获取。
- PR URL 的 `/pulls/` 与 `/merge_requests/` 形态需归一，避免重复记录。
- PR 状态、删除、重发和原库测试结果按第 7 节规则联动。

### 9.3 AI 预审与并组

pi agent 以非交互子进程运行，配置段沿用历史名称 `opencode`。多个后端支持 fallback 或 roundrobin。预审全局串行、同库 debounce，输出容错解析为 `fix_links source=ai` 的预选结果，人工确认后才生效。失败、超时或登录过期不能阻塞同步和人工确认。

AI 同修复并组处理未完成 PR 组，按组 ID 归一和双方 `updated_at` 组成缓存键；判否也缓存，避免重复调用。

## 10. 验证测试集

开发在 B 仓分支提交 `fix_verify/test-cases.json`。suite 按 `(batch_id,path)` 唯一，重复提交更新而非新建；case 按自然键 upsert，人工验证结果保留。`related` 中的问题或用例 key 用于建立展示关联，无法匹配的引用需要提示。

平台提供模板下载，测试在网页填写验证结果。测试集不替代修复轮次：前者是结构化产物验证，后者是平台上的多轮修复与复核记录。

## 11. 项目验收与反馈

项目验收以库为行，支持验收状态、验收问题、验收人指派、默认验收批次和导出。验收人展示采用“指派优先、实际验收人回退”。默认验收批次由 admin 在库与批次页确认；未设置时前端只选择显示候选并提示未确认。

反馈分库级综合反馈和验收问题反馈。供应商对应责任人、vendor_admin 可提交和继续回复，admin/我方 test 可要求补充和完成复核。反馈编号在库内递增，主题按最新更新时间排序，支持图片附件和审计。

## 12. 待办与统计

**（2026-12-25 起入口下线）侧栏「待办事项」与顶栏铃铛已从产品移除，`#/todos` 重定向到工作台 `#/dash`，前端不再调用任何 `/api/todos*`，后台不再启动待办清理协程；store/handler 代码与 `/api/todos*` 路由暂保留以兼容后端测试，正常页面操作不会再触发待办重算。** 原机制说明：待办由业务状态实时计算，打开页面或铃铛时读取；失败时降级到 `todo_items` 物化结果。已消除待办（`status='resolved'`）仅作近 7 天留痕（与前端「保留 7 天」一致），由 `StartResolvedTodoPruner` 后台协程异步小批物理清理超期行（不删 `open`、不在启动迁移里做大批量删除，索引 `idx_todo_resolved_at`）。单用户实时重算按当前用户归属库在 SQL 收窄候选与链加载（不全库扫再筛），全量补算才走全库候选；链加载最新 PR 预建组级索引避免问题×PR 嵌套遍历。普通待办归属库开发/测试责任人，未指派或无法匹配活跃账号时不生成，PR 评审和反馈待办使用各自归属规则。`last_seen_at` 最多每小时刷新一次，标题、链接和状态变化仍立即写；重算先在库外算差集，无增/改/消时不开写事务，避免读路径产生空写锁；偶发 BUSY 经 `store.RetryBusy` 退避重试。

统计包括四个漏斗、成员产出和按库矩阵，支持归属方、类型、标签、开发/测试责任人筛选。工作台全库进度（`AllLibraryProgress`）、项目验收批次摘要（`ListAcceptance`）与概览统计（`Stats`）的条目计数统一经覆盖索引 `idx_*_stats_cov` 按 `batch_id` 单遍 `GROUP BY` 聚合再在 Go 侧归并到库；迁移 0044 扩展该组覆盖索引并新增 `idx_fl_chain_cov`/`idx_wf_list_sort`/`idx_pr_sort`，使漏斗（`StatsFunnel`）、成员统计（`StatsMembers`）、问题总表（两段式 rowid 分页 + 窄覆盖列筛选）、修复组列表（预聚合 map）与 PR 列表均固定走索引内扫描/预聚合，避免非覆盖索引逐行回大表与每批多子查询。统计、进度与项目验收主列表 `/api/acceptance` 接口使用 5 秒短缓存（带在途 single-flight 合并），业务写后主动失效（清空缓存并推进代次）；重算正常时后台直写最多延迟 5 秒。重算失败/超时（10s 上限）时若存在同代次旧缓存且距原始成功加载未超 5 分钟（`responseCacheMaxStale`），则降级返回旧值（stale-if-error）并刷新缓存服务时间戳（原始 `loadedAt` 不变，封顶陈旧度），过期项仅在超过 128 键容量时按最旧淘汰，避免慢查询故障放大成成片 500；业务写失效后旧代次或超期旧值不再兜底。展示口径变化必须同步检查工作台、统计和 Excel 导出。

## 13. 附件与导出

附件仅从文件头识别 JPEG、PNG、GIF，单文件不超过 10MB，不接收 WebP。文件以 UUID 名称保存，下载和读取均需库可见性校验。

导出分两类：

1. **直接下载**：纯数据 Excel，包括批次五 sheet 和各列表/明细导出。
2. **异步任务**：附件 ZIP 和含图 Excel，写入 `export_tasks`，由单 worker 排队执行。

异步任务保存完整的库可见范围快照，支持取消、重试、周期性取消检查、7 天过期和下载提醒。下载时重新验证当前权限，不能只凭任务创建时的快照放行。本人首次下载清除提醒，admin 代下载不清创建人的提醒。

## 14. 页面与交互

当前 SPA 覆盖工作台、库与批次、批次六 tab、问题/用例详情、问题总表、修复确认、PR 评审、测试集、项目验收、统计、导出任务、平台配置、账号和审计等页面（待办页 UI 已下线，`#/todos` 仅重定向工作台）。

关键交互约束：

- 确认采用详情页右侧内联面板和上一条/下一条连续确认，管理表单才使用弹窗。
- 表格列定义驱动，支持列配置、筛选和分页；排序使用后端白名单。
- 表格列默认只展示一个主字段，不擅自堆叠多个字段。
- 蓝色链接是详情入口，表格行本身不可点。
- 部署/重启过渡态：会话持久化于 `auth_sessions`（只存 token 哈希）保证重启不掉登录；请求遇到连接失败或无 JSON `error` 体的网关类 502/503/504 时弹出非破坏性「平台正在升级或重启」遮罩（不销毁当前 DOM 与未提交表单），单飞轮询免登录 `/api/health`，恢复后自动关闭并重试 GET，写请求不自动重放、由用户确认后重试保存；业务自身的 JSON 502/503（如数据库正忙、上游失败）原样报错不重试。
- `docs/scanfix-prototype.html` 仅是早期核心流程的视觉参考，不是当前完整功能清单或行为契约。
- 前端修改后必须重新构建并重启进程，再用真实浏览器检查长文本、折行、相邻列挤压和横向滚动。

## 15. API 设计

API 使用标准库 method/path 路由，UI 使用 cookie，自动化使用 Bearer 或 X-API-Token。完整路径、请求和响应以 `internal/api/server.go` 与 `docs/openapi.yaml` 为准，在线文档为 `/api/docs`，不再维护容易漂移的手工端点清单。

新增业务端点必须同时确定：

- 路由角色门和对象写门；
- 库可见范围与详情 404/写 403 策略；
- 多对象请求的同库校验；
- OpenAPI 契约和权限测试；
- 业务写后的待办/统计缓存失效及必要审计。

## 16. 部署与运维

生产为 `/opt/scanfix/` 下的单二进制和 `scanfix` systemd 服务，端口 `:8081`。数据目录包括 `data/app.db`、`data/repos/`、`data/uploads/`、`data/exports/`，备份位于 `backups/`。定时备份用 `VACUUM INTO` 生成 `app-*.db`（默认 24h、保留最近 10 份）：先写备份目录内 `.tmp-backup-*` 临时目录再原子 `Rename` 落位（失败/中断自动清理临时目录，不留半成品），`Service.mu` 串行化手动/定时/补跑备份防同秒文件名冲突。单 timer 循环避免频繁部署重启把 `NewTicker` 计时清零导致断档：进程启动延迟 2 分钟后，按最新有效常规 `app-*.db`（严格文件名且非空，`premigrate-*` 不计）的 `mtime+interval` 精确计算等待时长，超期/缺失立即补跑，成功后间隔 `interval` 再跑，失败 15 分钟后重试。公开文档中的服务器 IP 均为示例，真实地址通过部署参数显式传入。历史审计采用按月归档出库（`audit_archive.go`，非删数据）：主库默认只保留近 30 天（`audit_hot_days`），后台协程将超期行按自然月搬入独立 SQLite 归档库 `audit-YYYY-MM.db`（与 `backups/` 目录隔离不被备份清理脚本误删，表结构镜像 `audit_log` 并内建索引与 `archive_meta`），严格先写归档事务并核对「归档区间行数 >= 主库剩余区间行数」再分批 autocommit 删主库，插入按 `id` `INSERT OR IGNORE` 幂等可断点续跑。归档高水位以 `archive_meta.archived_until` 的最大值 `cut` 为准（在归档事务内同步维护 `row_count`/`archived_until`，列表接口只读元数据+索引首尾行不做全表 COUNT），查询分界用 `cut` 而非 `hotFrom`（调大热窗口或时钟回拨不漏已归档区间）。审计查询未填 `from` 默认只查热窗口；`from < cut` 时只按文件名枚举与范围相交的归档月份（单次上限 24 个月，超出返回 400），目标文件打不开/查询失败直接报错绝不静默漏月，各源取数按 `id` 去重后按白名单 `col/dir` 与 `id DESC` 做精确 Top-K 合并。后台自动轮用 `TryLock` 跳过并发不排队；手动 `POST /api/admin/audit-archives/run` 用 `TryLock` 启动独立 10min ctx 的后台异步任务立即返回 202（冲突 409，不受 nginx 60s 超时影响），完成无论成败用独立 5s ctx 写一条 `audit_archive` 审计。`audit_auto_run=false` 只停后台自动搬移，已归档文件读取不受影响。审计归档目录不在主库 `app-*.db` 快照内；平台 `backup.Service.RunOnce`（每日定时与手动「立即备份」）每次完成后会调 `mirrorAuditArchives` 对各 `audit-YYYY-MM.db` 以只读连接 `VACUUM INTO` 生成一致性快照并原子替换到 `backups/audit-archive/`（0600；子目录不进备份 `List` 下载列表、不参与 `prune` 或 `backup-prune.sh` 裁剪），镜像失败不影响主库快照已成功的结果（仅记 ERROR 下轮重试）；同时仍建议定期异地冷备到 Mars。

```bash
./build-linux.sh
./build-linux.sh --push --restart
./build-linux.sh --status
```

部署必须保留迁移门禁、原子替换和属主对齐。配置推送、整库推拉、停服、部署和重启均属于高爆炸半径操作，需明确授权。公网必须使用 HTTPS；自签证书更换 IP 或主机名后需重新生成 SAN。

## 17. 测试与质量门禁

常规检查：

```bash
gofmt -w <改动的 Go 文件>
go vet ./...
go build ./...
go test ./...
./scripts/check-diff-tests.sh --worktree
node --test 'test/**/*.test.js'
```

覆盖率棘轮分别为 `scripts/check-coverage.sh` 和 `scripts/check-branch-coverage.sh`。全量 E2E 使用独立测试服务和 Playwright，不得指向生产。改业务逻辑必须补邻近测试；改非测试 Go、前端文件需满足增量测试门禁。数据库变更还需全新库和存量迁移重放测试。

## 18. 决策沿革

以下为历史结论，不再作为当前实现入口：

- 问题族实体已于迁移 0022 删除，跨版本折叠归修复组。
- 白盒问题测试确认已下线，DB 中测试列只保留历史数据。
- opencode 预审已替换为 pi agent，多后端配置仍沿用 `opencode` 配置段名称。
- PR 从一期人工录入演进为白名单自动拉取和 PR 驱动修复组，人工通道仍保留。
- 早期四 tab 已扩展为当前批次六 tab及完整的修复、验收、反馈和导出页面。
- `HANDOVER.md` 记录 2026-08 的初始交接，仅用于理解项目背景；当前接手指引见 `docs/current-status.md`。
