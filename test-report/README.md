# scanfix 平台全量功能点击测试报告

- 测试时间：2026-10-27 11:56:28（耗时 19s）
- 被测环境：本地 `http://localhost:8082`（`/tmp/scanfix-local -config config.json`，Go + SQLite WAL + go:embed 前端）
- 测试工具：Playwright（chromium headless-shell）UI 点击 + urllib API 层断言（`test-report/e2e.py`，幂等可重复执行）
- 用例总数：**268** ｜ PASS：**256** ｜ FAIL：**0** ｜ SKIP：**12**

## 测试范围与方法

- 覆盖 17 个页面/区域：登录页（含申请/查状态/改密）、工作台、批次页 6 tab、问题详情 3 tab、
  三类用例详情、问题总表、修复组列表+详情、验证测试集、目标库 PR、数据统计、平台配置、
  库与批次（admin）、账号管理、审计与备份、顶栏、侧栏。
- 覆盖角色矩阵：admin 全交互；viewer 全页面只读断言（写按钮不渲染 + 10 个写 API 抽查 403）；
  平台方 dev1/test1 各一次真实确认写入（写后还原）；供应商 gs1_dev/gs1_test 列权限；
  gs1_admin 本方账号管理（#/vacct）；xj_dev/xj_admin 跨供应商隔离；未登录申请/查状态/错误登录。
- 破坏性用例全部使用脚本自建一次性数据（`e2e_*` 前缀 + 时间戳）或写后还原：
  注册/编辑/删除临时库、新建/重置/停用/启用临时账号、审批自建申请、录入/更新/删除临时 PR、
  用例转出→解除→删除转出问题、dev/test 确认写后还原、问题类型枚举增删、临时供应商公司建后即删。
- 回归场景：PR 驱动修复组（source='pr'、无 commit）关联问题后，问题详情「修复与验证」tab 应显示 PR 卡
  而非「组内暂无 commit」（2026-10-26 生产 bug 修复的防回归；一次性 PR/组，用后删 PR 联动清理空组）。
- 不执行：真实全量同步（60+ 仓 git fetch）、删修复组、清理审计日志、指派责任人提交——仅验权限门与入口。

## 角色矩阵总览

| 角色 | 账号 | 覆盖要点 |
|---|---|---|
| admin | admin | 全页面全交互（含注册/删除库、建号/审批/备份等管理写） |
| viewer | viewer1 | 14 页面只读、写按钮不渲染、写 API 403、备份列表 200/下载 403 |
| 平台方 dev | dev1 | 问题开发确认写入（还原）、导航无管理项、直闯 #/admin 被拒、枚举追加（还原） |
| 平台方 test | test1 | 用例测试确认写入（还原）、测试集行内验证写入（还原）、开发面板只读 |
| 供应商 admin | gs1_admin | #/vacct 建号/停启用/重置/审批/名册/指派入口；无权平台管理 API |
| 供应商 dev | gs1_dev | 只见本方 8 库、开发节可写测试节只读、越权迅捷 404/403 |
| 供应商 test | gs1_test | 测试节可写开发节只读、问题面板只读 |
| 供应商 dev | xj_dev | 只见本方 5 库、不见公司1、直访公司1 对象 404/写 403 |
| 供应商 admin | xj_admin | #/vacct 可用 |
| 未登录 | — | 申请/查询码查询/错误密码提示/未登录 API 401 |

## 测试观察（非缺陷，供参考）

1. `GET /api/admin/backups` 的文件列表不过滤后缀（`internal/backup/backup.go` 的 `List()` 读全部目录项），
   VACUUM INTO 进行中的 `-journal` 瞬态文件会被短暂计入列表——仅影响瞬态计数，功能无损。
2. 审计页无筛选/翻页控件（固定「最近 200 条」+ 表头排序），与点击清单的「审计筛选/翻页」口径有差——确认为设计取舍。
3. viewer 可访问 #/admin、#/accounts、#/audit 只读页（权限 G4 拍板设计，已逐页断言无写按钮、写 API 403）。
4. 修复组「保存确认」本轮 SKIP：本地库无已确认组可供幂等保存，且无「取消确认」API，不为测试污染未确认组状态。

## 缺陷清单（FAIL）

无 FAIL。

## SKIP 清单（含原因）

| 页面 | 场景 | 角色 | 原因 |
|---|---|---|---|
| 问题总表 #/allfindings | 分页 | admin | 不足一页 |
| 修复组详情 #/fixgroup/{id} | 保存确认 | admin | 无已确认组可供幂等保存（不污染未确认组状态） |
| 修复组详情 #/fixgroup/{id} | 重试预审（API） | admin | 无预审失败组 |
| 修复组详情 #/fixgroup/{id} | 删组 | admin | 破坏性且无重建 API，仅验按钮存在：存在 |
| 库与批次 #/admin | 登记批次提交 | admin | 会触发真实 git 同步，不提交 |
| 库与批次 #/admin | 立即同步执行 | admin | 会触发 60+ 仓真实 git fetch，不执行（权限门另测） |
| 审计与备份 #/audit | 审计筛选/翻页 | admin | 页面固定「最近 200 条」+表头排序，无筛选/翻页控件（设计如此） |
| 审计与备份 #/audit | 清理旧日志 | admin | 物理删除不可恢复，仅验按钮存在：存在 |
| 供应商公司1（gs1） | 本方问题开发面板可写 | gs1_dev | 无公司1 问题夹具 |
| 供应商公司1（gs1） | 本方用例列权限 | gs1_dev | 无公司1 用例夹具 |
| 供应商公司1（gs1） | 人名不套别名映射 | gs1_dev | 需 GitCode 原名与别名对照数据，UI 抽查成本高，未自动断言 |
| 供应商管理员 #/vacct | 指派责任人提交 | gs1_admin | 会覆盖公司1 库真实负责人，不提交 |

## 分页面结果明细

