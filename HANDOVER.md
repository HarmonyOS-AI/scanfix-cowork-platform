# HANDOVER.md — scanfix 交接文档

> **写给接手的 AI/同事**：本文档是 2026-08-30/31 两天工作的完整交接。请先通读本文，再按第 1 节导读顺序阅读其他材料。读完你应当能回答：这个项目解决什么问题、用户是谁想要什么、为什么这样设计、现在做到哪了、下一步做什么、哪些红线绝对不能碰。
>
> 本文档与 `AGENTS.md` 的分工：AGENTS.md 是长期维护的「日常操作手册」（命令、铁律、域模型速查），本文档是「一次性交接说明」（来龙去脉、用户沟通、决策原因、经验教训）。两者有少量重叠，冲突时以 AGENTS.md 为准并同步更新它。

> **⚠️ 历史文档提示（2026-09-01 标注）**：本文是 2026-08-30/31 两天的一次性交接，**仅作历史参考**。项目现状（已完成范围、代码结构、产物结构核实结论、坑点）以 [AGENTS.md](AGENTS.md) 与 `.codebuddy/memory/` 为准；下文「未实现」「待办」清单中的内容均已完成或已解决（见 memory 2026-09-01）。

## 1. 阅读顺序（按此顺序建立认知）

| 序 | 材料 | 目的 | 预计 |
|---|---|---|---|
| 1 | 本文档 | 全景：背景、决策、现状、下一步 | 15 分钟 |
| 2 | `docs/scanfix-design.md` **第 2 节「需求全景」** | 用户业务流程的完整叙述（近用户原话），理解「为什么有这个平台」 | 8 分钟 |
| 3 | `docs/scanfix-design.md` 其余章节 | 结构化设计：决策表、架构、13 张表 DDL 要点、解析器/聚合/预审机制、API、部署 | 30 分钟 |
| 4 | `docs/scanfix-prototype.html`（浏览器打开，点一遍） | 前端视觉与交互基准——四标签页、双角色确认列、修复组四多选下拉、漏斗统计。**未来前端就照这个实现** | 10 分钟 |
| 5 | `AGENTS.md` | 日常操作速查：命令、铁律、产物结构、进度清单 | 5 分钟 |
| 6 | `.codebuddy/memory/MEMORY.md` + `.codebuddy/memory/2026-08-31.md` | 跨会话记忆：长期事实 + 首日全过程记录 | 5 分钟 |
| 7 | 代码骨架（见第 7 节文件清单） | 熟悉已有代码结构再动手 | 按需 |

**必须理解的三个外部存在**（不读它们的代码也能干活，但要知道关系）：
- **VOD-SCAN**（`/Users/maintainer/Documents/GitHub/VOD-SCAN/`）：扫描工具本体，产出白盒/黑盒/灰盒结果到被扫仓库 `.ohos-scan/` 目录。scanfix **只读拉取它的产物，绝不能改它**。
- **sister-platform**（`../sister-platform/`）：用户已有的成熟平台（Go+SQLite，阿里云 :8080，44 账号，4000+ 问题），scanfix 的技术底座和部署经验来源。它的 `.codebuddy/memory/` 里有大量可复用的运维 SOP（账号管理、部署门禁、set -e 坑等）。
- **GitCode 私仓组织**（gitcode.com/example-scan/）：25 个 RN 库的备份仓 B，扫描产物分支所在地。scanfix 的数据源。

## 2. 用户与沟通方式

