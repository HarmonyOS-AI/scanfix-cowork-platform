# PR 驱动修复组 · 需求与设计方案

> 状态：草案（2026-09-09 与用户对齐方向后编写，待评审）
> 关联：`scanfix-design.md` 为主设计文档，本文是「修复组来源改造」专题 spec；落地后回写主文档。
> 前置共识（用户原话）：「以后的整体流程：问题确认 → 转出问题 + AI 分析生成问题族 → 提 PR 的修复组用 AI 预审关联或创建修复组 → 关联到问题族」
> **修订注记（2026-09-24）**：问题族实体已拍板删除（见 `scanfix-design.md` 第 11 节废弃说明、todo/20260924.md M4）。本文中所有「先选族再选条目」的两级关联描述随之失效：AI 预审已退化为**纯四类条目关联**（输入不再有候选问题族，输出契约去掉 `family_id`/`new_family_title`），跨版本折叠职责归修复组本身（`fix_links` M:N）。下文中族相关段落保留作历史存档，标注删除线。

## 1. 背景与问题

现状：修复组 = 同步器扫**私仓 B**（example-scan 组织 fork）各分支上产物基线之后的新 commit，按「同作者 + 72h 窗口 + 标题/文件相似」聚合。

痛点（生产已暴露）：

- **上游噪声混入**：B 是 A 的备份 fork，A 的上游提交（`docs: update README`、`chore: bump version` 等）随同步进入 B，被扫进修复池，靠作者白名单压制仍不干净；
- **与开发真实流程错位**：开发的修复分支建在**目标仓 A**、PR 也发在 A 上；扫 B 依赖 B 被同步，漏或慢一拍；
- **AI 预审输入弱**：commit 粒度信息少（标题+diff），关联靠猜。

新流程（目标态）：

```
扫描产物入库 → 双角色确认问题（含转出 case_found）
     → ~~AI 归族/人工挂族（问题族 = 跨版本共性锚点）~~（已随删族移除，2026-09-24）
     → 开发在目标仓 A 建修复分支、提 PR
     → 平台拉取白名单 PR → 自动生成/并入修复组
     → AI 预审：~~在问题族上下文里建议关联（族 → 族内条目）~~纯四类条目关联建议，人工确认
     → PR 合入 → 组自动「修复完成」→ 验证测试集人工验证 → 闭环
```

## 2. 目标 / 非目标

**目标**

1. 修复组来源从「扫 B 仓 commit」改为「目标仓 A 的白名单 PR」（open / merged / 滚动窗口内 closed）
2. 组级状态与 PR 状态自动联动（merged → 修复完成）
3. ~~AI 预审升级为「PR → 问题族 → 族内条目」两级关联建议，支持建议新建族~~（2026-09-24 修订：删族后退化为纯四类条目关联建议）
4. 上游噪声从数据源消除（非白名单作者的 PR 不进组）

**非目标**

- 产物解析（五类解析器）仍只走私仓 B，不动（设计决策 1 不变）
- 验证测试集、双角色确认、导出等流程不变
- 存量「扫描组」数据不动、不迁移，只读保留
- 不做 PR 评论/审批等写操作

## 3. 关键设计决策（本次新增，待用户确认后并入主文档 12 项）

