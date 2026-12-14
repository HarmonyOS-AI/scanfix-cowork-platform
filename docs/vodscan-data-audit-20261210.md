# VOD-SCAN 召回率批次数据完整性核查（2026-12-10）

> 本文是 2026-12-10 的生产数据快照，用于区分「上游产物缺失」「平台解析器未兼容」「批次未重新解析」三类情况。后续同步或补产物后，数量可能变化。

## 1. 核查范围与方法

筛选条件：

- 库标签包含实际标签 `1201-vodscan召回率`；
- 批次分支名包含 `vodscan`；
- 库和批次均未软删除。

最终范围为 **19 个库、31 个批次**。核查时将生产数据库中的四类条目数，与 mirror 中各批次记录的 `head_sha` 所对应的原始产物逐批比较。本文未额外验证 GitCode 远端是否在此之后产生了新提交。

下文数量顺序统一为：

**白盒问题 / 白盒 Demo / 黑盒用例 / 灰盒用例**

## 2. 总体情况

| 数据类型 | 有数据批次 | 空数据批次 |
|---|---:|---:|
| 白盒问题 | 19 / 31 | 12 |
| 白盒 Demo | 23 / 31 | 8 |
| 黑盒用例 | 24 / 31 | 7 |
| 灰盒用例 | **31 / 31** | **0** |
| 四类齐全 | **14 / 31** | 17 |

数据库当前条目总量：白盒问题 1705、白盒 Demo 2517、黑盒用例 7670、灰盒用例 7232。

所有目标批次的 `sync_status` 均为 `ok`，但 **同步成功不代表四类产物齐全**：源分支没有产物时，空集也是一次成功同步；批次 HEAD 未变化时，定时同步还可能跳过重新解析。

## 3. 1204 与 1210 批次对照

以下列出存在空类或明显数量变化的库：

| 库 | 1204 | 1210 | 核查结论 |
|---|---|---|---|
| fluttertpc_flutter_blue_plus | 0/167/510/240 | 0/167/510/240 | 两批原始产物都没有白盒 Finding |
| fluttertpc_flutter_pdf_render | 0/101/199/186 | 0/101/199/186 | 两批原始产物都没有白盒 Finding |
| lottie_turbo | 147/147/161/147 | 0/0/0/130 | 1210 原始产物只有灰盒 |
| ohos_dataorm | 0/194/526/362 | 0/194/526/362 | 两批都缺白盒原始产物 |
| ohos_grpc_node | 0/276/917/829 | 0/133/917/829 | 白盒源缺；Demo 从 276 变为 133，数据库与源文件一致 |
| ohos_ijkplayer | 106/106/125/130 | 0/0/0/133 | 1210 原始产物只有灰盒 |
| rntpc_react-native-ble-manager | 89/89/217/108 | 121/0/0/112 | 1210 源缺 Demo、黑盒 |
| rntpc_react-native-fast-image | 62/62/73/74 | 103/0/0/71 | 1210 源缺 Demo、黑盒 |
| rntpc_react-native-gesture-handler | 59/59/198/200 | 100/0/0/252 | 1210 源缺 Demo、黑盒 |
| rntpc_react-native-image-crop-picker | **0**/77/85/80 | — | **平台漏数，原始白盒实际有 77 条** |
| rntpc_react-native-svg | **0/0**/409/330 | 201/0/0/201 | 1204 有新结构未适配；1210 源缺 Demo、黑盒 |
| rntpc_react-native-webview | 48/48/139/79 | 73/0/0/91 | 1210 源缺 Demo、黑盒 |

1210 的 12 个批次中，只有 `ohos_mqtt` 四类齐全：

- 6 个缺白盒：blue_plus、pdf_render、lottie_turbo、dataorm、grpc_node、ijkplayer。
- 7 个缺 Demo 和黑盒：lottie_turbo、ijkplayer、ble-manager、fast-image、gesture-handler、svg、webview。

## 4. 四类数据完整的 14 个批次

- `@ohos/rive`：`vodscan_1204_ohos_rive`
- `flutter_inappwebview_ohos`：`vodscan_flutter_inappwebview_ohos_1204`
- `lottie_turbo`：`vodscan_1204`
- `ohos_ijkplayer`：`vodscan_1204`
- `ohos_mqtt`：`vodscan_1204`、`vodscan-1210`
- `rntpc_react-native-amap3d`：`vodscan_1204`
- `rntpc_react-native-ble-manager`：`vodscan-1204`
- `rntpc_react-native-fast-image`：`vodscan-1204`
- `rntpc_react-native-gesture-handler`：`vodscan-1204`
- `rntpc_react-native-reanimated`：`vodscan_1204`
- `rntpc_react-native-webview`：`vodscan-1204`
- `vap`：`vodscan_1204_vap`
- `webview_flutter`：`vodscan_1204_webview_flutter`

## 5. 平台需要处理的两类问题

### 5.1 image-crop-picker：强制单库同步即可补回

`rntpc_react-native-image-crop-picker` 的 `vodscan_1204` 原始索引中有 **77 条白盒问题**，数据库中没有任何白盒记录；其 Demo、黑盒、灰盒分别为 77、85、80，均与原始产物一致。

原因时间线：

1. 批次于 2026-12-07 14:50 自动登记；
2. `fault-analysis` 解析兼容于当天 19:58 才加入；
3. 后续定时同步发现 `head_sha` 未变化且此前状态为 `ok`，因此跳过了重新解析。

**处理建议：执行一次该库的强制单库同步，预计即可恢复 77 条白盒问题，无需修改代码。**

### 5.2 svg 1204：需要兼容无索引 Finding 和 pipeline Demo

`rntpc_react-native-svg` 的 `vodscan-1204` 原始分支实际还包含：

- **12 条白盒 Finding 单文件**，位于 `fault-analysis` 的 `stages/findings/`，但缺少 `index.json`；
- **62 条白盒 Demo**，位于 `.ohos-scan/pipeline/whitebox/runs/<run>/stages/bug-demo/cases/items/`。

当前解析器存在两个入口限制：

- 白盒问题依赖 review/crash/malfunction/fault-analysis 索引，不会直接收敛无索引的单条 Finding；
- 白盒 Demo 只读取仓库根 `bug_demo/`，不读取上述 pipeline 目录。

**处理建议：先为这两种结构补解析兼容和真实样本测试，再强制同步该库。**

## 6. 上游需要补充的产物

除上述两个平台问题外，其余空类均与当前 mirror 原始产物一致，不是平台同步漏数：

- blue_plus、pdf_render、dataorm、grpc_node 的 1204/1210 均未提交可解析的白盒 Finding；
- lottie_turbo、ijkplayer 的 1210 只有灰盒产物；
- ble-manager、fast-image、gesture-handler、svg、webview 的 1210 有白盒和灰盒，但没有黑盒 `test-cases.json` 和可识别的白盒 Demo；
- ohos_grpc_node 的 Demo 数从 1204 的 276 变为 1210 的 133，数据库与两批源文件分别一致，需要上游确认是否为预期缩减。

这些批次需要在 VOD-SCAN 侧补齐或确认产物后，再由平台同步；仅修改平台解析器无法恢复源分支中不存在的数据。
