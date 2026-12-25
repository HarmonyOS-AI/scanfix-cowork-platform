package db

// 版本化迁移框架：所有 schema/数据整形变更收敛为「代码里的一条迁移」，随二进制部署，
// 启动时对活数据就地应用并登记，从此不靠拉推整库改结构（避免覆盖生产数据）。
//
// 加新迁移的规范（新需求来了怎么改库）：
//  1. 改 schema.sql，让【全新库】直接建成最新结构（加列/加表/加索引）。
//  2. 在下面 migrations 末尾【追加】一条 {ID, Up}，做【幂等】的 ALTER + 任意 DML 回填/订正。
//  3. build-linux.sh --push --restart：远端重启时先自动快照，再应用这条新迁移并登记，数据零覆盖。
//
// 幂等约定（重要）：Up 与「登记 INSERT」不在同一事务里，故每条迁移都必须写成幂等
// （ALTER 忽略 duplicate column name）。这样即便在 Up 与登记之间崩溃，下次重跑也安全。
// ID 用「NNNN_描述」顺序命名，登记后不再重跑。

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// migration 一条有序迁移。
type migration struct {
	ID string
	Up func(ctx context.Context, d *sql.DB) error
}

// migrations 有序注册表（append-only：已发布条目不改不删不重排）。
var migrations = []migration{
	{
		// scanfix 首条基线：全新库由 schema.sql 直接建成最新结构，无需整形；
		// 存量库如有历史结构，后续按需追加真正的整形迁移。
		ID: "0001_baseline",
		Up: func(ctx context.Context, d *sql.DB) error { return nil },
	},
	{
		// upstream_prs 增加 pr_author 列（PR 作者白名单过滤用）。
		ID: "0002_pr_author",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE upstream_prs ADD COLUMN pr_author TEXT`); err != nil {
				// 幂等：已存在该列则忽略
				if strings.Contains(err.Error(), "duplicate column name") {
					return nil
				}
				return err
			}
			return nil
		},
	},
	{
		// 自动拉取的 PR：closed 曾被误映射为「被拒」，改回「已关闭」。
		// 只动 updated_by='auto' 的行（人工改过的状态不碰）。
		ID: "0003_pr_closed_status",
		Up: func(ctx context.Context, d *sql.DB) error {
			_, err := d.ExecContext(ctx,
				`UPDATE upstream_prs SET status='已关闭' WHERE status='被拒' AND submitted_by='auto' AND updated_by='auto'`)
			return err
		},
	},
	{
		// 白盒问题开发确认补充字段：根因分析 + 相关资料（对齐姊妹工程问题表单）。
		ID: "0004_finding_dev_fields",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, col := range []string{"dev_root_cause", "dev_ref_links"} {
				if _, err := d.ExecContext(ctx, `ALTER TABLE whitebox_findings ADD COLUMN `+col+` TEXT`); err != nil {
					// 幂等：已存在该列则忽略
					if strings.Contains(err.Error(), "duplicate column name") {
						continue
					}
					return err
				}
			}
			return nil
		},
	},
	{
		// 修复组 PR 驱动（spec docs/pr-driven-fixgroups.md）：fix_groups 加来源与 PR 信息列。
		// source: commit=老扫描组（默认存量） pr=目标仓 PR 驱动组。
		ID: "0005_fixgroup_pr_source",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`ALTER TABLE fix_groups ADD COLUMN source TEXT NOT NULL DEFAULT 'commit' CHECK (source IN ('commit','pr'))`,
				`ALTER TABLE fix_groups ADD COLUMN pr_url TEXT`,
				`ALTER TABLE fix_groups ADD COLUMN pr_number INTEGER`,
				`ALTER TABLE fix_groups ADD COLUMN pr_base_branch TEXT`,
				`ALTER TABLE fix_groups ADD COLUMN pr_commit_count INTEGER NOT NULL DEFAULT 0`,
			}
			for _, st := range stmts {
				if _, err := d.ExecContext(ctx, st); err != nil {
					// 幂等：已存在该列则忽略
					if strings.Contains(err.Error(), "duplicate column name") {
						continue
					}
					return err
				}
			}
			// PR 组按 (library_id, pr_url) 去重（部分唯一索引，软删/空值不占位）
			_, err := d.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS uq_fix_groups_pr ON fix_groups(library_id, pr_url) WHERE deleted_at IS NULL AND pr_url IS NOT NULL`)
			return err
		},
	},
	{
		// 人员别名映射表（GitCode login / git author → 平台用户名；admin 界面在线配置）。
		// 新表：CREATE TABLE 对老库生效（schema 先于迁移执行但表是新建的，无列引用问题）。
		ID: "0006_user_aliases",
		Up: func(ctx context.Context, d *sql.DB) error {
			_, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS user_aliases (
				id                TEXT PRIMARY KEY,
				platform_username TEXT NOT NULL,
				gitcode_login     TEXT,
				git_author        TEXT,
				note              TEXT,
				created_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				updated_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				deleted_at        INTEGER
			)`)
			if err != nil {
				return err
			}
			if _, err := d.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS uq_alias_login ON user_aliases(gitcode_login) WHERE deleted_at IS NULL AND gitcode_login IS NOT NULL`); err != nil {
				return err
			}
			if _, err := d.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS uq_alias_git ON user_aliases(git_author) WHERE deleted_at IS NULL AND git_author IS NOT NULL`); err != nil {
				return err
			}
			_, err = d.ExecContext(ctx, `CREATE TRIGGER IF NOT EXISTS trg_user_aliases_updated AFTER UPDATE ON user_aliases
				FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				BEGIN UPDATE user_aliases SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;`)
			return err
		},
	},
	{
		// libraries 加 tags 列（库标签，对齐姊妹工程标签能力）。
		ID: "0007_library_tags",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE libraries ADD COLUMN tags TEXT`); err != nil {
				// 幂等：已存在该列则忽略
				if strings.Contains(err.Error(), "duplicate column name") {
					return nil
				}
				return err
			}
			return nil
		},
	},
	{
		// 三类用例表补开发确认字段（对齐白盒问题确认面板：类型/等级/根因分析/相关资料）。
		ID: "0008_case_dev_fields",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, tbl := range []string{"whitebox_demos", "blackbox_cases", "graybox_cases"} {
				for _, col := range []string{"dev_ptype", "dev_severity", "dev_root_cause", "dev_ref_links"} {
					if _, err := d.ExecContext(ctx, `ALTER TABLE `+tbl+` ADD COLUMN `+col+` TEXT`); err != nil {
						// 幂等：已存在该列则忽略
						if strings.Contains(err.Error(), "duplicate column name") {
							continue
						}
						return err
					}
				}
			}
			return nil
		},
	},
	{
		// 平台级键值设置表（问题类型枚举等 admin 在线配置）。
		ID: "0009_app_settings",
		Up: func(ctx context.Context, d *sql.DB) error {
			_, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS app_settings (
				key        TEXT PRIMARY KEY,
				value      TEXT,
				updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
			)`)
			return err
		},
	},
	{
		// 清理问题族建族套话备注（规则自动建族/AI 归族建族）：来源已由 created_by 记录，
		// 每条族卡重复展示无信息量，新建族已不再写入（aggregate/families.go、family_handlers.go）。
		// 守卫：问题族功能已随 0022 删除，新库 schema 无 issue_families 表，表不存在时跳过。
		ID: "0010_family_note_cleanup",
		Up: func(ctx context.Context, d *sql.DB) error {
			var tbl string
			if err := d.QueryRowContext(ctx,
				`SELECT name FROM sqlite_master WHERE type='table' AND name='issue_families'`).Scan(&tbl); err == sql.ErrNoRows {
				return nil
			} else if err != nil {
				return err
			}
			_, err := d.ExecContext(ctx, `UPDATE issue_families SET note=NULL
				WHERE note IN ('规则自动建族（file+symbol+标题相似）','AI 归族建族')`)
			return err
		},
	},
	{
		// 修复存量被截断的自动建族标题：建族时曾截断到 60 字符（已取消），
		// 若族标题是某成员问题标题的前缀，则回填该成员的完整标题（取最长匹配，幂等）。
		// 守卫：问题族功能已随 0022 删除，新库 schema 无 issue_families 表，表不存在时跳过。
		ID: "0011_family_title_restore",
		Up: func(ctx context.Context, d *sql.DB) error {
			var tbl string
			if err := d.QueryRowContext(ctx,
				`SELECT name FROM sqlite_master WHERE type='table' AND name='issue_families'`).Scan(&tbl); err == sql.ErrNoRows {
				return nil
			} else if err != nil {
				return err
			}
			_, err := d.ExecContext(ctx, `UPDATE issue_families SET title = (
				SELECT w.title FROM whitebox_findings w
				WHERE w.family_id = issue_families.id AND w.deleted_at IS NULL
				  AND substr(w.title, 1, length(issue_families.title)) = issue_families.title
				ORDER BY length(w.title) DESC LIMIT 1)
			WHERE created_by = 'auto' AND deleted_at IS NULL AND EXISTS (
				SELECT 1 FROM whitebox_findings w
				WHERE w.family_id = issue_families.id AND w.deleted_at IS NULL
				  AND length(w.title) > length(issue_families.title)
				  AND substr(w.title, 1, length(issue_families.title)) = issue_families.title)`)
			return err
		},
	},
	{
		// 性能：补修复组相关高频过滤/关联列索引（ListFixGroups 相关子查询、链路查询都打在这几列上，此前全表扫描）。
		ID: "0012_fixgroup_indexes",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, q := range []string{
				`CREATE INDEX IF NOT EXISTS ix_fix_commits_group ON fix_commits(fix_group_id) WHERE deleted_at IS NULL`,
				`CREATE INDEX IF NOT EXISTS ix_upstream_prs_group ON upstream_prs(fix_group_id) WHERE deleted_at IS NULL`,
				`CREATE INDEX IF NOT EXISTS ix_fix_groups_lib ON fix_groups(library_id) WHERE deleted_at IS NULL`,
			} {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// PR 状态收敛为 GitCode 三态映射（评审中/已合入/已关闭）：移除纯人工语义「被拒」，
		// 存量人工标的「被拒」归并为「已关闭」（回退修复改由「原库测试不通过」或修复组手动重开承担）。
		ID: "0013_pr_status_drop_rejected",
		Up: func(ctx context.Context, d *sql.DB) error {
			_, err := d.ExecContext(ctx, `UPDATE upstream_prs SET status='已关闭' WHERE status='被拒'`)
			return err
		},
	},
	{
		// 审计日志按实体反查索引（对齐姊妹工程，按库/问题维度查操作史用）。
		ID: "0014_audit_entity_index",
		Up: func(ctx context.Context, d *sql.DB) error {
			_, err := d.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS ix_audit_entity ON audit_log(entity_type, entity_id)`)
			return err
		},
	},
	{
		// 自动发现注册：libraries/scan_batches 加 auto_registered 标记（1=自动发现待人工确认）。
		ID: "0015_auto_registered",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, q := range []string{
				`ALTER TABLE libraries ADD COLUMN auto_registered INTEGER NOT NULL DEFAULT 0`,
				`ALTER TABLE scan_batches ADD COLUMN auto_registered INTEGER NOT NULL DEFAULT 0`,
			} {
				if _, err := d.ExecContext(ctx, q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
					return err
				}
			}
			return nil
		},
	},
	{
		// 多包仓（monorepo）支持：批次产物根前缀（packages/<pkg> 或 <包名>/，空=仓根）。
		// 同步时自动探测（根无 .ohos-scan 时按目录搜索），也可登记时人工指定。
		ID: "0016_batch_product_path",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE scan_batches ADD COLUMN product_path TEXT`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			return nil
		},
	},
	{
		// 多包仓拆子库：libraries 加 pkg（包名；samples 型仓 master_<包>_<日期> 分支每包一库），
		// 唯一索引从 private_repo_url 单列改为 (private_repo_url, pkg)（同仓多子库共存）。
		ID: "0017_library_pkg",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE libraries ADD COLUMN pkg TEXT`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			if _, err := d.ExecContext(ctx, `DROP INDEX IF EXISTS uq_libraries_private`); err != nil {
				return err
			}
			_, err := d.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS uq_libraries_repo_pkg ON libraries(private_repo_url, COALESCE(pkg,'')) WHERE deleted_at IS NULL`)
			return err
		},
	},
	{
		// 白盒复核台账表（review-ledger.json 落库；schema.sql 同构，新库走 schema，老库走这里）。
		ID: "0018_review_ledger",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS whitebox_review_ledger (
				  id              TEXT PRIMARY KEY,
				  batch_id        TEXT NOT NULL REFERENCES scan_batches(id),
				  finding_ref     TEXT NOT NULL,
				  source_scanner  TEXT,
				  original_id     TEXT,
				  original_title  TEXT,
				  original_symptom TEXT,
				  decision        TEXT,
				  disposition     TEXT,
				  problem_type    TEXT,
				  decision_reason TEXT,
				  caller_impact   TEXT,
				  trigger_paths   TEXT,
				  dedup_text      TEXT,
				  created_at      INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at      INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at      INTEGER
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_wb_ledger ON whitebox_review_ledger(batch_id, finding_ref) WHERE deleted_at IS NULL`,
				`CREATE TRIGGER IF NOT EXISTS trg_wb_ledger_updated AFTER UPDATE ON whitebox_review_ledger
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE whitebox_review_ledger SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 批次报告表（.ohos-scan/ 下四份 md 报告原文落库；schema.sql 同构）。
		ID: "0019_batch_reports",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS batch_reports (
				  id         TEXT PRIMARY KEY,
				  batch_id   TEXT NOT NULL REFERENCES scan_batches(id),
				  kind       TEXT NOT NULL,
				  title      TEXT NOT NULL,
				  content    TEXT NOT NULL,
				  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at INTEGER
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_batch_reports ON batch_reports(batch_id, kind) WHERE deleted_at IS NULL`,
				`CREATE TRIGGER IF NOT EXISTS trg_batch_reports_updated AFTER UPDATE ON batch_reports
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE batch_reports SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 开发确认补充 4 字段：问题类型分析/问题影响分析/修复优先级分析/修复方案
		// （白盒问题 + 三类用例表，对齐 0004/0008 的加列模式）。
		ID: "0020_dev_analysis_fields",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, tbl := range []string{"whitebox_findings", "whitebox_demos", "blackbox_cases", "graybox_cases"} {
				for _, col := range []string{"dev_ptype_analysis", "dev_impact_analysis", "dev_priority_analysis", "dev_fix_plan"} {
					if _, err := d.ExecContext(ctx, `ALTER TABLE `+tbl+` ADD COLUMN `+col+` TEXT`); err != nil {
						// 幂等：已存在该列则忽略
						if strings.Contains(err.Error(), "duplicate column name") {
							continue
						}
						return err
					}
				}
			}
			return nil
		},
	},
	{
		// 批次推送人：=产物基线 commit 作者（同步时自动回填空值；编辑批次可人工改）。
		ID: "0021_batch_pushed_by",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE scan_batches ADD COLUMN pushed_by TEXT`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			return nil
		},
	},
	{
		// 问题族功能删除（2026-09-24 拍板，todo/20260924.md M4；跨版本折叠职责归修复组 fix_links M:N）：
		// DROP issue_families 表 + whitebox_findings.family_id 列 + 相关索引/触发器。
		// 顺序关键：连接开 foreign_keys(1)，必须先 DROP 列（连带删除其 FK 约束）再 DROP 父表，
		// 否则 DROP TABLE 的隐式 DELETE 触发子表 FK 检查报 constraint failed (787)。
		// 幂等：表/索引/触发器 IF EXISTS；列不存在（新库 schema 已无该列）容错跳过。
		ID: "0022_drop_issue_families",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, q := range []string{
				`DROP TRIGGER IF EXISTS trg_issue_families_updated`,
				`DROP INDEX IF EXISTS ix_wb_findings_family`,
			} {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			if _, err := d.ExecContext(ctx, `ALTER TABLE whitebox_findings DROP COLUMN family_id`); err != nil {
				// 幂等：新库 schema 已无此列则忽略
				if !strings.Contains(err.Error(), "no such column") {
					return err
				}
			}
			_, err := d.ExecContext(ctx, `DROP TABLE IF EXISTS issue_families`)
			return err
		},
	},
	{
		// 用例↔问题 M:N 关联表重构（2026-09-24 拍板彻底版，todo/20260924.md M8+M11）：
		// ① 建 case_issue_links（role=source 部分唯一索引：一用例只转一次）；
		// ② 三用例表 DROP related_finding_id/derived_finding_id 两列——存量关联不搬运
		//   （未投产，用户明确关联清零重建，见修正点 9）；whitebox_demos.finding_id 保留（产物数据，修正点 11）；
		// ③ 三用例表加 dev_confirm_type（开发确认类型：库问题/用例问题/非问题，NULL=待确认）。
		// 幂等：表/索引 IF NOT EXISTS；DROP 列容错 no such column；ADD 列容错 duplicate column。
		ID: "0023_case_issue_links",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, q := range []string{
				`CREATE TABLE IF NOT EXISTS case_issue_links (
				  id         TEXT PRIMARY KEY,
				  case_type  TEXT NOT NULL CHECK (case_type IN ('demo','blackbox','graybox')),
				  case_id    TEXT NOT NULL,
				  finding_id TEXT NOT NULL REFERENCES whitebox_findings(id),
				  role       TEXT NOT NULL CHECK (role IN ('source','related')),
				  created_by TEXT,
				  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_case_links_source ON case_issue_links(case_type, case_id) WHERE role='source'`,
				`CREATE INDEX IF NOT EXISTS ix_case_links_case ON case_issue_links(case_type, case_id)`,
				`CREATE INDEX IF NOT EXISTS ix_case_links_finding ON case_issue_links(finding_id)`,
			} {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			for _, tbl := range []string{"whitebox_demos", "blackbox_cases", "graybox_cases"} {
				for _, col := range []string{"related_finding_id", "derived_finding_id"} {
					if _, err := d.ExecContext(ctx, `ALTER TABLE `+tbl+` DROP COLUMN `+col); err != nil {
						// 幂等：新库 schema 已无此列则忽略
						if !strings.Contains(err.Error(), "no such column") {
							return err
						}
					}
				}
				if _, err := d.ExecContext(ctx, `ALTER TABLE `+tbl+` ADD COLUMN dev_confirm_type TEXT`); err != nil {
					// 幂等：已存在该列则忽略
					if !strings.Contains(err.Error(), "duplicate column") {
						return err
					}
				}
			}
			return nil
		},
	},
	{
		// 报告名称显化白盒/黑盒归属（解析器 parser/reports.go 同步改，存量标题就地更新；
		// test_analysis=黑盒分析报告、graybox=灰盒简报 原名已显化不用动）。
		ID: "0024_report_titles",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, u := range [][2]string{
				{"黑盒用例评审报告", "case_review"},
				{"白盒 Demo 生成报告", "demo_gen"},
			} {
				if _, err := d.ExecContext(ctx, `UPDATE batch_reports SET title=? WHERE kind=?`, u[0], u[1]); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 用例↔问题关联改完全对称 M:N（2026-09-28 用户定：转出/关联只是来源标记，基数限制应一致）：
		// 去掉「一用例只转一次」的部分唯一索引——允许一转多（一用例暴露多个新缺陷）、source+related 共存。
		// 防呆下沉到校验：同用例+同问题+同角色不允许重复（CaseToIssue）；二次转出前端软提示。
		ID: "0025_case_links_symmetric",
		Up: func(ctx context.Context, d *sql.DB) error {
			_, err := d.ExecContext(ctx, `DROP INDEX IF EXISTS uq_case_links_source`)
			return err
		},
	},
	{
		// 权限体系 G1 账号体系（docs/permissions-design.md §4）：
		// vendors（供应商公司，seq=数字组织 ID）/ users（DB 登录账号，bcrypt）/ account_requests（账号申请审批）；
		// user_aliases 加 org/vendor_id 归属列（存量行默认 org='ours'）；audit_log 加 library_id（写时反规范化预留）。
		// 幂等：表/索引/触发器 IF NOT EXISTS；ALTER 列容错 duplicate column（新库 schema 已含）。
		ID: "0026_permission_accounts",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS vendors (
				  id         TEXT PRIMARY KEY,
				  name       TEXT NOT NULL,
				  seq        INTEGER NOT NULL,
				  created_by TEXT,
				  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at INTEGER
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_vendors_name ON vendors(name) WHERE deleted_at IS NULL`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_vendors_seq ON vendors(seq)`,
				`CREATE TRIGGER IF NOT EXISTS trg_vendors_updated AFTER UPDATE ON vendors
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE vendors SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
				`CREATE TABLE IF NOT EXISTS users (
				  id             TEXT PRIMARY KEY,
				  username       TEXT NOT NULL,
				  password_hash  TEXT NOT NULL,
				  org            TEXT NOT NULL CHECK (org IN ('ours','vendor')),
				  vendor_id      TEXT REFERENCES vendors(id),
				  role           TEXT NOT NULL CHECK (role IN ('admin','viewer','dev','test','vendor_admin')),
				  must_change_pw INTEGER NOT NULL DEFAULT 0,
				  created_by     TEXT,
				  created_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  disabled_at    INTEGER,
				  deleted_at     INTEGER,
				  CHECK ((role IN ('admin','viewer') AND org='ours') OR (role='vendor_admin' AND org='vendor') OR (role IN ('dev','test'))),
				  CHECK ((org='vendor' AND vendor_id IS NOT NULL) OR (org='ours' AND vendor_id IS NULL))
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_users_username ON users(username) WHERE deleted_at IS NULL`,
				`CREATE INDEX IF NOT EXISTS ix_users_vendor ON users(vendor_id) WHERE deleted_at IS NULL`,
				`CREATE TRIGGER IF NOT EXISTS trg_users_updated AFTER UPDATE ON users
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE users SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
				`CREATE TABLE IF NOT EXISTS account_requests (
				  id            TEXT PRIMARY KEY,
				  username      TEXT NOT NULL,
				  name          TEXT,
				  org           TEXT NOT NULL CHECK (org IN ('ours','vendor')),
				  vendor_id     TEXT REFERENCES vendors(id),
				  role          TEXT NOT NULL CHECK (role IN ('dev','test')),
				  reason        TEXT,
				  password_hash TEXT NOT NULL,
				  query_code    TEXT NOT NULL,
				  status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
				  reviewer      TEXT,
				  reviewed_at   INTEGER,
				  reject_reason TEXT,
				  created_at    INTEGER NOT NULL DEFAULT (strftime('%s','now'))
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_acct_req_pending ON account_requests(username) WHERE status='pending'`,
				`CREATE INDEX IF NOT EXISTS ix_acct_req_vendor ON account_requests(vendor_id, status)`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			// user_aliases 归属列：org NOT NULL DEFAULT 'ours'（存量行自动落 'ours'，无需回填）
			for _, q := range []string{
				`ALTER TABLE user_aliases ADD COLUMN org TEXT NOT NULL DEFAULT 'ours' CHECK (org IN ('ours','vendor'))`,
				`ALTER TABLE user_aliases ADD COLUMN vendor_id TEXT REFERENCES vendors(id)`,
				`ALTER TABLE audit_log ADD COLUMN library_id TEXT`,
			} {
				if _, err := d.ExecContext(ctx, q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
					return err
				}
			}
			return nil
		},
	},
	{
		// 权限体系 G2 库归属（docs/permissions-design.md §7）：libraries 加 vendor_id
		//（NULL=未分配我方直管；一库一家，可批量分配/收回/改派，历史数据跟着库走）。
		// 幂等：ALTER 容错 duplicate column（新库 schema 已含）；索引 IF NOT EXISTS。
		ID: "0027_library_vendor",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE libraries ADD COLUMN vendor_id TEXT REFERENCES vendors(id)`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return err
				}
			}
			_, err := d.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS ix_libraries_vendor ON libraries(vendor_id) WHERE deleted_at IS NULL`)
			return err
		},
	},
	{
		ID: "0028_fix_rounds",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS fix_rounds (
				  id           TEXT PRIMARY KEY,
				  owner_type   TEXT NOT NULL CHECK (owner_type IN ('whitebox_finding','whitebox_demo','blackbox_case','graybox_case')),
				  owner_id     TEXT NOT NULL,
				  round_no     INTEGER NOT NULL,
				  fix_type     TEXT CHECK (fix_type IS NULL OR fix_type IN ('lib','用例','无需修复','未修复')),
				  fix_plan     TEXT,
				  fix_result   TEXT,
				  issue_url    TEXT,
				  pr_url       TEXT,
				  status       TEXT NOT NULL DEFAULT '待测试复核' CHECK (status IN ('待测试复核','修复成功','修复失败')),
				  review_note  TEXT,
				  reviewed_by  TEXT,
				  reviewed_at  INTEGER,
				  created_by   TEXT,
				  created_at   INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at   INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at   INTEGER
				)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS uq_rounds_owner_no ON fix_rounds(owner_type, owner_id, round_no) WHERE deleted_at IS NULL`,
				`CREATE INDEX IF NOT EXISTS ix_rounds_owner ON fix_rounds(owner_type, owner_id) WHERE deleted_at IS NULL`,
				`CREATE TRIGGER IF NOT EXISTS trg_fix_rounds_updated AFTER UPDATE ON fix_rounds
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE fix_rounds SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		ID: "0029_attachments",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS attachments (
				  id            TEXT PRIMARY KEY,
				  owner_type    TEXT NOT NULL CHECK (owner_type IN ('whitebox_finding','whitebox_demo','blackbox_case','graybox_case','fix_round')),
				  owner_id      TEXT NOT NULL,
				  filename      TEXT NOT NULL,
				  original_name TEXT NOT NULL,
				  content_type  TEXT,
				  size          INTEGER NOT NULL DEFAULT 0,
				  created_by    TEXT,
				  created_at    INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at    INTEGER
				)`,
				`CREATE INDEX IF NOT EXISTS ix_attachments_owner ON attachments(owner_type, owner_id) WHERE deleted_at IS NULL`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 临时密码「建议改密」标记：登录后顶部提示条（非强制，区别于 must_change_pw 的首登拦截），改密成功自动清。
		ID: "0030_suggest_change_pw",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE users ADD COLUMN suggest_change_pw INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			return nil
		},
	},
	{
		// 库评审人（2026-10-17）：PR/修复评审责任人，admin 指派/批量委派。
		ID: "0031_library_reviewer",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE libraries ADD COLUMN reviewer TEXT`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			return nil
		},
	},
	{
		// AI 同修复并组判定缓存（2026-10-20）：同一对组双方 updated_at 未变时沿用上轮结论，
		// 不再每轮同步重复调 AI；判否也落缓存（verdict=0）。表结构同 schema.sql 末尾（IF NOT EXISTS 幂等）。
		ID: "0032_ai_merge_verdicts",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS ai_merge_verdicts (
				id         TEXT PRIMARY KEY,
				group_a    TEXT NOT NULL,
				group_b    TEXT NOT NULL,
				pair_state TEXT NOT NULL,
				verdict    INTEGER NOT NULL,
				reason     TEXT,
				judged_at  INTEGER NOT NULL DEFAULT (strftime('%s','now'))
			)`); err != nil {
				return err
			}
			_, err := d.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS uq_ai_merge_verdicts ON ai_merge_verdicts(group_a, group_b)`)
			return err
		},
	},
	{
		// 待办中心（2026-10-27，todo/20261027-todo-center.md）：状态驱动待办，定时物化、完成自动消除。
		// 表结构同 schema.sql 末尾（IF NOT EXISTS 幂等）。
		ID: "0033_todo_items",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS todo_items (
				id            TEXT PRIMARY KEY,
				dedup_key     TEXT NOT NULL,
				type          TEXT NOT NULL,
				username      TEXT NOT NULL,
				library_id    TEXT,
				batch_id      TEXT,
				object_type   TEXT NOT NULL,
				object_id     TEXT NOT NULL,
				title         TEXT NOT NULL,
				link          TEXT NOT NULL,
				first_seen_at INTEGER NOT NULL,
				last_seen_at  INTEGER NOT NULL,
				status        TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','resolved','dismissed')),
				resolved_at   INTEGER,
				resolve_kind  TEXT,
				created_at    INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				updated_at    INTEGER NOT NULL DEFAULT (strftime('%s','now'))
			)`); err != nil {
				return err
			}
			if _, err := d.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS uq_todo_dedup ON todo_items(dedup_key) WHERE status='open'`); err != nil {
				return err
			}
			if _, err := d.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS ix_todo_user ON todo_items(username,status,first_seen_at)`); err != nil {
				return err
			}
			if _, err := d.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS ix_todo_lib ON todo_items(library_id,status)`); err != nil {
				return err
			}
			_, err := d.ExecContext(ctx, `CREATE TRIGGER IF NOT EXISTS trg_todo_items_updated AFTER UPDATE ON todo_items
				FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				BEGIN UPDATE todo_items SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`)
			return err
		},
	},
	{
		// 项目验收（2026-11-04，todo/20261104-acceptance.md）：library_acceptances（库验收状态 1:1）
		// + acceptance_issues（验收问题）+ libraries.default_batch_id（默认验收批次，库与批次页人工确认）。
		// 表结构同 schema.sql 末尾（IF NOT EXISTS 幂等）；ALTER 容错 duplicate column（新库 schema 已含）。
		ID: "0034_acceptance",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE libraries ADD COLUMN default_batch_id TEXT`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS library_acceptances (
				  id          TEXT PRIMARY KEY,
				  library_id  TEXT NOT NULL UNIQUE REFERENCES libraries(id),
				  status      TEXT NOT NULL DEFAULT '未验收' CHECK (status IN ('未验收','通过','不通过')),
				  accepted_by TEXT NOT NULL DEFAULT '',
				  accepted_at INTEGER,
				  created_by  TEXT NOT NULL DEFAULT '',
				  updated_by  TEXT NOT NULL DEFAULT '',
				  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at  INTEGER
				)`,
				`CREATE TRIGGER IF NOT EXISTS trg_library_acceptances_updated AFTER UPDATE ON library_acceptances
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE library_acceptances SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
				`CREATE TABLE IF NOT EXISTS acceptance_issues (
				  id          TEXT PRIMARY KEY,
				  library_id  TEXT NOT NULL REFERENCES libraries(id),
				  description TEXT NOT NULL,
				  closed      INTEGER NOT NULL DEFAULT 0,
				  created_by  TEXT NOT NULL DEFAULT '',
				  updated_by  TEXT NOT NULL DEFAULT '',
				  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at  INTEGER
				)`,
				`CREATE INDEX IF NOT EXISTS ix_acc_issues_lib ON acceptance_issues(library_id) WHERE deleted_at IS NULL`,
				`CREATE TRIGGER IF NOT EXISTS trg_acceptance_issues_updated AFTER UPDATE ON acceptance_issues
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE acceptance_issues SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 验收问题分类（2026-11-05）：issue_type（交付件问题/用例问题，严格枚举）+ 用例问题专用字段
		// branch/demo/case_no（自由文本，枚举仅为前端下拉候选）。存量问题回填默认「交付件问题」。
		// ALTER 容错 duplicate column（新库 schema 已含）。
		ID: "0035_acc_issue_type",
		Up: func(ctx context.Context, d *sql.DB) error {
			for _, q := range []string{
				`ALTER TABLE acceptance_issues ADD COLUMN issue_type TEXT NOT NULL DEFAULT '交付件问题'`,
				`ALTER TABLE acceptance_issues ADD COLUMN branch TEXT NOT NULL DEFAULT ''`,
				`ALTER TABLE acceptance_issues ADD COLUMN demo TEXT NOT NULL DEFAULT ''`,
				`ALTER TABLE acceptance_issues ADD COLUMN case_no TEXT NOT NULL DEFAULT ''`,
			} {
				if _, err := d.ExecContext(ctx, q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
					return err
				}
			}
			return nil
		},
	},
	{
		// 测试验收人指派（2026-11-05，参考工作台批量指派责任人）：library_acceptances.assignee。
		// 指派独立于验收动作：未验收库可预指派，置通过记 accepted_by 不动 assignee，打回后指派仍在。
		// ALTER 容错 duplicate column（新库 schema 已含）。
		ID: "0036_acc_assignee",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE library_acceptances ADD COLUMN assignee TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			return nil
		},
	},
	{
		// 验收反馈与复核（2026-11-06）：库/验收问题主题 + 只追加消息；结构同 schema.sql 末尾。
		ID: "0037_feedback_review",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS feedback_threads (
				  id TEXT PRIMARY KEY,
				  library_id TEXT NOT NULL REFERENCES libraries(id),
				  acceptance_issue_id TEXT NOT NULL DEFAULT '',
				  status TEXT NOT NULL DEFAULT '待复核' CHECK (status IN ('待复核','待供应商反馈','已复核')),
				  assignee TEXT NOT NULL DEFAULT '',
				  created_by TEXT NOT NULL DEFAULT '',
				  reviewed_by TEXT NOT NULL DEFAULT '',
				  reviewed_at INTEGER,
				  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at INTEGER
				)`,
				`CREATE INDEX IF NOT EXISTS ix_feedback_threads_lib ON feedback_threads(library_id,updated_at) WHERE deleted_at IS NULL`,
				`CREATE INDEX IF NOT EXISTS ix_feedback_threads_issue ON feedback_threads(acceptance_issue_id) WHERE deleted_at IS NULL`,
				`CREATE TRIGGER IF NOT EXISTS trg_feedback_threads_updated AFTER UPDATE ON feedback_threads
				  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
				  BEGIN UPDATE feedback_threads SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
				`CREATE TABLE IF NOT EXISTS feedback_messages (
				  id TEXT PRIMARY KEY,
				  thread_id TEXT NOT NULL REFERENCES feedback_threads(id),
				  body TEXT NOT NULL,
				  author TEXT NOT NULL DEFAULT '',
				  author_role TEXT NOT NULL DEFAULT '',
				  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at INTEGER
				)`,
				`CREATE INDEX IF NOT EXISTS ix_feedback_messages_thread ON feedback_messages(thread_id,created_at) WHERE deleted_at IS NULL`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			// attachments 既有 CHECK 不含 feedback_message：老库保留数据重建；新库 schema 已含则跳过。
			var createSQL string
			if err := d.QueryRowContext(ctx, `SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='table' AND name='attachments'`).Scan(&createSQL); err != nil {
				return err
			}
			if strings.Contains(createSQL, "feedback_message") {
				return nil
			}
			tx, err := d.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			rebuild := []string{
				`ALTER TABLE attachments RENAME TO attachments_legacy_0037`,
				`CREATE TABLE attachments (
				  id TEXT PRIMARY KEY,
				  owner_type TEXT NOT NULL CHECK (owner_type IN ('whitebox_finding','whitebox_demo','blackbox_case','graybox_case','fix_round','feedback_message')),
				  owner_id TEXT NOT NULL,
				  filename TEXT NOT NULL,
				  original_name TEXT NOT NULL,
				  content_type TEXT,
				  size INTEGER NOT NULL DEFAULT 0,
				  created_by TEXT,
				  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
				  deleted_at INTEGER
				)`,
				`INSERT INTO attachments SELECT * FROM attachments_legacy_0037`,
				`DROP TABLE attachments_legacy_0037`,
				`CREATE INDEX IF NOT EXISTS ix_attachments_owner ON attachments(owner_type, owner_id) WHERE deleted_at IS NULL`,
			}
			for _, q := range rebuild {
				if _, err := tx.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return tx.Commit()
		},
	},
	{
		// 图片附件异步导出（2026-11-09）：Excel 不再嵌图，ZIP 任务持久化。
		ID: "0038_export_tasks",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS export_tasks (
					  id TEXT PRIMARY KEY,
					  kind TEXT NOT NULL DEFAULT 'attachment_zip' CHECK (kind='attachment_zip'),
					  status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','expired','canceled')),
					  source_type TEXT NOT NULL CHECK (source_type IN ('batch','blackbox','demo','graybox')),
					  name TEXT NOT NULL DEFAULT '',
					  filter_json TEXT NOT NULL,
					  scope_json TEXT NOT NULL,
					  requested_by TEXT NOT NULL,
					  total_files INTEGER NOT NULL DEFAULT 0,
					  total_bytes INTEGER NOT NULL DEFAULT 0,
					  processed_files INTEGER NOT NULL DEFAULT 0,
					  file_path TEXT,
					  file_name TEXT,
					  file_size INTEGER NOT NULL DEFAULT 0,
					  error TEXT,
					  result_json TEXT,
					  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
					  started_at INTEGER,
					  finished_at INTEGER,
					  expires_at INTEGER,
					  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
					  deleted_at INTEGER
					)`,
				`CREATE INDEX IF NOT EXISTS ix_export_tasks_user ON export_tasks(requested_by,deleted_at,created_at)`,
				`CREATE INDEX IF NOT EXISTS ix_export_tasks_status ON export_tasks(status,created_at)`,
				`CREATE TRIGGER IF NOT EXISTS trg_export_tasks_updated AFTER UPDATE ON export_tasks
					  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
					  BEGIN UPDATE export_tasks SET updated_at = strftime('%s','now') WHERE id = NEW.id; END`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 附件包首次下载后清除导航提醒，任务和文件仍保留至过期（2026-11-09）。
		ID: "0039_export_task_downloaded",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE export_tasks ADD COLUMN downloaded_at INTEGER`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			// 0039 上线前的成功任务均按历史已读处理，避免部署后全部旧附件包集体亮提醒。
			_, err := d.ExecContext(ctx, `UPDATE export_tasks SET downloaded_at=finished_at
				WHERE status='succeeded' AND downloaded_at IS NULL`)
			return err
		},
	},
	{
		// 导出任务支持含图片 Excel，历史任务默认 zip（2026-11-09）。
		ID: "0040_export_task_output_type",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE export_tasks ADD COLUMN output_type TEXT NOT NULL DEFAULT 'zip' CHECK (output_type IN ('zip','xlsx'))`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			return nil
		},
	},
	{
		// 验收问题支持非问题判定；存量默认是问题，人员/时间继续复用 updated_by/at。
		ID: "0041_acceptance_issue_verdict",
		Up: func(ctx context.Context, d *sql.DB) error {
			if _, err := d.ExecContext(ctx, `ALTER TABLE acceptance_issues ADD COLUMN verdict TEXT NOT NULL DEFAULT '是问题' CHECK (verdict IN ('是问题','非问题'))`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			if _, err := d.ExecContext(ctx, `ALTER TABLE acceptance_issues ADD COLUMN verdict_note TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
				return err
			}
			return nil
		},
	},
	{
		// 产物 upsert 软删复活查询不带 deleted_at 过滤（要捞已删行复活），原部分唯一索引
		// (WHERE deleted_at IS NULL) 无法命中导致每行全表扫描+临时排序、写锁超时。补非部分普通索引
		// （普通而非唯一，兼容存量历史软删重复行；活行唯一性仍由原部分唯一索引保证）。
		ID: "0042_ingest_lookup_indexes",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE INDEX IF NOT EXISTS idx_wb_findings_lookup ON whitebox_findings(batch_id, finding_key)`,
				`CREATE INDEX IF NOT EXISTS idx_wb_demos_lookup ON whitebox_demos(batch_id, case_key)`,
				`CREATE INDEX IF NOT EXISTS idx_bb_cases_lookup ON blackbox_cases(batch_id, case_key)`,
				`CREATE INDEX IF NOT EXISTS idx_gb_cases_lookup ON graybox_cases(batch_id, case_key)`,
				`CREATE INDEX IF NOT EXISTS idx_ts_cases_lookup ON test_suite_cases(suite_id, case_key)`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 工作台进度/项目验收/概览统计聚合原走非覆盖索引逐行回表查 deleted_at 及大 TEXT 列（1.66GB 库单表 COUNT 110ms），
		// 或每批 12 个相关子查询。补 (batch_id, deleted_at, 聚合列...) 覆盖索引，使按 batch_id 单遍 GROUP BY 全走索引内扫描免回表。
		ID: "0043_stats_covering_indexes",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE INDEX IF NOT EXISTS idx_wf_stats_cov ON whitebox_findings(batch_id, deleted_at, dev_confirmed_at, test_confirmed_at, dev_verdict)`,
				`CREATE INDEX IF NOT EXISTS idx_wd_stats_cov ON whitebox_demos(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at)`,
				`CREATE INDEX IF NOT EXISTS idx_bb_stats_cov ON blackbox_cases(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at)`,
				`CREATE INDEX IF NOT EXISTS idx_gb_stats_cov ON graybox_cases(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at)`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 全接口读优化收敛 + 待办已消除留痕清理索引：扩展 0043 四覆盖索引以同时供漏斗/成员统计走索引内扫描（配合代码 INDEXED BY 固定覆盖计划），
		// 并补 fix_links 链加载、问题列表 rowid 分页排序、PR 列表排序与 resolved 待办 7 天保留清理的部分索引。先 DROP 同名旧定义再重建保证幂等收敛。
		ID: "0044_all_read_covering",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`DROP INDEX IF EXISTS idx_wf_stats_cov`,
				`DROP INDEX IF EXISTS idx_wd_stats_cov`,
				`DROP INDEX IF EXISTS idx_bb_stats_cov`,
				`DROP INDEX IF EXISTS idx_gb_stats_cov`,
				`CREATE INDEX IF NOT EXISTS idx_wf_stats_cov ON whitebox_findings(batch_id, deleted_at, dev_confirmed_at, test_confirmed_at, dev_verdict, id, finding_key, dev_confirmed_by, test_confirmed_by, needs_review)`,
				`CREATE INDEX IF NOT EXISTS idx_wd_stats_cov ON whitebox_demos(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at, compile_status, dev_by, test_by)`,
				`CREATE INDEX IF NOT EXISTS idx_bb_stats_cov ON blackbox_cases(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at, demo_compile_status, dev_by, test_by)`,
				`CREATE INDEX IF NOT EXISTS idx_gb_stats_cov ON graybox_cases(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at, dev_by, test_by)`,
				`CREATE INDEX IF NOT EXISTS idx_fl_chain_cov ON fix_links(target_type, source, owner_type, owner_id, target_id)`,
				`CREATE INDEX IF NOT EXISTS idx_wf_list_sort ON whitebox_findings(deleted_at, updated_at DESC, finding_key)`,
				`CREATE INDEX IF NOT EXISTS idx_pr_sort ON upstream_prs(deleted_at, created_at)`,
				`CREATE INDEX IF NOT EXISTS idx_todo_resolved_at ON todo_items(resolved_at) WHERE status='resolved'`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		// 登录会话持久化表：解决重启后内存会话清空导致全员掉线的问题（会话只存 SHA-256 哈希）。
		// 表结构同 schema.sql 末尾（IF NOT EXISTS 幂等；schema.sql 启动先执行，此迁移负责台账登记）。
		ID: "0045_auth_sessions",
		Up: func(ctx context.Context, d *sql.DB) error {
			stmts := []string{
				`CREATE TABLE IF NOT EXISTS auth_sessions (
					token_hash TEXT PRIMARY KEY,
					username   TEXT NOT NULL,
					expires_at INTEGER NOT NULL,
					created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
				)`,
				`CREATE INDEX IF NOT EXISTS ix_auth_sessions_expires ON auth_sessions(expires_at)`,
			}
			for _, q := range stmts {
				if _, err := d.ExecContext(ctx, q); err != nil {
					return err
				}
			}
			return nil
		},
	},
}