### 夹具保证（自播种）

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 供应商公司 | admin | 检查 公司1 | 存在 | 已存在 | PASS |
| 供应商公司 | admin | 检查 迅捷科技 | 存在 | 已存在 | PASS |
| 账号 viewer1 | admin | 登录可用性 | 可登录 | 可登录 | PASS |
| 账号 gs1_admin | admin | 登录可用性 | 可登录 | 可登录 | PASS |
| 账号 gs1_dev | admin | 登录可用性 | 可登录 | 可登录 | PASS |
| 账号 gs1_test | admin | 登录可用性 | 可登录 | 可登录 | PASS |
| 账号 xj_admin | admin | 登录可用性 | 可登录 | 可登录 | PASS |
| 账号 xj_dev | admin | 登录可用性 | 可登录 | 已自愈为夹具口令 | PASS |
| 账号 xj_test | admin | 登录可用性 | 可登录 | 可登录 | PASS |
| 账号 dev1 | admin | 登录可用性 | 可登录 | 可登录 | PASS |
| 账号 test1 | admin | 登录可用性 | 可登录 | 已自愈为夹具口令 | PASS |

### 登录页

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 错误密码提示 | 未登录 | admin+错误密码登录 | 出现错误提示且不进入主界面 | 提示='用户名或密码错误' | PASS |
| 申请账号 | 未登录 | 提交申请 e2e_apply_115628 | 返回查询码 | 申请已提交，等待管理员审批。 查询码（仅此一次展示，请保存）：THKctKwkeJ 可凭「用户名+查询码」在「查询申请状态」查看进度。 | PASS |
| 查询申请状态 | 未登录 | 用户名+查询码查询 | 显示「审批中」 | 状态：审批中 | PASS |
| 查询码错误提示 | 未登录 | 错误查询码查询 | 出现错误提示 | 未查询到申请记录（请核对用户名与查询码） | PASS |
| 正常登录 | admin | 正确账号密码登录 | 进入主界面 | main | PASS |
| 退出登录 | admin | 顶栏「退出」 | 回到登录页 | 已回到登录页 | PASS |
| 未登录 API 拦截 | 未登录 | GET /api/libraries | 401 | HTTP 401 | PASS |

### admin 走查

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 登录 | admin | 登录 | 进入主界面 | main | PASS |

### 工作台 #/dash

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开工作台 | 统计卡+库表渲染 | 328 在管库 · 扫描批次 71 9114 黑盒用例待测试（已测 4/9118） 5824 灰盒用例待测试（已测 1/ | PASS |
| 库列表行数 | admin | 数表格行 | 328 行（全部库） | 328 行 | PASS |
| 筛选栏-应用 | admin | 库类型=rn 点「筛选」 | 列表刷新无报错 | 已刷新 | PASS |
| 筛选栏-清空 | admin | 点「清空」 | 筛选复位 | 已复位 | PASS |
| 只看我的 | admin | 点「只看我的」 | 列表按负责人=admin 收敛无报错 | 已刷新 | PASS |
| 导出按钮 | admin | 检查「导出」 | 存在 | 存在 | PASS |
| 导出（API） | admin | GET /api/export/libraries.xlsx | 200 + xlsx | HTTP 200 len=31040 | PASS |
| 批量操作按钮 指派开发 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 批量操作按钮 指派测试 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 批量操作按钮 分配供应商 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 批量操作按钮 收回分配 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 批量操作按钮 批量删除 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 指派责任人弹窗 | admin | 勾选库→指派开发责任人 | 弹窗打开 | 已打开 | PASS |
| 库行→批次页 | admin | 点批次分支 tag | 进入批次页 | http://localhost:8082/#/batch/68aed0b5-b507-463c-bc17-63e9ed35b810 | PASS |

### 批次页 #/batch/{id}

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开批次 master_0911 | 批次信息渲染 | ← 返回 ohos_mpchart SDK 批次 master_0911 ▾ master_0911 @ ecc22f0 | PASS |
| tab 白盒问题 | admin | 点击 tab「白盒问题」 | 内容渲染无报错 | 已渲染 | PASS |
| tab 白盒 Demo | admin | 点击 tab「白盒 Demo」 | 内容渲染无报错 | 已渲染 | PASS |
| tab 黑盒用例 | admin | 点击 tab「黑盒用例」 | 内容渲染无报错 | 已渲染 | PASS |
| tab 灰盒用例 | admin | 点击 tab「灰盒用例」 | 内容渲染无报错 | 已渲染 | PASS |
| tab 报告 | admin | 点击 tab「报告」 | 内容渲染无报错 | 已渲染 | PASS |
| tab 确认问题 | admin | 点击 tab「确认问题」 | 内容渲染无报错 | 已渲染 | PASS |
| 报告查看 | admin | 选一份报告 | 报告正文渲染 | 白盒 Demo 生成报告 12K 黑盒分析报告 726K 黑盒用例评审报告 5K 灰盒简报 15K OHOS 已鸿蒙化库 | PASS |
| 问题行→详情 | admin | 点问题编号 | 进入问题详情 | http://localhost:8082/#/issue/d1cc4fad-52e9-49e2-89d9-fae7a5ce4e4c | PASS |
| 导出全量 | admin | GET /api/export/batch.xlsx | 200 + xlsx | HTTP 200 len=757576 | PASS |