| # | 决策 | 说明 |
|---|---|---|
| D1 | 1 PR 优先 1 组；同作者+标题相似的跨目标分支 PR 自动并组（2026-09-10 起相似度用 `aggregate.TitleSimilar` 编辑距离≥0.7，跨版本后缀可并） | 对应跨版本（0.72/0.77/0.82/master）同修复多 PR 场景；复用 `aggregate.NormalizeTitle` |
| D2 | PR commits 明细不入 `fix_commits` 表 | 该表 `batch_id NOT NULL` 绑扫描批次，PR commit 无批次归属；组上存 `pr_commit_count`，详情页 commit 清单由后端代理实时拉 GitCode（带 5 min 缓存） |
| D3 | sha 去重（**仅过渡期**）：PR 的 commit sha 命中存量扫描组 → 不新建组，PR 直接挂该组 | sha 依赖 B 仓 mirror 覆盖度，`commit_scan` 关闭后新修复不再进 B，长期靠 pr_url 唯一索引去重 |
| D4 | 老 B 仓 commit 扫描加总开关 `sync.commit_scan`（默认 false） | 存量组保留；关闭后修复池不再增量 |
| D5 | PR 关闭未合入（closed）→ 组回「修复中」并提示；重发 PR 标题相似自动挂回同组 | closed 多为重发替代（既有口径，坑点已记录） |
| D6 | AI 预审输入 = PR 标题/描述/commit 文件清单 + ~~候选问题族（族标题+成员编号+缺陷类别）~~四类条目候选清单；输出 = ~~建议族 + 族内~~四类条目 links ~~+ 可建议新建族~~（2026-09-24 修订：删族后无族上下文，输出契约去掉 family_id/new_family_title） | 失败降级人工全选（既有策略不变） |

## 4. 详细设计

### 4.1 数据模型（迁移 0005，加列型，不重建表）

`fix_groups` 追加：

```sql
ALTER TABLE fix_groups ADD COLUMN source TEXT NOT NULL DEFAULT 'commit'
  CHECK (source IN ('commit','pr'));        -- commit=老扫描组 pr=PR 驱动组
ALTER TABLE fix_groups ADD COLUMN pr_url TEXT;          -- 来源 PR（1 PR 1 组时）
ALTER TABLE fix_groups ADD COLUMN pr_number INTEGER;
ALTER TABLE fix_groups ADD COLUMN pr_base_branch TEXT;  -- 目标分支（0.72/master…）
ALTER TABLE fix_groups ADD COLUMN pr_commit_count INTEGER NOT NULL DEFAULT 0;
-- 部分唯一索引：PR 组按 (library_id, pr_url) 去重
CREATE UNIQUE INDEX uq_fix_groups_pr ON fix_groups(library_id, pr_url)
  WHERE deleted_at IS NULL AND pr_url IS NOT NULL;
```

`upstream_prs.fix_group_id` 沿用：PR 建组后回写，双向可查。

### 4.2 prsync 改造（`internal/prsync`）

现有流程已做到：白名单作者过滤、滚动窗口降噪、状态映射（open→评审中 / merged→已合入 / closed→已关闭）、标题匹配挂组。

新增（`syncLibrary` 内，PR 入库成功后）：

1. `st.UpsertPRGroup(lib, pr)`：
   - PR 的 commit sha 集合（`pulls/{n}/commits` API，详见 4.3）与存量扫描组求交 → 命中则只回写 `upstream_prs.fix_group_id`，结束；
   - 无交集 → 找同库未删除的 PR 组做标题相似并组（`NormalizeTitle` 互相包含，阈值沿用 matchGroup 的 ≥6 字）；命中则把该 PR 并进此组（组上 pr_url 记最新 open 的一条，组内 PR 列表经 `upstream_prs.fix_group_id` 反查）；
   - 都不中 → 新建组（`source='pr'`，title=PR 标题，status='待确认'）；
   - 回写 `pr_commit_count`、`pr_base_branch`；
   - **并组/换组时同步更新 `upstream_prs.fix_group_id`**（`UpsertPRAuto` 只在组为空时写组 id，PR 被并到别的组后不会自动跟新，必须由 `UpsertPRGroup` 显式回写）。
2. 状态联动（既有 `updatePR` 的人工语义之外，自动侧补规则）：
   - PR merged → 组 status='修复完成'（若组原状态非关闭口径）；
   - PR closed（未合入）→ 组 status='修复中' + 组 `ai_precheck_result` 不动，列表页打「PR 已关闭」提示 tag；
   - PR open → 组保持/回到「待确认」。

### 4.3 PR commits 拉取（不入库）

