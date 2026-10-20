# scanfix 权限管控体系设计（2026-09-29）

> 本文是权限体系的全量正向设计（目标态描述）。过程性讨论与拍板记录见 `todo/20260929-permissions.md`（存档，不再更新）。
> 现状基线：权限只到角色（admin/dev/test，config.json 明文账号），无阵营/库归属概念。

## 1. 背景与目标

我方（甲方）负责扫描并上传产物（问题/用例）；供应商（乙方，多家）在平台上分析确认测试问题、修复问题、提交 PR，直至修复库代码或用例、保证用例全部通过。

权限体系目标：

- 供应商之间**库级隔离**（互相不可见）
- 我方掌握全局（admin 全权 + 只读角色全局可见防误改）
- 我方开发/测试保留全局编辑确认能力（模拟调试）
- 供应商自治：本方人员、账号、责任人、确认/修复/PR 全流程自助完成

## 2. 权限模型

两个阵营、七个角色：

| 阵营 | 角色 | 定位 |
|---|---|---|
| 我方（ours） | `admin` | 全局最高权限（平台运维 + 全部内容 + 供应商/账号管理），多人 |
| 我方 | `viewer` | 全局只读（含 admin 页/审计/导出），不能改任何数据 |
| 我方 | `dev` / `test` | 全局编辑/确认（含已分配给供应商的库，模拟调试），不做平台级操作 |
| 供应商（vendor） | `vendor_admin` | 三合一：本方库内兼具 dev+test 内容权限 + 管理权（责任人/账号/人员名册/审批） |
| 供应商 | `dev` / `test` | 本方库内按角色列编辑确认（dev 写开发列、test 写测试列），本方库内可查看 |

核心规则：

- **库归属**：一库一家（`libraries.vendor_id`，NULL=未分配我方直管）；可批量分配/收回/改派；收回后供应商立即不可见、数据保留
- **分配不影响我方**：admin 与我方 dev/test 的权限不受库分配影响
- **供应商确认即终态**，无需我方复核
- **供应商内容权限收敛在本方库**，我方内容权限全局

## 3. 角色 × 操作矩阵

| 操作 | 我方 admin | 我方 viewer | 我方 dev | 我方 test | 供应商管理员 | 供应商 dev | 供应商 test |
|---|---|---|---|---|---|---|---|
| 查看数据 | 全局 | 全局只读 | 全局 | 全局 | 本方库 | 本方库 | 本方库 |
| 白盒问题确认（开发列） | ✅ | ❌ | ✅ | ❌ | ✅ 本方库 | ✅ 本方库 | ❌ |
| 用例测试执行（测试列） | ✅ | ❌ | ❌ | ✅ | ✅ 本方库 | ❌ | ✅ 本方库 |
| 用例开发确认（含确认类型） | ✅ | ❌ | ✅ | ❌ | ✅ 本方库 | ✅ 本方库 | ❌ |
| 转出/关联/解除/删除问题 | ✅ | ❌ | ✅ | ✅ | ✅ 本方库 | ✅ 本方库 | ✅ 本方库 |
| 修复组确认/预审/并组 | ✅ | ❌ | ✅ | ❌ | ✅ 本方库 | ✅ 本方库 | ❌ |
| 测试集自验/验证 | ✅ | ❌ | ✅ 自验 | ✅ 验证 | ✅ 本方库 | ✅ 自验 | ✅ 验证 |
| PR 录入/更新/删除 | ✅ | ❌ | ✅ | ✅ 测试结果列 | ✅ 本方库 | ✅ 本方库 | ✅ 测试结果列 |
| 库注册/编辑/删除 | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| 分配库给供应商（批量/收回/改派） | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| 批次登记/编辑/删除 | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| 指派库责任人 | ✅ | ❌ | ❌ | ❌ | ✅ 本方库 | ❌ | ❌ |
| 供应商公司管理 | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| 账号直接创建 | ✅（全部角色） | ❌ | ❌ | ❌ | ✅ 本方 dev/test | ❌ | ❌ |
| 账号申请审批 | ✅（我方申请） | ❌ | ❌ | ❌ | ✅（本方申请） | ❌ | ❌ |
| 本方人员名册（login↔姓名） | ✅（我方人员） | ❌ | ❌ | ❌ | ✅（本方人员） | ❌ | ❌ |
| 问题类型枚举 | ✅ 管理 | ❌ | ✅ 追加 | ❌ | ✅ 追加 | ✅ 追加 | ❌ |
| 同步/基线/聚合/备份 | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| 审计日志查看 | ✅ | ✅ 只读 | ❌ | ❌ | ❌ | ❌ | ❌ |
| Excel 导出 | ✅ | ✅ | ✅ | ✅ | ✅ 本方范围 | ✅ 本方范围 | ✅ 本方范围 |