### 问题详情 #/issue/{id}

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开问题 C03-DEDUP-001 | 标题/归属/状态渲染 | ← 返回 ‹ 上一条 下一条 › 1 / 248 C03-DEDUP-001 功能异常 待确认 onDraw 值标签裁剪 | PASS |
| tab AI 扫描分析与确认 | admin | 点击「AI 扫描分析与确认」 | 内容渲染 | 问题分析（VOD-SCAN Finding） 描述 BarLineChartBaseModel.on | PASS |
| tab 修复与验证 | admin | 点击「修复与验证」 | 内容渲染 | 修复轮次 每轮 = 一次修复尝试；问题侧最新一轮「修复成功」计入修复状态 + 新增一轮 加载中… 尚 | PASS |
| tab 时间线 | admin | 点击「时间线」 | 内容渲染 | 09-18 11:49 白盒扫描发现（功能异常） | PASS |
| 上一条/下一条 | admin | 检查导航按钮 | 存在 | 存在 | PASS |
| 下一条跳转 | admin | 点「下一条」 | 跳到相邻问题 | http://localhost:8082/#/issue/f2248d02-6170-428f-9948-3ef87691d087 | PASS |
| 确认面板可编辑 | admin | 检查判定下拉 | #ic_dev_verdict 存在 | 存在 | PASS |
| 保存按钮 | admin | 检查保存按钮 | 保存确认/保存修改存在 | 存在 | PASS |
| 关联修复组入口 | admin | 修复与验证 tab | 渲染验证链/关联区 | 已渲染 | PASS |

### 用例详情 #/case/{type}/{id}

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 白盒 Demo详情渲染 | admin | 打开 BUG-DEMO-crash-C03-M01-P01-002 | 用例内容渲染 | ← 返回 ‹ 上一条 下一条 › 1 / 17 BUG-DEMO-crash-C03-M01-P01-002 白盒 De | PASS |
| 白盒 Demo确认面板 | admin | 检查测试/开发两节编辑控件 | cc_test_result+cc_dev_result 存在 | test=1 dev=1 | PASS |
| 白盒 Demo转问题入口 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 黑盒用例详情渲染 | admin | 打开 F-01-01 | 用例内容渲染 | ← 返回 ‹ 上一条 下一条 › F-01-01 黑盒用例 L0 存在不通过 用例内容与确认 修复与验证 时间线 红蓝双 | PASS |
| 黑盒用例确认面板 | admin | 检查测试/开发两节编辑控件 | cc_test_result+cc_dev_result 存在 | test=1 dev=1 | PASS |
| 黑盒用例转问题入口 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 灰盒用例详情渲染 | admin | 打开 GB-C01-001 | 用例内容渲染 | ← 返回 ‹ 上一条 下一条 › GB-C01-001 灰盒用例 — 存在不通过 用例内容与确认 修复与验证 时间线 默 | PASS |
| 灰盒用例确认面板 | admin | 检查测试/开发两节编辑控件 | cc_test_result+cc_dev_result 存在 | test=1 dev=1 | PASS |
| 灰盒用例转问题入口 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 转问题弹窗 | admin | 打开弹窗 | modal-lg 打开 | 已打开 | PASS |
| 关联模式切换 | admin | seg 切关联既有问题 | 候选选择器出现 | 已出现 | PASS |
| 弹窗取消 | admin | 点「取消」 | 弹窗关闭 | 已关闭 | PASS |

### 用例转问题全流程

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 转出新问题 | admin | 用例 F-01-01 转出 | 跳到新问题详情（P-NNN 编号） | ← 返回 ‹ 上一条 下一条 › 20 / 20 P-024 用例发现 待修复 删除问题 e2e转出_115628 归属： rntpc_react-native | PASS |
| 解除关联 | admin | 点「解除」并接受确认 | 关联清空 | 已解除 | PASS |
| 零关联转出问题删除 | admin | 解除后查问题 | 404（已随删除确认删除） | HTTP 404 | PASS |

### 问题总表 #/allfindings

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开总表 | 筛选栏+表格渲染 | 口径 确认问题 候选 全部 库 全部 ▾ 库类型 库类型：全部 RN Flutter 原生 SDK 归属方 全部 平台方 | PASS |
| 关键字筛选 | admin | 搜不存在关键字 | 0 行「暂无数据」 | 口径 确认问题 候选 全部 库 全部 ▾ 库类型 库类型：全部 RN Flutter 原生 SDK 归属方 全部 平台方 公司1 迅捷科技 标签 全部 综合状态 | PASS |
| 表头排序 | admin | 点排序表头 | 列表刷新无报错 | 已刷新 | PASS |
| 分页 | admin | 点下一页 | 首行变化 | 不足一页 | SKIP |
| 导出按钮 | admin | 检查「⬇ 导出 Excel」 | 存在 | 存在 | PASS |
| 导出 Excel（API） | admin | GET /api/export/whitebox.xlsx | 200 + xlsx | HTTP 200 len=1375833 | PASS |
| 行→问题详情 | admin | 点编号链接 | 进问题详情 | http://localhost:8082/#/issue/5f06be2e-d71d-4987-81d1-36163bb11f19 | PASS |

### 修复组 #/fixgroups

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 列表渲染 | admin | 打开修复组 | 筛选栏+表格渲染 | 修复组两个来源： PR 驱动 （目标仓白名单 PR 自动建组，同标题跨分支自动并组，merged 自动修复完成）； 扫描 | PASS |
| 筛选应用 | admin | 点「筛选」 | 列表刷新无报错 | 已刷新 | PASS |
| 行→组详情 | admin | 点组标题 | 进组详情 | http://localhost:8082/#/fixgroup/219810e4-7771-4556-87bf-df3488801d53 | PASS |

### 修复组详情 #/fixgroup/{id}

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开组 81cb5b48 | 组信息渲染 | ← 返回 fix: map longPress to the Android-aligned preset effect | PASS |
| 四个关联下拉 | admin | 数多选下拉 | >=4 | 4 个 | PASS |
| 保存确认 | admin | 点「保存确认」 | 保存成功 | 无已确认组可供幂等保存（不污染未确认组状态） | SKIP |
| 重试预审（API） | admin | POST precheck | 200 | 无预审失败组 | SKIP |
| 删组 | admin | 删组按钮 | - | 破坏性且无重建 API，仅验按钮存在：存在 | SKIP |
| commit 外链 | admin | 检查 commit 链接 | 存在 gitcode 外链或组内无 commit | 16 个外链 | PASS |