- 同步时：`GET /api/v5/repos/{owner}/{repo}/pulls/{number}/commits`（已实测：返回 sha/message/author/html_url）只取 sha 集合做去重 + 计数，落 `pr_commit_count`；
- 预审 diff 输入：`GET .../pulls/{number}/files`（已实测：返回 filename + patch + additions/deletions），patch 按既有 `precheck.diffKB` 上限截断；
- 详情页展示 commit 清单：后端加 `GET /api/fix-groups/{id}/pr-commits`（走既有 auth 中间件），代理 GitCode 拉取并做内存缓存（5 分钟 TTL，键=pr_url），返回 sha/message/author/date/html_url；失败时降级展示 PR 链接引导跳转；
- PR 详情 `body` 字段（已实测存在）作为预审描述输入；`html_url` 为 `/merge_requests/` 形式，展示链接直接用。

### 4.4 AI 预审升级（`internal/precheck`）

- 输入构造（PR 组）：PR 标题 + 描述 + commits 文件清单（`pr-commits` 代理取）+ ~~候选问题族清单（本库全部族：族标题、cross_versions、成员 finding_key + defect_kind + 标题）；无族时退化为~~四类条目候选清单（2026-09-24 修订：删族后恒为纯条目清单）；
- 输出契约（JSON，容错解析沿用现状；2026-09-24 修订：已去掉 `family_id`/`new_family_title` 两字段）：
  ```json
  {"links": [{"target_type":"whitebox_finding","target_key":"C03-…","confidence":0.9}], "reason": "…"}
  ```
- 执行：~~family_id 命中 → 族内成员 links 落预选态；new_family_title 非空 → 仅提示建议，不自动建族；~~links 一律落**预选态**（预选四下拉，人工确认页复核后才生效，与现有人工确认语义一致）；
- 触发链路改造：`precheck.Enqueue(lib, batchID, groupID)` 现依赖 batchID 用 `git show` 取 diff；PR 组无批次，需扩签名/新入口（PR 组 diff 改走 4.3 的 files API patch），同步器在建组/PR 更新后触发预审。

### 4.5 关联与展示

- 组↔条目关联模型不动（`fix_links` 组级 + commit 级 override 仅对扫描组有意义，PR 组只走组级）；
- ~~组详情「涉及问题族」= 组 links 的 finding 成员的族聚合（查询期计算，不落库）；~~（已随删族移除，2026-09-24）
- ~~问题族卡片加「关联修复组」行（反查成员 finding 的组级 links）。~~（已随删族移除，2026-09-24）

### 4.6 前端改动

- 修复组列表：新增「来源」列（`PR` / `扫描` tag）+ 来源筛选；PR 组行内 PR 状态 tag 与直达链接；
- 修复组详情（PR 组）：头部 PR 卡片（状态/源→目标分支/作者/commits 数/直达链接）+ commit 清单（`pr-commits` 代理）；确认区不变；
- ~~问题族卡片：加关联修复组行；~~（已随删族移除，2026-09-24）
- 列配置注册表同步新增列。

### 4.7 配置项

```json
"sync": {
  "commit_scan": false,        // D4：老 B 仓 commit 扫描总开关（默认关）
  "pr_auto_pull": true,         // 既有
  "pr_grouping": true           // PR 驱动建组开关（默认开；关=只收 PR 不建组，纯观察）
}
```

### 4.8 状态机对齐（设计 6.2 不变，仅补充组状态来源）

| 事件 | 组状态 | 条目综合状态推导 |
|---|---|---|
| PR 组自动创建 | 待确认 | 不变 |
| dev 确认组级关联 | 修复中 | 待修复→修复中 |
| PR merged（自动） | 修复完成（即使组尚未人工确认也推进——既成事实） | 修复中→修复完成；**条目关联 links 仍以人工确认为准，不自动生效** |
| PR closed 未合入（自动） | 修复中（回退） | 回退修复中 |
| 验证测试集通过（人工） | 不变 | 验证通过 |
| 原库测试通过（人工/录入） | 不变 | 原库测试通过（闭环） |

## 5. 边界与异常