## 4. 数据模型（迁移 0026）

```
vendors（供应商公司：id / name 唯一 / created_by / 软删）
users（账号：id / username 唯一 / password_hash(bcrypt) / org(ours|vendor) /
      vendor_id→vendors / role(admin|viewer|dev|test|vendor_admin) /
      must_change_pw / created_by / disabled_at / 软删）
libraries.vendor_id → vendors（NULL=未分配我方直管）
user_aliases（人员名册 login↔姓名）+ org / vendor_id（归属甲方或某供应商）
account_requests（账号申请：username/name/org/vendor_id/role/reason /
      password_hash / status(pending|approved|rejected) / reviewer / reject_reason / reviewed_at）
audit_log.library_id（写时反规范化，二期按库过滤审计用；平台级操作 NULL）
```

约束：role 与 org 联动（admin/viewer 仅 ours；vendor_admin 仅 vendor 且必有 vendor_id）；我方角色一律无 vendor_id。

种子：**仅当 users 表为空时**，config.json `users` 迁为 DB 行（明文密码当场 bcrypt 哈希，现有密码不变、不强制改密——DB 有用户后 config users 段不再生效，播种后应从 config 删除该段）；config `tokens` 保留为我方运维 token（角色必须 admin，config 加载时校验；不走用户体系、无首登改密/停用语义，仅限运维脚本使用）。

## 5. 认证与会话

- 登录走 DB users（bcrypt 校验；`disabled_at` 非空拒登）；会话 cookie 同现状（24 字节随机 token、HttpOnly+SameSite=Lax、滑动续期）
- **会话每请求按 username 回查 DB**（落点：`auth.Manager.resolveSession`），实时取 role/org/vendor_id/disabled_at——停用/改角色即时断连生效
- `Identity` 扩展 `Org`/`VendorID`，登录与 `/api/auth/me` 响应带 org/vendor/role/must_change_pw
- **首登强制改密**：`must_change_pw` 账号登录后仅可访问改密接口，改完自动解锁（存量账号豁免，admin 页提示默认密码风险）
- API token：config tokens 原样保留，不注入阵营语义

## 6. 账号生命周期（双通道）

**通道一：管理员直接创建**
- 我方 admin 可建全部角色（含 vendor_admin）；供应商管理员只能建本方 dev/test
- 流程：生成/指定临时密码 → bcrypt 落库 + must_change_pw → 使用人首登强制改密

**通道二：自助申请 + 审批**
- 登录页「申请账号」（免登录，IP 限流）：填用户名/姓名/阵营（我方或供应商下拉）/角色（仅 dev/test）/理由/自填密码
- 审批路由：我方申请→我方 admin；供应商申请→该供应商 vendor_admin（互不可见）
- 通过即写 users 生效；驳回填原因；申请人可在申请页查状态
- 审批入口带 pending 角标；全程审计

**运维操作**：自己改密（验旧密码）；admin 重置任意账号、供应商管理员重置本方 dev/test（重置=临时密码+强制改密）；停用即时断连。

## 7. 库分配与供应商管理