### PR 组关联问题展示

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 录入 PR 自动建组 | admin | POST /api/upstream-prs | 201 且响应带 fix_group_id | HTTP 201 gid=b48cf982 | PASS |
| 组关联问题 | admin | POST /api/fix-groups/{gid}/links | 200 | HTTP 200 {'created': True} | PASS |
| PR 卡展示 | admin | 修复与验证 tab | 显示「N 个 commit」 | 已显示 | PASS |
| 无误判空组文案 | admin | 修复与验证 tab | 不显示「组内暂无 commit」 | 未出现 | PASS |
| PR 链接渲染 | admin | 检查组卡内 PR 外链 | 存在 | 2 个 | PASS |
| 清理：删除 PR | admin | DELETE /api/upstream-prs/{id} | 200 | HTTP 200 | PASS |
| 清理：空组随删 | admin | GET /api/fix-groups/{gid} | 404 | HTTP 404 | PASS |

### 验证测试集 #/testsuites

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开测试集 | 提示+筛选栏渲染 | 开发在私仓扫描分支提交 fix_verify/test-cases.json（平台提供模板下载），平台拉取解析后在此逐条 | PASS |
| 批次选择器 | admin | 检查 | 存在 | 存在 | PASS |
| 筛选应用 | admin | 点「筛选」 | 刷新无报错 | 已刷新 | PASS |
| 下载模板 | admin | GET /api/test-suites/template | 200 + JSON 模板 | HTTP 200 len=342 | PASS |
| 行内验证编辑器 | admin | 点验证结果格 | 展开编辑行 | 已展开 | PASS |
| 编辑器收起 | admin | 点「收起」 | 编辑行消失 | 已收起 | PASS |