// runMigrations 按 schema_migrations 台账幂等重放未应用的迁移；迁移前对当前库做 VACUUM INTO 快照。
func runMigrations(ctx context.Context, d *sql.DB, backupDir string) error {
	if _, err := d.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations(id TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("建迁移台账失败: %w", err)
	}
	applied := map[string]bool{}
	rows, err := d.QueryContext(ctx, `SELECT id FROM schema_migrations`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		applied[id] = true
	}
	rows.Close()

	for _, m := range migrations {
		if applied[m.ID] {
			continue
		}
		// 快照失败仅告警不阻断（磁盘满/属主错时不能因备份失败让服务起不来）
		if err := preMigrateSnapshot(ctx, d, backupDir, m.ID); err != nil {
			slog.Error("迁移前快照失败，继续应用迁移", "id", m.ID, "err", err.Error())
		}
		if err := m.Up(ctx, d); err != nil {
			return fmt.Errorf("迁移 %s 失败: %w", m.ID, err)
		}
		// Up 与登记非同一事务：Up 幂等保证崩溃重跑安全。
		if _, err := d.ExecContext(ctx, `INSERT INTO schema_migrations(id, applied_at) VALUES(?,?)`, m.ID, time.Now().Unix()); err != nil {
			return fmt.Errorf("登记迁移 %s 失败: %w", m.ID, err)
		}
		slog.Info("应用迁移", "id", m.ID)
	}
	return nil
}

// preMigrateSnapshot 迁移前快照（VACUUM INTO），失败仅告警不阻断（目录为空时跳过）。
func preMigrateSnapshot(ctx context.Context, d *sql.DB, dir, id string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	p := filepath.Join(dir, fmt.Sprintf("premigrate-%s-%s.db", id, time.Now().Format("20060102-150405")))
	if _, err := d.ExecContext(ctx, `VACUUM INTO ?`, p); err != nil {
		return fmt.Errorf("VACUUM INTO %s 失败: %w", p, err)
	}
	return nil
}