- 用户 **maintainer**，中文交流，macOS（darwin/zsh）。
- **工作习惯（重要）**：动手前先澄清。本项目启动时用户明确说「有问题就向我咨询直到我们的意图保持一致」——于是用 `ask_followup_question` 工具分三轮问了 12 个问题（每次 4 个），全部确认后才动手。**遇到模糊需求，先问再做，不要猜**。
- **用户加需求的方式**：阶段性追加。本项目时间线：需求描述 → 三轮澄清 → 设计文档 → 「画个 figma 原型」（实际做成 HTML 原型）→「点击进去应该有详情」→「要数据统计漏斗」→「文档要有全局总览叙述」→「创建工程」→「记忆写到目标工程+写交接文档」。每次都是在前一步成果上提增量改进。
- **文档偏好**：用户批评过初版设计文档「太结构化分散，没有全局总览视角」——所以第 2 节需求全景必须是**连贯叙述文字**，不能只有表格。给用户看的产出物注意这个偏好。
- **红线**：禁止自动 git commit（只有用户明确说提交才提交）。凭证不入 git。数据库绝不拉推整库。
- **历史偏好**（来自 autofix 项目）：config.json 里 users/tokens 每项写单行 JSON；VOD-SCAN 编译的 signed HAP 命名 `<库名>-<英文线名>-signed.hap`（黑盒=blackbox、白盒=whitebox、灰盒=graybox），编译完复制到 `outputs/` 和 `repos/<库名>/outputs/` 两份（这是用户全局规则，将来 scanfix 若涉足编译产物下载要注意）。

## 3. 业务背景（用一段话讲清）

VOD-SCAN 对三方库（flutter/RN/原生 SDK）已鸿蒙化的**原始仓 A**（如 gitcode.com/EXAMPLE-RN/rntpc_xxx）复制出**备份仓 B**（gitcode.com/example-scan/rntpc_xxx）作为扫描输入，基于某个框架版本分支（现在全是 RN 0.72，将来 0.77/0.82）跑四条扫描线：白盒问题（crash+malfunction Finding）、白盒 Bug Demo（针对 Finding 的复现 Demo）、黑盒用例（F-01-01 式测试用例）、灰盒用例（GB-C01-NNN 式异常场景）。扫描完成后**人工用脚本**把 B 推到私仓的扫描分支（分支名 = 基础分支 + 批次日期，如 `br_rnoh0.72_0824`）。

之后的协作全是线下：开发/测试确认问题真伪、开发修 bug 推 commit 到 B 的扫描分支、构造验证测试集、测试验证、再 PR 回原仓 A 参加评审、等 A 的测试出结果。**scanfix 平台就是把这条链搬到线上**：拉取扫描分支 → 解析产物展示 → 双角色分列确认 → 拉修复 commit 并 AI 预审关联 → 跨版本聚合修复组 → 测试集验证 → PR 跟踪 → 原库测试结果，直至全链路闭环。

## 4. 十二项关键设计决策（含用户当时的原话理由）

这些是三轮澄清的成果，**已与用户对齐，实现时勿擅改**；变更需重新与用户确认。

| # | 决策 | 用户理由/背景 |
|---|---|---|
| 1 | 数据接入 = 平台主动定时 `git fetch` 私仓 mirror，解析 `.ohos-scan/` | 用户原话「需要将已经推送的扫描分支拉取下来」；VOD-SCAN 侧零改动 |
| 2 | 「白盒demo」= 白盒线 bug-demo 产物 | 澄清了四个 sheet 页中白盒demo 的含义 |
| 3 | 批次独立入库 + 跨批「问题族」关联，确认状态重新走 | 同一问题新批次再现要继承共性上下文但不能沿用旧确认 |
| 4 | 技术栈沿用 autofix（Go+SQLite 单二进制） | 成熟可复制，用户对 autofix 运维模式熟悉 |
| 5 | 跨版本 commit **自动聚合修复组**：同作者+72h 窗口+标题/文件相似 → 组级一次确认四多选下拉 | 用户痛点原话「永不能每个分支的commit都要点一遍吧」；我提的方案用户选了 |
| 6 | AI 预审 = opencode CLI 子进程 | 用户现有工具链；失败降级手动 |
| 7 | 验证测试集 = 开发提交 `fix_verify/test-cases.json`，平台解析+模板下载，内容只读 | 用户选「文件提交→平台解析」 |
| 8 | 三角色 admin/dev/test + 按库指派 owner | 用户确认「沿用 autofix 模式」但要区分开发/测试两个系统角色 |
| 9 | 库/分支 admin 手动注册（网页+API） | 用户补充「方案A也可以通过API创建的，就跟现在的平台一样」 |
| 10 | 原库 PR **一期人工录入**，二期再评估自动拉取 | 用户原话「有些PR可能不是我们提交的……综合起来可能人工跟好点，再想想」——自动拉取会混入非我方 PR |
| 11 | 部署同服务器 203.0.113.11 新端口 :8081，独立 systemd `scanfix` | 与 autofix 并存 |
| 12 | 命名 scanfix / 仓库 scanfix-platform | 用户在 scanfix 和 example-scan-cowork 里选了 scanfix |