- PR 改标题：同步时按 pr_url 更新组标题（若组为 1 PR 组且未被人工改名——加 `title_locked` 暂不做，一期允许覆盖并记审计）；
- PR 从一个组移到另一个组（人工）：既有「移出/并组」能力沿用（限 PR 组间）；
- 多 PR 同组合入顺序：任一 open PR 存在 → 组不高于「修复中」；全部 merged → 「修复完成」；
- GitCode API 失败：本库本轮跳过，记 `sync_error` 不影响产物解析；
- PR 列表拉取上限 150 条（3 页×50，`listPRs` 现状）：活跃库老 PR 可能漏收，滚动窗口（`sinceDays`）已缓解；确需全量回填时手工调大页数。
- 白名单为空：退化为分支白名单兜底（既有逻辑），建组同理；
- 已删除 PR（GitCode 侧 force 删除）：平台侧不删组，打「PR 不可达」提示。

## 6. 里程碑

| 里程碑 | 内容 | 验收 |
|---|---|---|
| M1 数据与建组（✅ 2026-09-09 完成） | 迁移 0005 + prsync 建组/并组/去重 + 状态联动 + `commit_scan` 开关 | 真实数据实测：白名单 PR 自动生成 32 个 PR 组，merged 组自动「修复完成」，sha 去重/标题并组生效 |
| M2 预审升级（✅ 2026-09-09 完成；族上下文已于 2026-09-24 随删族移除） | ~~族上下文 prompt~~纯条目 prompt + 新输出契约 + 建议落预选 | 真实预审跑通：PR#37（MMKV）输出 7 条 links（含 crash/malfunction 跨线同缺陷双关联）+ fix_status_hint |
| M3 前端（✅ 2026-09-09 完成） | 来源列/筛选、PR 组详情（commit 清单代理 `GET /api/fix-groups/{id}/pr-commits`，5min 缓存）、~~族卡片关联组行~~（已随删族移除） | Playwright 走查通过：PR 组筛选 32/66、详情 PR 卡+清单、族卡片端到端挂链验证 |
| M4 灰度 | 生产开 `commit_scan=false` + 单库试点一周 | 无上游噪声组新增；存量组确认流程不受影响 |

## 7. 风险

- **GitCode commits API 限流**：25 库 × PR 数，同步串行 + 30s 超时 + 失败跳过，可控；
- **并组误判**：标题相似阈值沿用现状（保守），误判可人工拆组（既有能力）；
- **开发不提 PR**：该修复对平台不可见——已与用户确认为可接受取舍（流程要求先建 PR）；
- **files patch 超大**：单文件 patch 可能远超 diffKB，截断后预审只能看到部分 diff——复用现有截断策略，预审理由中注明截断。

## 8. 实测备注（M1，2026-09-09）

- 白名单作者的 docs/release 类 PR（如 README 更新）也会成组，属预期内噪声，人工确认时删除组即可；后续可在建组前加标题前缀黑名单（复用 `exclude_prefixes` 口径）再收敛。
- 迁移教训：新增「列 + 引用该列的索引」时，索引只能放迁移里建（老库启动时 schema.sql 先于迁移执行，列不存在会炸）；schema.sql 只建表列。
- M3 实测（2026-09-09）：修复组详情 `editable` 原来要求组内有 commit——PR 组没有，会连确认按钮都不显示，已放行（`source='pr'` 即可确认/预审）；PR 组的「覆盖批次」列改显 `pr_base_branch`、commit 列显 `pr_commit_count`。
- M2 实测（2026-09-09）：GitCode files API 的 `patch` 字段**两种形态**（直接字符串 / `{"diff": "..."}` 对象，二进制文件 diff 为提示文案），解析用 `json.RawMessage` + 双形态提取（`PRFile.PatchText()`）；预审接口（单组重试/批量重试）已兼容无 commit 的 PR 组（`source='pr'` 放行、`batchID` 传空）。
- M1 补录（2026-09-15）：滚动窗口 `pr_since_days` 只挡「新入库」的历史 PR；**已入库 PR 不受窗口冻结**（否则创建早、近期才合入/关闭的 PR 状态永不更新、永不建组——生产曾冻住 24 条）。同轮同步新建组即时加入标题匹配快照，跨分支同标题 PR 同轮并成 1 组。`MergeGroupInto` 先软删 source 再刷 target 代表 pr_url（否则撞 `(library_id, pr_url)` 部分唯一索引）。
