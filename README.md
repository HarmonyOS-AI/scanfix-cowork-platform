# scanfix

VOD-SCAN 扫描修复协作平台：把「拉取扫描产物 → 展示 → 双角色确认 → 修复跟踪 → 验证闭环 → 原库 PR」整条协作链搬到线上。

- **设计文档**（唯一设计依据）：[docs/scanfix-design.md](docs/scanfix-design.md)
- **高保真原型**（前端视觉/交互基准）：[docs/scanfix-prototype.html](docs/scanfix-prototype.html)（浏览器直接打开）

## 快速开始

```bash
cp config.example.json config.json   # 修改账号/密码/Token（明文凭证，chmod 600）
go run ./cmd/server -config config.json
# 浏览器打开 http://localhost:8081，预置 admin/123456（另有 dev1、test1）
```

本地验证建议关 TLS（`server.tls_enabled=false`）。当前为骨架阶段：库/批次注册、白盒问题双角色确认、统计、备份、审计已可用；同步器（git 拉取解析产物）、修复组聚合、AI 预审、四标签页前端随迭代实现（见设计文档 14 节一期范围）。

## 架构

单 Go 二进制（API + 内嵌前端），SQLite（modernc 纯 Go，WAL），前端 `go:embed`。技术底座复制自 [sister-platform](../sister-platform)，角色扩展为 admin/dev/test 三角色（开发/测试双列确认）。

| 包 | 职责 |
|---|---|
| `cmd/server` | 装配：config → db.Open → store/auth/backup → api |
| `internal/config` | 读 config.json（账号/Token/GitCode 凭证/同步/opencode） |
| `internal/db` | schema.sql（权威 DDL）+ 版本化迁移（append-only 铁律） |
| `internal/store` | 纯 SQL：库/批次 CRUD、双角色确认、统计、审计 |
| `internal/auth` | 三角色会话（cookie + Bearer/X-API-Token） |
| `internal/api` | 路由/handler/在线文档/SPA |
| `internal/backup` | 定时 VACUUM INTO 快照 |

## 常用命令

```bash
go vet ./... && go build ./...     # 静态检查 + 编译
go test ./...                      # 测试（暂无专门用例，作冒烟）
./build-linux.sh                   # 交叉编译 linux/amd64 -> scanfix-linux-x86_64
./build-linux.sh --push --restart  # 编译+推送+重启远端 systemd 服务 scanfix
```

改 schema 的标准动作：① 改 `internal/db/schema.sql` ② 在 `internal/db/migrations.go` 的 `migrations` 数组**末尾追加**一条幂等迁移 ③ `--push --restart`。**绝不拉推整库**（生产是活数据）。

## 角色权限

| 操作 | admin | dev | test |
|---|---|---|---|
| 注册库/批次、同步、备份、审计 | ✓ | | |
| 白盒问题「开发确认」列（是否是问题+类型+等级+说明） | ✓ | ✓ | |
| 白盒问题「测试确认」列 | ✓ | | ✓ |
| 用例「开发/测试」执行列 | ✓ | ✓/✓ | /✓ |

自动化走 `Authorization: Bearer <token>` 或 `X-API-Token`；UI 走 cookie。凭证全在 config.json，不入库。