## 5. 已交付物（截至交接时）

### 5.1 `docs/scanfix-design.md`（17 章设计文档，唯一设计依据）

章节地图：1 背景目标 / 2 **需求全景（连续叙述，先读这个）** / 3 决策表 / 4 总体架构（包职责） / 5 角色权限 / 6 领域模型（13 张表字段级 DDL 要点+状态机） / 7 数据接入（mirror fetch、五类解析器输入路径、commit 基线识别） / 8 修复闭环（聚合规则、opencode prompt 与降级） / 9 测试集（JSON 格式示例） / 10 原库 PR / 11 问题族 / 12 页面设计 / 13 API 清单 / 14 部署 / 15 一期二期划分 / 16 风险表 / 17 autofix 复用清单。

### 5.2 `docs/scanfix-prototype.html`（单文件高保真原型）

无依赖、浏览器直接打开。含 10 个页面/区块：工作台（统计卡+库列表）→ 批次详情四标签页（白盒问题/白盒Demo/黑盒/灰盒，每页开发列+测试列双列）→ 修复组列表 → 修复组详情（跨分支 commit 聚合卡片、AI 预审紫色 chips、四个多选下拉）→ 验证测试集 → 原库 PR → admin（同步状态+批次登记）→ 问题详情（四 tab：AI 扫描分析含根因链三角色/确认记录双卡片/修复与验证链/时间线竖轴）→ 用例详情 → 数据统计（白盒 10 阶段+黑盒/灰盒漏斗+按库过程矩阵）。数据是 react-native-modal 的真实扫描结果填充。**前端实现时以它为视觉/交互基准**。（注意：原型里白盒问题行显示的 L0/L1/L2 等级 tag 是**开发确认后的人工选定值**——VOD-SCAN 的 Finding JSON 本身没有等级字段，只有 evidence_level 和 checklist_category；黑盒用例的 level L0/L1 才是扫描产物自带的。所以白盒等级 = `dev_severity` 列，开发确认弹窗里人工选。）

### 5.3 工程骨架（31 文件，编译通过+冒烟全过）

详见第 7 节。能力：三角色认证、库/批次 CRUD、白盒问题双角色确认、统计、备份、审计、部署链路。**git 已 init+add，未 commit（等用户指示）**。

### 5.4 记忆体系

`.codebuddy/memory/MEMORY.md`（长期：定位/铁律/决策/产物结构/坑）+ `.codebuddy/memory/2026-08-31.md`（首日全过程）。已从 autofix 记忆中迁出 scanfix 内容（那边只留一行指引）。

## 6. 现状精确说明

### 6.1 已实现（骨架）

| 模块 | 状态 |
|---|---|
| `internal/auth` | ✅ 三角色 admin/dev/test，`CanConfirmAsDev()/CanConfirmAsTest()`，cookie 会话 + Bearer/X-API-Token |
| `internal/config` | ✅ server/users/tokens + **git/sync/opencode 三段新配置**（git.username/token/repos_dir；sync.interval_minutes=30/concurrency=2/exclude_prefixes；opencode.bin/timeout） |
| `internal/db` | ✅ schema.sql 13 张表 + migrations.go 框架（0001_baseline 是 no-op，全新库靠 schema.sql 直接建成） |
| `internal/store` | ✅ 库/批次 CRUD、`DevConfirm/TestConfirm`（白盒问题双列）、Stats、Audit |
| `internal/api` | ✅ 路由全套（见 openapi.yaml）、登录/me、双角色确认接口（服务端校验角色）、备份/审计 admin 接口、SPA 回退 |
| `internal/backup` | ✅ VACUUM INTO 快照 + 裁剪（**去掉了 autofix 的 xlsx 导出和 uploads 打包**，将来按需恢复） |
| `web/` | ⚠️ 占位首页：登录、统计卡、库列表、注册库表单。四标签页/详情/修复组 UI 未做 |
| 部署 | ✅ build-linux.sh/.ps1、deploy/systemd/scanfix.service、deploy/nginx/scanfix.conf 均已改名（服务 scanfix、:8081、/opt/scanfix） |