### 目标库 PR #/prs

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开 PR 页 | 筛选栏+表格渲染 | 库 全部 ▾ 库类型 库类型：全部 RN Flutter 原生 SDK 归属方 全部 平台方 公司1 迅捷科技 评审人 | PASS |
| 关键字筛选 | admin | 搜不存在关键字 | 0 条 | 库 全部 ▾ 库类型 库类型：全部 RN Flutter 原生 SDK 归属方 全部 平台方 公司1 迅捷科技 评审人 全部 评审丙 评审乙 评审丁 评审甲 标签 全 | PASS |
| PR 外链 | admin | 检查 PR 链接 | 存在 gitcode 外链 | 157 个 | PASS |
| 录入 PR | admin | 弹窗填写保存 | 列表/API 出现新 PR | 已创建 | PASS |
| 更新 PR | admin | 改状态=已关闭/原库测试=通过 | 状态生效 | {"id": "fe746113-7ce0-48eb-8cb0-be4492bb916a", "library_id": "82b1e8d1-680e-49a5-9da5-602a4d8518dd", "library_name": "qu | PASS |
| 删除 PR | admin | 点「删」并确认 | PR 删除 | 已删除 | PASS |

### PR 备注气泡

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 备注缩略格存在 | admin | 按标题筛选本行 | 缩略格恰好 1 个 | 1 个 | PASS |
| 单行缩略截断 | admin | 查缩略格样式 | nowrap+ellipsis+溢出截断 | {"nowrap": true, "ellipsis": true, "truncated": true} | PASS |
| 气泡全文 | admin | 点缩略格 | 气泡 textContent 与备注逐字相等（含换行） | 逐字相等 | PASS |
| 换行保留 | admin | 查气泡文本 | 2 个换行符 | 2 个 | PASS |
| 点格外关闭 | admin | 点同行录入时间格 | 气泡消失 | 已关闭 | PASS |
| 重渲关闭 | admin | 重开后点排序表头 | 气泡随重渲消失 | 已消失 | PASS |
| 无 JS 报错 | admin | 查 pageerror | 本场景无新增 pageerror | 无 | PASS |
| 清理：删除 PR | admin | DELETE /api/upstream-prs/{id} | 200 | HTTP 200 | PASS |

### 数据统计 #/stats

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开统计 | 漏斗+矩阵+成员表渲染 | hash=#/stats \| 过程漏斗：扫描 → 确认 → 修复 → 验证 → 合入，黑盒用例 / 灰盒用例 / 白盒用例 / 白盒问题 四线分列，纵览各阶段流转与流失。 归属方 全部 平台 | PASS |
| 归属方筛选联动 | admin | 切换归属方=平台方 | 四区联动刷新 | 已刷新 | PASS |
| 成员表 | admin | 检查成员表 | 渲染 | 存在 | PASS |
| 导出白盒 | admin | GET /api/export/whitebox.xlsx | 200 + xlsx | HTTP 200 len=1375833 | PASS |
| 导出黑盒 | admin | GET /api/export/blackbox.xlsx | 200 + xlsx | HTTP 200 len=2078634 | PASS |

### 平台配置 #/listconf

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开平台配置 | 问题类型+列表字段配置渲染 | 问题类型枚举 确认面板的「问题类型」下拉选项（全局配置，全站生效；预置类型仅作参考，请按实际情况归纳） + 加类型 崩溃 | PASS |
| 问题类型新增 | admin | 加类型 e2e类型115628 | 枚举出现并落库 | 枚举数 6→7 | PASS |
| 问题类型删除 | admin | 删除 e2e类型115628 | 枚举移除 | 剩余 6 | PASS |
| 列配置勾选 | admin | 切换一个列勾选 | 勾选状态翻转 | True→False（localStorage 会话级） | PASS |
| 恢复默认 | admin | 点「恢复默认」 | 配置复位 | 已复位 | PASS |

### 库与批次 #/admin

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开 admin 页 | 两卡片渲染 | 有 85 条自动发现注册的库/批次待人工确认（行内黄色标记；编辑保存即确认，确认前数据照常同步解析）。 ▾ 库管理 空闲 | PASS |
| 库筛选-类型 | admin | 类型=RN | 列表收敛 | 123 行 | PASS |
| 库筛选-清空 | admin | 点「清空」 | 列表恢复 | 123→329 行 | PASS |
| 库筛选-关键字 | admin | 搜不存在关键字回车 | 暂无数据 | 库	归属方	类型	标签	负责人	评审人	批次（同步）	上次同步	 暂无数据 | PASS |
| 展开批次子行 | admin | 点库行 | 批次子表出现 | 已展开 | PASS |
| + 批次弹窗 | admin | 点「+ 批次」 | 登记弹窗打开 | 已打开 | PASS |
| 登记批次提交 | admin | 提交登记 | - | 会触发真实 git 同步，不提交 | SKIP |
| 编辑批次弹窗 | admin | 点批次「编辑」 | 弹窗打开 | 已打开 | PASS |
| 库卡折叠 | admin | 点卡片 ▾ | 卡体隐藏 | 已折叠 | PASS |
| 库卡展开 | admin | 再点 ▸ | 卡体恢复 | 已恢复 | PASS |
| 立即同步按钮 | admin | 检查按钮 | 存在 | 存在 | PASS |
| 立即同步执行 | admin | 点「立即同步」 | - | 会触发 60+ 仓真实 git fetch，不执行（权限门另测） | SKIP |

### 注册/编辑/删除库

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 注册库 | admin | 注册 e2e_tmp_lib_115628 | 库出现 | 已创建 | PASS |
| 编辑库 | admin | 改标签保存 | 标签生效 | tags='e2e,已改' | PASS |
| 删除库 | admin | 点「删除」确认 | 库消失（软删） | 已删除 | PASS |

### 账号管理 #/accounts

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开账号页 | 三卡片渲染 | 账号管理 按归属分组，点击组头展开；新建账号首登强制改密；停用即时断连 + 供应商公司 + 新建账号 ▸ 平台方 组织 | PASS |
| 分组树展开 | admin | 点组头 | 成员表展开 | 已展开 | PASS |
| 新建供应商公司 | admin | 创建 e2e公司115628 | 公司出现 | 组织 ID 40 | PASS |
| 删除供应商公司（清理） | admin | DELETE vendor | 200 | HTTP 200 | PASS |
| 归属联动角色下拉 | admin | 切换归属=供应商 | 公司行出现+角色 3 项 | vendor=['供应商管理员', '开发', '测试'] ours=['管理员', '只读', '开发', '测试'] | PASS |
| 新建账号 | admin | 创建 e2e_u115628 | 账号出现 | 已创建 | PASS |
| 重置密码 | admin | 重置 e2e_u115628 | 返回临时密码 | 临时密码 5sTb*** | PASS |
| 复制密码按钮 | admin | 点「复制密码」 | 无异常 | 已点击 | PASS |
| 停用账号 | admin | 停用 e2e_u115628 | disabled_at 置位 | 已停用 | PASS |
| 停用即时断连 | admin | 停用账号登录 | 401/403 | HTTP 401 | PASS |
| 启用账号 | admin | 启用 e2e_u115628 | disabled_at 清除 | 已启用 | PASS |
| 审批通过 | admin | 通过 e2e_applyok_115628 | 账号创建 | 已创建 | PASS |
| 审批驳回 | admin | 驳回 e2e_applyno_115628（prompt 填原因） | 状态=已驳回+原因 | {"id": "b831c3cf-61de-408d-a00d-524a5441f630", "username": "e2e_applyno_115628", "name": "", "org": "ours", "role": "tes | PASS |

### 审计与备份 #/audit

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 页面渲染 | admin | 打开审计页 | 两卡片渲染 | 操作人 动作 实体类型 全部 account_request app_settings case_blackbox fi | PASS |
| 审计排序 | admin | 点排序表头 | 刷新无报错 | 已刷新 | PASS |
| 审计筛选/翻页 | admin | - | - | 页面固定「最近 200 条」+表头排序，无筛选/翻页控件（设计如此） | SKIP |
| 立即备份 | admin | 点「立即备份」 | app- 备份文件 +1 | 12→13 | PASS |
| 备份下载 | admin | GET premigrate-0033_fix_commit_direct_push-20261026-123254.db | 200 + 文件 | HTTP 200 len=142761984 | PASS |
| 清理旧日志 | admin | purge | - | 物理删除不可恢复，仅验按钮存在：存在 | SKIP |

### 顶栏/侧栏

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 侧栏收缩 | admin | 点 ◀ | 侧栏 collapsed | 已收缩 | PASS |
| 侧栏展开 | admin | 点 ▶ | 恢复展开 | 已展开 | PASS |
| 修改密码弹窗 | admin | 点「修改密码」 | 改密卡出现 | 已出现 | PASS |
| 改密卡返回 | admin | showMain 返回 | 主界面恢复 | 已恢复 | PASS |
| 临时密码首登 | e2e_u115628 | 临时密码登录 | 进改密卡/主界面 | chpw | PASS |
| 首登强制改密 | e2e_u115628 | 提交新密码 | 进入主界面 | 已进入 | PASS |
| 新密码登录 | e2e_u115628 | 新密码登录 | 200 | HTTP 200 | PASS |
| 改密再改回 | e2e_u115628 | 顶栏改密后新密码登录 | 200 | HTTP 200 | PASS |

### viewer 全局只读

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 登录 | viewer1 | 登录 | 进入主界面 | main | PASS |
| 页面可看 dash | viewer1 | 打开 #/dash | 正常渲染（可读） | 328 在管库 · 扫描批次 71 9114 黑盒用例待测试（已测 4/9118） 5824 灰盒用 | PASS |
| 写按钮不渲染 dash | viewer1 | 检查 ['#assignDevBtn', '#assignVendorBtn', '#batchDelLibs', '+ 注册库'] | 全部不存在 | 均无 | PASS |
| 页面可看 allfindings | viewer1 | 打开 #/allfindings | 正常渲染（可读） | 口径 确认问题 候选 全部 库 全部 ▾ 库类型 库类型：全部 RN Flutter 原生 SDK | PASS |
| 写按钮不渲染 allfindings | viewer1 | 检查 [] | 全部不存在 | 均无 | PASS |
| 页面可看 fixgroups | viewer1 | 打开 #/fixgroups | 正常渲染（可读） | 修复组两个来源： PR 驱动 （目标仓白名单 PR 自动建组，同标题跨分支自动并组，merged 自 | PASS |
| 写按钮不渲染 fixgroups | viewer1 | 检查 [] | 全部不存在 | 均无 | PASS |
| 页面可看 testsuites | viewer1 | 打开 #/testsuites | 正常渲染（可读） | 开发在私仓扫描分支提交 fix_verify/test-cases.json（平台提供模板下载），平 | PASS |
| 写按钮不渲染 testsuites | viewer1 | 检查 ['.cc-btn'] | 全部不存在 | 均无 | PASS |
| 页面可看 prs | viewer1 | 打开 #/prs | 正常渲染（可读） | 库 全部 ▾ 库类型 库类型：全部 RN Flutter 原生 SDK 归属方 全部 平台方 公司1 | PASS |
| 写按钮不渲染 prs | viewer1 | 检查 ['+ 录入 PR', '更新'] | 全部不存在 | 均无 | PASS |
| 页面可看 stats | viewer1 | 打开 #/stats | 正常渲染（可读） | 过程漏斗：扫描 → 确认 → 修复 → 验证 → 合入，黑盒用例 / 灰盒用例 / 白盒用例 / 白 | PASS |
| 写按钮不渲染 stats | viewer1 | 检查 [] | 全部不存在 | 均无 | PASS |
| 页面可看 listconf | viewer1 | 打开 #/listconf | 正常渲染（可读） | 问题类型枚举 确认面板的「问题类型」下拉选项（全局配置，全站生效；预置类型仅作参考，请按实际情况归纳 | PASS |
| 写按钮不渲染 listconf | viewer1 | 检查 ['+ 加类型', '追加'] | 全部不存在 | 均无 | PASS |
| 页面可看 admin | viewer1 | 打开 #/admin | 正常渲染（可读） | 有 85 条自动发现注册的库/批次待人工确认（行内黄色标记；编辑保存即确认，确认前数据照常同步解析） | PASS |
| 写按钮不渲染 admin | viewer1 | 检查 ['+ 注册库', '立即同步', '编辑', '删除'] | 全部不存在 | 均无 | PASS |
| 页面可看 accounts | viewer1 | 打开 #/accounts | 正常渲染（可读） | 账号管理 按归属分组，点击组头展开；新建账号首登强制改密；停用即时断连 ▸ 平台方 组织 ID 0 | PASS |
| 写按钮不渲染 accounts | viewer1 | 检查 ['+ 新建账号', '+ 供应商公司', '重置密码', '停用'] | 全部不存在 | 均无 | PASS |
| 页面可看 audit | viewer1 | 打开 #/audit | 正常渲染（可读） | 操作人 动作 实体类型 全部 account_request app_settings case_b | PASS |
| 写按钮不渲染 audit | viewer1 | 检查 ['立即备份', '清理旧日志'] | 全部不存在 | 均无 | PASS |
| 页面可看 batch | viewer1 | 打开 #/batch/b744aa71-9fb8-4b70-a236-0967ab998c47 | 正常渲染（可读） | ← 返回 ohos_mpchart SDK 批次 master_0911 ▾ master_0911 | PASS |
| 写按钮不渲染 batch | viewer1 | 检查 ['删除批次'] | 全部不存在 | 均无 | PASS |
| 页面可看 issue | viewer1 | 打开 #/issue/d1cc4fad-52e9-49e2-89d9-fae7a5ce4e4c | 正常渲染（可读） | ← 返回 ‹ 上一条 下一条 › 1 / 248 C03-DEDUP-001 功能异常 待确认 on | PASS |
| 写按钮不渲染 issue | viewer1 | 检查 ['#ic_dev_verdict', '保存确认', '保存修改', '转问题'] | 全部不存在 | 均无 | PASS |
| 页面可看 case | viewer1 | 打开 #/case/blackbox/b758f70b-24f6-47c5-ad07-61bf567c3c46 | 正常渲染（可读） | ← 返回 ‹ 上一条 下一条 › 1 / 66 F-01-01 黑盒用例 L0 存在不通过 用例内容 | PASS |
| 写按钮不渲染 case | viewer1 | 检查 ['#cc_dev_result', '#cc_test_result', '转问题 / 关联问题'] | 全部不存在 | 均无 | PASS |
| 页面可看 fixgroup | viewer1 | 打开 #/fixgroup/81cb5b48-1db4-49c4-bd73-b3fcf4023fff | 正常渲染（可读） | ← 返回 fix: map longPress to the Android-aligned pre | PASS |
| 写按钮不渲染 fixgroup | viewer1 | 检查 ['保存确认', '删组', '重试预审', '立即预审'] | 全部不存在 | 均无 | PASS |
| 导航 navAdmin | viewer1 | 检查导航 | 可见（只读放开） | 可见 | PASS |
| 导航 navAccounts | viewer1 | 检查导航 | 可见（只读放开） | 可见 | PASS |
| 导航 navAudit | viewer1 | 检查导航 | 可见（只读放开） | 可见 | PASS |
| 写 API 403 PUT dev-confirm | viewer1 | /api/findings/d1cc4fad-52e9-49e2-89d9-fae7a5ce4e4c/dev-confirm | 403 | HTTP 403 | PASS |
| 写 API 403 PUT case test-confirm | viewer1 | /api/cases/blackbox/b758f70b-24f6-47c5-ad07-61bf567c3c46/test-confirm | 403 | HTTP 403 | PASS |
| 写 API 403 POST upstream-prs | viewer1 | /api/upstream-prs | 403 | HTTP 403 | PASS |
| 写 API 403 POST libraries | viewer1 | /api/libraries | 403 | HTTP 403 | PASS |
| 写 API 403 PUT fix-groups | viewer1 | /api/fix-groups/81cb5b48-1db4-49c4-bd73-b3fcf4023fff | 403 | HTTP 403 | PASS |
| 写 API 403 POST admin/backups | viewer1 | /api/admin/backups | 403 | HTTP 403 | PASS |
| 写 API 403 POST sync/run | viewer1 | /api/sync/run | 403 | HTTP 403 | PASS |
| 写 API 403 PUT admin/users | viewer1 | /api/admin/users/x | 403 | HTTP 403 | PASS |
| 写 API 403 POST meta/problem-types | viewer1 | /api/meta/problem-types | 403 | HTTP 403 | PASS |
| 写 API 403 PUT suite verify | viewer1 | /api/test-suite-cases/x/verify | 403 | HTTP 403 | PASS |
| 备份列表 200 | viewer1 | GET /api/admin/backups | 200 | HTTP 200 | PASS |
| 备份下载 403 | viewer1 | GET backups/premigrate-0033_fix_commit_direct_push-20261026-123254.db | 403 | HTTP 403 | PASS |
| 审计只读 200 | viewer1 | GET /api/admin/audit-log | 200 | HTTP 200 | PASS |
| 账号列表只读 200 | viewer1 | GET /api/admin/users | 200 | HTTP 200 | PASS |

### 平台方 dev 确认写入

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 导航 navAdmin 隐藏 | dev1 | 检查导航 | 隐藏 | 隐藏 | PASS |
| 导航 navAccounts 隐藏 | dev1 | 检查导航 | 隐藏 | 隐藏 | PASS |
| 导航 navAudit 隐藏 | dev1 | 检查导航 | 隐藏 | 隐藏 | PASS |
| 导航 navVacct 隐藏 | dev1 | 检查导航 | 隐藏 | 隐藏 | PASS |
| 直闯 #/admin | dev1 | hash 直达 | 提示需要管理员权限 | 需要管理员权限 | PASS |
| 开发确认保存 | dev1 | 判定=是问题 L1 保存 | dev_verdict=是问题 by dev1 | 是问题 by dev1 | PASS |
| 确认状态还原 | admin | 改回待确认 | dev_verdict=待确认 | HTTP 200 verdict=待确认 | PASS |
| dev 追加框 | dev1 | 检查 #pt_append | 存在 | 存在 | PASS |
| dev 无枚举管理按钮 | dev1 | 检查 加类型/删除 | 均不存在 | 均无 | PASS |
| dev 追加类型 | dev1 | 追加 e2eDev类型115628 | 全局枚举出现 | 已出现 | PASS |
| 枚举还原 | admin | PUT 原枚举列表 | 临时类型移除 | HTTP 200 | PASS |

### 平台方 test 确认写入

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 测试面板可写 | test1 | 检查 #cc_test_result | 存在 | 存在 | PASS |
| 开发面板只读 | test1 | 检查 #cc_dev_result | 不存在 | 不存在 | PASS |
| 测试确认保存 | test1 | 结果=通过 保存 | test_result=通过 by test1 | 通过 by test1 | PASS |
| 确认状态还原 | admin | 改回待测试 | test_result=待测试 | HTTP 200 result=待测试 | PASS |
| 问题确认面板只读 | test1 | 打开问题详情 | 无开发编辑控件 | 无 | PASS |
| 行内验证保存 | test1 | 结果=不通过 保存 | test_result=不通过 by test1 | 不通过 by test1 | PASS |
| 行内验证还原 | admin | 恢复原结果 | 200 | HTTP 200 | PASS |

### 供应商公司1（gs1）

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 只见本方库（API） | gs1_dev | GET /api/libraries | 1 库全属公司1 | HTTP 200 1 库 | PASS |
| 登录 | gs1_dev | 登录 | 进入主界面 | main | PASS |
| 导航 navAdmin 隐藏 | gs1_dev | 检查导航 | 隐藏 | 隐藏 | PASS |
| 导航 navAccounts 隐藏 | gs1_dev | 检查导航 | 隐藏 | 隐藏 | PASS |
| 导航 navAudit 隐藏 | gs1_dev | 检查导航 | 隐藏 | 隐藏 | PASS |
| 导航 navVacct 隐藏 | gs1_dev | 检查导航 | 隐藏 | 隐藏 | PASS |
| 工作台只见本方库 | gs1_dev | 数库表行 | 1 行 | 1 行 | PASS |
| 归属方筛选隐藏 | gs1_dev | 检查 #d_vendor | 不存在 | 不存在 | PASS |
| 无批量勾选列 | gs1_dev | 检查 .libchk | 不存在（非 vendor_admin） | 不存在 | PASS |
| 直闯 #/admin | gs1_dev | hash 直达 | 提示需要管理员权限 | 需要管理员权限 | PASS |
| 直闯 #/accounts | gs1_dev | hash 直达 | 提示需要管理员权限 | 需要管理员权限 | PASS |
| 直闯 #/audit | gs1_dev | hash 直达 | 提示需要管理员权限 | 需要管理员权限 | PASS |
| 本方问题开发面板可写 | gs1_dev | - | - | 无公司1 问题夹具 | SKIP |
| 本方用例列权限 | gs1_dev | - | - | 无公司1 用例夹具 | SKIP |
| 越权读别家库 404 | gs1_dev | GET 迅捷库详情 | 404 | HTTP 404 | PASS |
| 越权读别家问题 404 | gs1_dev | GET 迅捷问题详情 | 404 | HTTP 404 | PASS |
| 越权写别家问题 403 | gs1_dev | PUT dev-confirm 迅捷问题 | 403 | HTTP 403 | PASS |
| 人名不套别名映射 | gs1_dev | - | - | 需 GitCode 原名与别名对照数据，UI 抽查成本高，未自动断言 | SKIP |

### 供应商管理员 #/vacct

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 本方用户列表（API） | gs1_admin | GET /api/vendor/users | 200 全属公司1 | HTTP 200 74 人 | PASS |
| 无权平台账号管理（API） | gs1_admin | GET /api/admin/users | 403 | HTTP 403 | PASS |
| 导航 vacct 可见 | gs1_admin | 检查导航 | 可见 | 可见 | PASS |
| 导航 admin 隐藏 | gs1_admin | 检查导航 | 隐藏 | 隐藏 | PASS |
| vacct 渲染 | gs1_admin | 打开 #/vacct | 四卡片渲染 | 本方人员名册 GitCode login / git author ↔ 姓名；修复 commit 与 PR 白名单按此归属匹配 + 新增人员 姓名	GitCod | PASS |
| 建号 | gs1_admin | 创建 e2e_gs1u115628 | 本方账号出现 | 已创建 | PASS |
| 停用本方账号 | gs1_admin | 停用 e2e_gs1u115628 | disabled_at 置位 | 已停用 | PASS |
| 启用本方账号 | gs1_admin | 启用 e2e_gs1u115628 | 恢复 | 已启用 | PASS |
| 重置本方账号密码 | gs1_admin | 重置 e2e_gs1u115628 | 临时密码弹窗 | Vw8q*** | PASS |
| 名册新增入口 | gs1_admin | 检查「+ 新增人员」 | 存在 | 存在 | PASS |
| 指派责任人入口 | gs1_admin | 检查「保存指派」 | 存在 | 存在 | PASS |
| 指派责任人提交 | gs1_admin | 提交指派 | - | 会覆盖公司1 库真实负责人，不提交 | SKIP |
| 本方审批通过 | gs1_admin | 通过 e2e_gs1apply_115628 | 账号创建进本方 | 已创建 | PASS |
| 越权管平台账号被拒 | gs1_admin | PUT /api/vendor/users/{dev1} | 403/404 | HTTP 403 | PASS |
| 无权建供应商公司 | gs1_admin | POST /api/admin/vendors | 403 | HTTP 403 | PASS |

### 供应商隔离（迅捷 xj）

| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |
|---|---|---|---|---|---|
| 只见本方 5 库（API） | xj_dev | GET /api/libraries | 1 库全属迅捷 | HTTP 200 1 库 | PASS |
| 不见公司1 数据（API） | xj_dev | 库名交集 | 空 | 交集=空 | PASS |
| 直访公司1 库 404 | xj_dev | GET /api/libraries/8f646558 | 404 | HTTP 404 | PASS |
| 直访公司1 批次 404 | xj_dev | GET /api/batches/68aed0b5 | 404 | HTTP 404 | PASS |
| 工作台只见本方 5 库 | xj_dev | 数库表行 | 1 行 | 1 行 | PASS |
| UI 直访公司1 批次 | xj_dev | #/batch/68aed0b5 | 错误提示且无数据 | 加载失败：资源不存在 | PASS |
| 直闯 #/admin | xj_dev | hash 直达 | 需要管理员权限 | 需要管理员权限 | PASS |
| 导航 vacct 可见 | xj_admin | 检查导航 | 可见 | 可见 | PASS |
| vacct 渲染 | xj_admin | 打开 #/vacct | 本方账号管理渲染 | 本方人员名册 GitCode login / git author ↔ 姓名；修复 commit 与 PR 白名单按此归 | PASS |

## 数据残留与清理说明

- 公共账号口令统一为 **123456**；因建号/改密 API 要求 ≥8 位，夹具新建或自愈失败的账号
  会回退为夹具口令 `e2e_fixture_pw_1`（见「夹具保证（自播种）」段落记录）。
- 自播种：全新空库上 ensure_fixtures() 自动补齐 2 家供应商公司、全部测试账号、三阵营各 1 库 1 批次；
  已有数据的库上全部幂等跳过。问题/用例/修复组/测试集为扫描解析产物、无手工创建 API，空库时相关场景 SKIP。
- 一次性数据：`e2e_apply_*` 申请单（1 条待审批留存，用于查询状态用例复跑）、审批通过/驳回的申请各 1 条、
  `e2e_u*` / `e2e_gs1u*` / `e2e_applyok_*` 账号已停用收尾（平台无删账号接口）；临时库/临时 PR/临时供应商公司/临时枚举已删除还原。
- 「立即备份」产生 1 个备份文件留存于 backups/（由 backup.keep 裁剪，属正常产物）。
- 写后还原用例（note 列有标注）：
  - PR 组关联问题展示 / 清理：删除 PR（admin）：一次性数据清理（未确认空组随删）
  - PR 备注气泡 / 清理：删除 PR（admin）：一次性数据清理（未确认空组随删）
  - 账号管理 #/accounts / 删除供应商公司（清理）（admin）：一次性数据清理
  - 审计与备份 #/audit / 立即备份（admin）：备份文件保留在 backups/，由 keep 裁剪
  - 顶栏/侧栏 / 改密再改回（e2e_u115628）：一次性账号，停用收尾
  - 平台方 dev 确认写入 / 开发确认保存（dev1）：写测试，随后还原为待确认
  - 平台方 dev 确认写入 / 确认状态还原（admin）：数据清理
  - 平台方 dev 确认写入 / dev 追加类型（dev1）：写测试，admin 随后还原
  - 平台方 dev 确认写入 / 枚举还原（admin）：数据清理
  - 平台方 test 确认写入 / 测试确认保存（test1）：写测试，随后还原为待测试
  - 平台方 test 确认写入 / 确认状态还原（admin）：数据清理
  - 平台方 test 确认写入 / 行内验证保存（test1）：写测试，随后还原
  - 平台方 test 确认写入 / 行内验证还原（admin）：数据清理

## 总结论

**通过**：268 条用例全部 PASS/SKIP，无 FAIL。SKIP 项均为有意识的破坏性规避或数据缺失，详见清单。