- admin 页「供应商」卡：公司 CRUD + 勾选库**批量**分配/收回/改派；库行与我方视角列表显示归属 tag「已分配：XX 公司」
- API：`POST/GET /api/vendors`、`PUT /api/libraries/assign-vendor`（`{library_ids[], vendor_id}`，空=收回）
- 历史数据跟着库走：改派后新供应商可见全部历史（含前供应商/我方填写内容），供应商可覆盖同角色列，审计留痕可溯来源

## 8. 权限执行架构（三层）

1. **路由角色门**：`s.auth(h, adminOnly)` 平台级端点（库/批次/同步/备份/审计/别名/枚举全量写/供应商与账号管理）维持 adminOnly；新增端点默认 adminOnly，放开需显式声明（deny by default）
2. **对象写门**：`resolveScope(r)` 中间件按路径参数集中解析「对象→batch→library→vendor_id」注入 context；`CanWriteLibrary(vendorID)` 判定（admin/ours dev/test=true；viewer=false；vendor=仅本方）。**多对象规则**：请求中出现多个对象 id（路径或 body，如 DELETE links 的 case+finding、moveCommit 的 target_group、add/removeGroupLink 的 target）必须全部解析到同一 library，任一不符即 403 + authz_deny。body 携带型（assign-owners/createPR/moveCommit target）在 handler 内显式校验。库写门与既有角色列门串联（判定集明确：`CanConfirmAsDev` = admin/dev/vendor_admin，`CanConfirmAsTest` = admin/test/vendor_admin，viewer 全拒）。**凡降权端点，路由注册门与 handler 判定必须同步改**（范例：assign-owners 由 adminOnly 改为登录 + handler 内 policy 判定）
3. **集合过滤**：`VisibleLibraryIDs(ctx, id)`（ours=全部；vendor=本方集合），8 个收口点统一注入（findingCond/queryFixGroups/queryCases/loadChainsBatch/AllLibraryProgress/ListLibraries+ListAllBatches/Stats+StatsFunnel/TestSuiteCounts+MetaFilters），口径=**可见集 ∩ 请求参数**；7 个详情直查（GetIssue/GetCase/GetFixGroup/GetPR/GetBatch/GetLibrary/ExportBatch）命中后校验归属，不在集合返回不存在 → 404

- **可见集契约（防 fail-open）**：`VisibleLibraryIDs` 返回 `(ids []string, scoped bool)`；`scoped=true && len(ids)==0`（供应商 0 库）必须生成恒假条件（`1=0`）——「空」绝不等同「不过滤」，只有 `scoped=false`（我方/内部引擎）才不加条件

配套：

- `policy.go`：策略判定集中（todo 矩阵即策略表，预留 resource:action 演进）
- **404/403 策略**：读详情 404（不泄露存在性）；写 403 短文案不回显归属
- **`authz_deny` 审计**：跨阵营访问被拒时记录 actor/端点/目标，admin 可见（探测信号）
- **前端按行下发 `writable`**：后端算好「角色×库归属」可写标记随行返回，前端确认格/按钮只读 `row.writable && canDev()`，策略不落地两处；角色判定收敛在 `canDev/canTest/isAdmin/isViewer/isVendor` 五函数
- 顺带修复存量跨库 bug：`MoveCommit`/`AddGroupLink` 补同库校验

## 9. 可见性规则（各页面）

- **供应商**：工作台/批次/问题详情/用例详情/修复组/问题总表/测试集/PR/数据统计 全部只出本方库数据；admin 页与审计页不可见（导航隐藏 + API 拒绝）
- **我方 viewer**：全部页面可见（含 admin/审计），所有写按钮隐藏（admin 页约 15 处按钮补 `!isViewer()` 门）
- **详情跳转**：供应商拿到别家任何对象 id 访问详情一律 404

## 10. 人员名册与修复白名单