**冒烟已验证**：health / 三角色登录 / admin 建库建批次 / dev1 写开发确认（是问题+类型+等级+说明） / dev1 建库 403 / dev1 写测试列 403 / test1 写测试确认 / findings 双列回显 / stats 按框架版本分组。

### 6.2 未实现（按设计文档 15 节一期顺序，建议照此推进）

> **2026-09-01 更新：以下 6 项已全部完成（另二期三项：问题族规则自动关联 / PR 自动拉取 / Excel 导出亦完成），见 memory 2026-09-01。**

1. **`internal/gitfetch` 同步器**（核心，其他都依赖它）：每库 mirror clone 到 `data/repos/<library>.git`（`git clone --mirror`）、同步时 `git remote update --prune`；读产物用 `git show <branch>:<path>`（**不 checkout**）；commit 解析：首次同步找「产物基线」（`.ohos-scan/` 最后一次变更的 commit 存 `scan_batches.baseline_sha`），之后新 commit 入修复池，message 前缀黑名单（config `sync.exclude_prefixes`，默认含 `chore(vodscan):`、`chore: 提交扫描 HAP 产物`——这俩是 VOD-SCAN 自己的提交，modal 仓库实测见过）。
2. **五类解析器**（`internal/parser`，接口 `Parse(ctx, fileReader) ([]Entity, error)`）：whitebox（review 优先 crash/malfunction 兜底）/ bugdemo / blackbox / graybox / testsuite。自然键 upsert；**人工确认字段保留**；产物变化打 `needs_review`。产物路径见 AGENTS.md「VOD-SCAN 产物结构」。
3. **`internal/aggregate` 修复组聚合**：同作者（email 归一）+ 72h 时间窗（可配）+ 标题相似或文件 Jaccard≥0.5 → 并入已有未完成组或新建。每次同步后增量重算。
4. **`internal/precheck` opencode 预审**：新建组时异步起子进程 `opencode run "<prompt>"`，输入 commit message+diff（截断）+ 该库有效问题/用例清单，要求输出 JSON `{links:[{target_type,target_key,confidence,reason}],fix_status_hint}` 写入 `ai_precheck_result` 作为四下拉预选。失败/超时 → status=failed，手动降级。**服务器要先装 opencode 并保持登录**。
5. **前端**：四标签页批次详情、问题/用例详情页、修复组页（四多选+展开 commit 覆盖）、测试集、PR、统计漏斗——全部照原型。前端改完必须 `go build` 重启（go:embed）+浏览器强刷。
6. **测试集/PR/问题族** 的 store+api+前端闭环。

### 6.3 关键待办杂项

> **2026-09-01 更新：以下待办已全部完成/已解决（见 memory 2026-09-01）。**

- [ ] commit 骨架（全部文件已 staged：31 个初始文件 + AGENTS.md 修订 + HANDOVER.md，等用户明确说才 commit）
- [ ] `.codebuddy/scanfix/sshconfig/deploy-key.pem`：build-linux.sh 默认找这个路径，目前不存在（私钥在 autofix 的 `.codebuddy/sister-platform/sshconfig/deploy-key.pem`，部署前复制或做软链）
- [ ] 服务器装 git（应该有）+ **opencode 并登录**
- [ ] GitCode Access Token 填进 config.json 的 git 段（现在空）
- [x] ~~VOD-SCAN 部分库远端还在 EXAMPLE-RN 组织~~（2026-09-01 实测已过期：24 库全部在 example-scan 组织有扫描分支；remote 命名不统一 origin/vodscan/example-scan 混用，以 URL 里的组织名判定 B 仓）
- [ ] 二期做 Excel 导出时对齐 VOD-SCAN 已有的 21 列契约：`VOD-SCAN/src/vodscan_web/whitebox/export.py`（BLACKBOX_HEADERS/WHITEBOX_HEADERS）
- [ ] 二期做 PR 自动拉取时参考 `VOD-SCAN/gitcode_pr_spy/`（已有 GitCode PR 导出/分析/功能点三个脚本，是当时调研过的现成思路）

## 7. 代码骨架导读（按依赖顺序）

```
cmd/server/main.go        装配流程：Load config → db.Open(建库+迁移) → store/auth/backup → api.NewServer → HTTP/TLS。先看这个。
internal/config/config.go  新增了 git/sync/opencode 三段；校验至少 1 个 admin。config.example.json 是完整样例。
internal/db/schema.sql    13 张表权威 DDL。**读懂这个=读懂域模型**。注意：双角色条目表的 dev_*/test_* 列是设计核心。
internal/db/migrations.go 迁移框架（注释里有「加新迁移的三步标准动作」）。0001 是 no-op 基线。
internal/auth/auth.go      三角色；Resolve() 先 token 后 cookie；CanConfirmAsDev/AsTest 是确认接口的权限门。
internal/store/store.go    目前唯一 store 文件：nz/nzi 辅助、Audit、库/批次 CRUD、Finding 列表、DevConfirm/TestConfirm、Stats。
internal/api/server.go     路由表（Go 1.22+ method+path 语法）+ auth 中间件 + SPA 回退。handler 在 handlers.go/backup_handlers.go。
internal/api/docs.go       Swagger UI 风格在线文档（/api/docs），openapi.yaml 通过 go:embed 内嵌。
internal/backup/backup.go  VACUUM INTO 快照；比 autofix 版简化（去 FullExport/UploadDir 依赖）。
web/                      index.html + css + js 占位（登录/统计/库列表/注册库）。
webfs.go                  go:embed web → webui.Files。
build-linux.sh/.ps1       部署脚本（从 autofix 改名而来）。deploy/systemd/scanfix.service、deploy/nginx/scanfix.conf。
docs/                     scanfix-design.md + scanfix-prototype.html（从 autofix 仓库迁入的两份交付物）。
```

**从 autofix 复制时的改动记录**（对照用）：删了 api/attachments.go、api/handlers.go、db/migrate_uuid.go、store/{attachments,crud,fullexport,ingest,issuequery,quality,testerstats}.go、internal/export、internal/models；backup 简化签名；module sister-platform→scanfix；:8080→:8081；服务名 stj→scanfix。

## 8. 坑点与经验（踩过的，别再踩）