- `user_aliases` 带归属（我方/某供应商）：我方人员我方 admin 维护，**供应商人员由供应商管理员维护**（管理员页「本方人员」卡）
- **名册读取口径**：`aliasName` 渲染全站需要，登录即可读；`/api/user-aliases` 按归属过滤——我方账号读全表，供应商只读到**我方人员 ∪ 本方人员**（别家供应商人员不可见）
- **修复/PR 白名单按库归属取并集**：未分配库=我方名册；已分配库=归属供应商名册 ∪ 我方名册（我方 admin 也可修供应商的库）——否则供应商人员的修复 commit/PR 会被白名单误杀
- 产出归因：PR 页/修复组/按人统计在供应商视角只出本方人员
- **人名展示口径（拍板）**：别名映射（login→中文名）**对我方生效、对供应商不生效**——供应商全站只显示原始 git id/登录名（推送人/commit 作者/PR 作者/确认人一律原名）；《/api/user-aliases》对供应商按「我方人员 ∪ 本方人员」过滤下发（仅用于白名单匹配与归属统计，不用于展示中文名）

## 11. 全局共享资源规则

- **问题类型枚举**：全局共享，我方 dev/admin 与供应商管理员/开发均可追加（确认面板「+」），治理靠 admin 管理页删除 + 审计留痕
- **审计页**：admin 全权查看、viewer 只读、供应商不开放（一期；二期可按 `audit_log.library_id` 开放本方过滤）
- **同步/git/基线/聚合/备份**：admin 专属，供应商完全不碰
- **导出**：全部端点按可见集裁剪，供应商可导本方范围
- **GitCode 代理** `/api/fix-groups/{id}/pr-commits`：用平台 token 代理 GitCode API，收为**限本方库组**（组归属可校验；供应商看自己组的 PR commit 是正常需求，admin 不受限）

## 12. 实施计划（每批可独立部署）

> 部署前提（拍板）：**全部批次开发完成才上线**——平台当前无真实用户、数据全为测试数据（含已确认内容，可随时清空），G1-G4 中间窗口的权限过宽不构成风险，无需登录开关。若中途要对供应商提前开放，则必须先完成 G4 隔离并验收。

1. **G1 账号体系**：迁移 0026（users/vendors/account_requests/user_aliases 归属/audit_log.library_id）+ config 种子 + 会话回查 + 登录/me 扩字段 + admin 账号管理 + 供应商管理员建号 + 申请审批流 + 首登强制改密 + 前端五判定函数
2. **G2 库归属**：libraries.vendor_id + 分配 API/UI（批量/收回/改派 + 归属 tag + 供应商公司管理）
3. **G3 写权限**：policy.go + resolveScope + 18 个业务写端点库写门 + 3 个无角色门端点补门 + assign-owners 降权（路由门同步改）+ MoveCommit/AddGroupLink/unlinkCaseIssue/removeGroupLink 多对象同库修复 + authz_deny 审计（含读 404 与写 403 统一记录跨阵营）
4. **G4 可见性**：**附全 GET 端点处置表（逐端点标注：集合过滤/详情守卫/scope 中间件/adminOnly/公开，含 stats/members、libraries/{id}/progress、libraries/{id}/batches、link-candidates、批次键五接口、sync/status——不写死数字，验收逐条销项）** + writable 下发 + 前端渲染（viewer 只读版/供应商导航/供应商管理员入口）+ viewer 的 admin 读端点放开（审计查看/备份列表/同步状态对 viewer 改为可读）+ 高危面收口（aliases 按归属过滤、pr-commits 限本方库组且归属校验先于缓存、metaFilters 版本泄露）+ 细节修正（viewer 放开后 admin 页 ~15 个写按钮逐一补 `!isViewer()` 门；修复组「重试全部失败预审」前端改 isAdmin 与后端一致）
5. **G5 测试**：角色×端点 403/404 矩阵（含 viewer 全写端点 403、vendor_admin 建号越权、申请 role 伪造、**供应商 0 库账号全端点返回空**）+ 跨阵营 BOLA 探测用例 + authz_deny 断言 + viewer/vendor_admin/vendor dev/test 四角色走查 + **回写 AGENTS.md 决策 8 与 scanfix-design.md §5 为新角色口径**