1. **macOS BSD sed 不支持 `\b`**：`\bstj\b` 替换静默失败。批量改名后必须 grep 验证残留。
2. **schema 首启报 duplicate column name**：本次是 upstream_prs 表 updated_at 写重了。定位方法：python 按 `CREATE TABLE (.*?)\n\);` 逐表提取列名查重（脚本在 autofix memory 里有记录）。**改 schema 后必跑一次启动冒烟**。
3. **bug-demo 用例数据是 TS 文件不是 JSON**（2026-08-31 复核修正）：实跑产物在仓库根 `bug_demo/`（10/25 库有，modal 没有），`.ohos-scan/` 下**无** bug-demo stage 目录。用例数据源 `bug_demo/data/testCases.ts` + `data/cases/chunk_*.ts`（TestCase 含 id/displayId/title/level/moduleCode/moduleName/testSteps/expectedResult/normalExpected/reproObservation），每用例一页 `pages/TestCase_BUG_DEMO_*.tsx`，HAP 在 `dist/entry-default-unsigned.hap`（**unsigned**，signed 在黑盒 outputs/）。解析器需处理 TS 常量提取（正则或 ast），或推动 VOD-SCAN 补 JSON 导出。样例库：`repos/rntpc_datetimepicker/bug_demo/`。
3b. **灰盒用例在 markdown 表格行**：`| GB-Cxx-nnn | 场景 | APIs | 断言 |` 格式，按行提取（已实测 modal 的 29 条）。白盒复核单条 `review-finding-*.json` 与原始 Finding 同构且**含 defect_kind 中文缺陷类别**（可作问题类型下拉参考）；原始 findings 目录是 index.json 清单式（`{count, findings:[{id,file,title,problem_type,source_phase}]}`）。6 库抽查核心产物结构一致。
4. **Playwright 禁 file:// 协议**：验证 HTML 要 `python3 -m http.server <port>` 起临时服务；用完 kill。
4. **设计文档/原型类长文写入**：单次 write_to_file 可能被截断，分段写（write + replace 拼 `<!-- PART2 -->` 占位符）。
5. **sed 批量重编号章节**（如 2→3 全体+1）会吞相邻标题行：**倒序**处理 + grep 完整性校验。
6. autofix 经验（同样适用）：`--restart` 隐含 `--push`；set -e 下 `cond && cmd` 的坑；远端 sqlite3 3.26 不支持 VACUUM INTO（pull-db 走停服拉 wal 路线）；WAL 报 readonly 多半是属主不对（scp 后 chown admin）。
7. **git 状态**：`git add` 后文件改动会显示 AM——正常，无需处理，等用户说提交再 commit。
8. **express concern 前先查记忆**：`.codebuddy/memory/` 两个文件是事实源；HANDOVER/AGENTS 与之冲突时以记忆+用户最新指示为准。

## 9. 环境速查

- 本机：macOS arm64，zsh；Go 1.26.4（`~/go-sdk/go`，已在 PATH，GOPROXY=goproxy.cn）；本目录构建 `go build -o /tmp/scanfix-build ./cmd/server`。
- 本地跑：`cp config.example.json config.json` → `go run ./cmd/server -config config.json` → http://localhost:8081（预置 admin/dev1/test1 密码均 123456）。
- 服务器：阿里云 203.0.113.11（admin 用户），规划端口 :8081、路径 /opt/scanfix、systemd 服务 scanfix。**尚未部署过**——首次部署参考 autofix 的 `--push --restart` 流程（迁移门禁会自动过，因为骨架只有 no-op 基线）。
- 工具：Playwright MCP（前端验证，可截图/直调 JS 断言）；RAG/文档检索按需。
- VOD-SCAN 工程本地路径 `/Users/maintainer/Documents/GitHub/VOD-SCAN/`，其 `repos/rntpc_react-native-modal/.ohos-scan/` 有完整的白盒/黑盒/灰盒产物样本，**写解析器时拿它当测试数据**（review-findings.json、test-cases.json、demo-gen.json、graybox-report.md 都在）。

## 10. 接手后第一件事（建议动作）

1. 读第 1 节导读的全部材料（约 1 小时）。
2. 本地起服务点一遍占位前端，感受现状（10 分钟）。
3. 打开原型 `docs/scanfix-prototype.html` 对比设计文档第 2 节，确认理解无偏差。
4. 有任何与本文档冲突/疑惑的点，**先问用户**（用户明确要求「有问题就向我咨询直到意图保持一致」），不要自行猜测。
5. 然后从第 6.2 节第 1 项（gitfetch 同步器）开始——它是其余一切的地基；写解析器前**实际打开**看样例：白盒/黑盒/灰盒用 `repos/rntpc_react-native-modal/.ohos-scan/`，白盒 Demo 用 `repos/rntpc_datetimepicker/bug_demo/`（modal 无 bug_demo）。本交接的产物结构描述全部来自实测（2026-08-31 复核过），但 VOD-SCAN 迭代快，动手前以现场为准。