## 13. 测试要点

- 每个写端点：7 角色 × 本方/他方/未分配库 的 403/200 矩阵
- BOLA：供应商 A 持供应商 B 的对象 id 直访详情（404）与写接口（403 + authz_deny 审计行）
- 会话：停用账号即刻 401；改角色即时生效；must_change_pw 账号仅能改密
- 申请流：限流/唯一冲突/跨供应商审批隔离/驳回原因展示
- 白名单：已分配库上供应商人员的 commit/PR 正常收、非名册人员不收

## 14. 库级双责任人角色豁免（2026-10-20）

- **规则**：某个库的 `dev_owner` 与 `test_owner` 相同（非空、trim 后相等）且等于当前用户的 **username 或姓名**（姓名取最近一条已通过账号申请的 `account_requests.name`，即 `UserDisplayName` 口径）时，该用户**对这个库**同时拥有开发+测试两个角色的确认/写权限（角色门双开）。
- **仅角色门双开**：库门（`CanWriteLibrary`/libWriteGate 供应商隔离）、可见集过滤、writable 下发全部不变；viewer 命中仍被库门拒（viewer 不可写）。admin 全能、vendor_admin 本就双列——行为不变。供应商 dev/test 也可命中（本方库内）。
- **生效面**：只对该库生效，其他库角色判定不变。匹配是逐请求实时判定（改 owner 即生效/失效），无缓存。
- **实现**：`policy.go` 的 `dualOwnerGrant`（读 `libraries.dev_owner/test_owner`）+ `roleGate`/`effCanConfirm`（先短路原角色门，不命中再回落豁免，豁免之外行为逐字不变）；`auth.Identity` 加 `Name` 字段随会话回查填充。角色门调用点集中在 handlers/cases/round/testsuite/fixgroup/pr 六组 handler；`alias_handlers`（账户映射，阵营级配置无库上下文）与 `attachment_handlers`（两角色任一即过）不适用。
- **前端**：`/api/auth/me` 下发 `dual_libs`（命中豁免的库 id 集，`store.DualOwnerLibraryIDs`），行级判断用 `canDevRow(libID)/canTestRow(libID)`（= 全局角色门 ∪ dual_libs 命中）；全局配置入口（问题类型「+」、平台配置页、录入 PR 按钮）仍用全局 `canDev()/canTest()`。配套把 Finding/Case/测试集用例行补发 `library_id`（顺带修复问题总表「归属方」列渲染空白）。

---

## 评审修正说明（2026-09-29 对抗评审后）

经独立对抗评审（4 高 13 中 8 低），处置如下：

- **实施顺序空洞（H1）不修**：拍板「全部开发完成才上线」，当前无真实用户、数据全为测试数据可随时清空；若提前对供应商开放则必须先完成 G4
- **读端点漏网（H2）修**：G4 改为全 GET 端点处置表逐条销项，不写死「8+7」数字
- **空可见集 fail-open（H3）修**：§8 契约写明 `(ids, scoped)` 与恒假条件
- **登录爆破（H4）不修**：调试期不当生产考虑，默认密码仅调试用、上线前统一改掉；账号体系的停用即时断连/角色即时生效已覆盖主要运维诉求
- **拍板从简**：名册准入不设审批（仅审计）——白名单匹配对象是**供应商自己那批库上的 commit/PR**，能往那些私仓推代码的本来就是他们团队的人，名册写错 login 也不会有外来代码混进来；且名册只是「收不收」的过滤器与归因名册，不授予任何平台/仓库权限。供应商确认即终态不加分人校验；申请页改为填**组织 ID**（数字串，不暴露公司名单）；会话 TTL 统一不分阵营
- **人名口径（拍板）**：别名映射对供应商不生效，全站显示原始 git id/登录名
- 其余技术修正（多对象同库总规则、降权路由同步、角色门判定集、种子规则、token 角色强制 admin、pr-commits 校验先于缓存、viewer 读端点放开、文档回写任务）已直接落入正文
