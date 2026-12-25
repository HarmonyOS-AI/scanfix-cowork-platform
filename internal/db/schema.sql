-- scanfix 数据库权威 DDL（全新库直接建成最新结构；存量库变更走 migrations.go 追加迁移）。
-- 约定：主键 TEXT UUID(v4)；时间列 Unix 秒；软删 deleted_at；唯一性用部分唯一索引；
-- updated_at 由触发器维护（守卫防递归）。

-- 库（原始仓 A + 备份私仓 B）
CREATE TABLE IF NOT EXISTS libraries (
  id                TEXT PRIMARY KEY,
  name              TEXT NOT NULL,
  private_repo_url  TEXT NOT NULL,           -- 备份仓 B（example-scan 组织私仓）
  upstream_repo_url TEXT NOT NULL,           -- 原始仓 A
  project_type      TEXT CHECK (project_type IN ('flutter','rn','sdk')),
  tags              TEXT,                   -- 库标签（逗号分隔，pill 展示/筛选）
  dev_owner         TEXT,
  test_owner        TEXT,
  reviewer          TEXT,                   -- 评审人（PR/修复评审责任人；admin 指派，批量委派走 assign-owners）
  pkg               TEXT,                   -- 多包仓子库包名（samples 型：master_<包>_<日期> 分支每包一库）
  vendor_id         TEXT REFERENCES vendors(id), -- 归属供应商（权限 G2；NULL=未分配我方直管，一库一家）
  created_by        TEXT,
  created_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  auto_registered    INTEGER NOT NULL DEFAULT 0, -- 1=自动发现待人工确认（编辑保存即确认）
  default_batch_id   TEXT,                   -- 默认验收批次（库与批次页人工确认；项目验收页展示用）
  updated_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at        INTEGER
);
-- 注：libraries 唯一索引不在此建（老库 schema 先于迁移执行，pkg 列不存在会炸；
-- 且多包子库同仓 URL 并存后单列唯一索引已不成立）。由迁移 0017 建 uq_libraries_repo_pkg。
-- 同理 vendor_id 的索引由迁移 0027 建（老库列还不存在）。

-- 扫描批次（= 库 × 私仓扫描分支；框架版本/批次日期由 admin 登记时人工标注，不做分支名解析）
CREATE TABLE IF NOT EXISTS scan_batches (
  id                TEXT PRIMARY KEY,
  library_id        TEXT NOT NULL REFERENCES libraries(id),
  branch_name       TEXT NOT NULL,
  framework_version TEXT,                    -- 如 0.72 / 0.77 / 0.82
  batch_date        TEXT,                    -- 如 0824
  base_branch       TEXT,                    -- 对应原仓 A 的基础分支（可选）
  product_path      TEXT,                    -- 产物根前缀（多包仓的包目录，如 packages/share_plus；空=仓根）
  pushed_by         TEXT,                    -- 批次推送人（=产物基线 commit 作者，同步时自动回填空值，可人工改）
  head_sha          TEXT,
  baseline_sha      TEXT,                    -- 产物基线：.ohos-scan 最后一次变更的 commit
  last_commit_at    INTEGER,
  last_synced_at    INTEGER,
  sync_status       TEXT CHECK (sync_status IS NULL OR sync_status IN ('pending','syncing','ok','failed')),
  sync_error        TEXT,
  created_by        TEXT,
  created_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  auto_registered   INTEGER NOT NULL DEFAULT 0, -- 1=自动发现待人工确认（编辑保存即确认）
  updated_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at        INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_batches_branch ON scan_batches(library_id, branch_name) WHERE deleted_at IS NULL;

-- 白盒问题（解析自 review 优先、crash/malfunction 兜底）
CREATE TABLE IF NOT EXISTS whitebox_findings (
  id                 TEXT PRIMARY KEY,
  batch_id           TEXT NOT NULL REFERENCES scan_batches(id),
  finding_key        TEXT NOT NULL,          -- 如 C03-M01-P01-005
  title              TEXT NOT NULL,
  problem_type       TEXT CHECK (problem_type IN ('crash','malfunction','case_found')),
  checklist_category TEXT,
  file               TEXT,
  line               INTEGER,
  symbol             TEXT,
  description        TEXT,
  raw                TEXT,                   -- Finding JSON 快照
  needs_review       INTEGER NOT NULL DEFAULT 0,  -- 产物更新但人工确认已存在时置 1
  -- 开发确认列
  dev_verdict        TEXT CHECK (dev_verdict IS NULL OR dev_verdict IN ('是问题','非问题','待确认')),
  dev_problem_type   TEXT,
  dev_severity       TEXT,
  dev_note           TEXT,
  dev_root_cause     TEXT,                   -- 根因分析（对齐姊妹工程问题字段）
  dev_ref_links      TEXT,                   -- 相关资料（链接，每行一条）
  dev_ptype_analysis TEXT,                   -- 问题类型分析
  dev_impact_analysis TEXT,                  -- 问题影响分析
  dev_priority_analysis TEXT,                -- 修复优先级分析
  dev_fix_plan       TEXT,                   -- 修复方案
  dev_confirmed_by   TEXT,
  dev_confirmed_at   INTEGER,
  -- 测试确认列
  test_verdict       TEXT CHECK (test_verdict IS NULL OR test_verdict IN ('是问题','非问题','待确认')),
  test_note          TEXT,
  test_confirmed_by  TEXT,
  test_confirmed_at  INTEGER,
  created_at         INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at         INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at         INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_wb_findings ON whitebox_findings(batch_id, finding_key) WHERE deleted_at IS NULL;
-- upsert 软删复活查询不带 deleted_at 条件，需非部分索引命中（否则全表扫描）
CREATE INDEX IF NOT EXISTS idx_wb_findings_lookup ON whitebox_findings(batch_id, finding_key);
-- 统计/漏斗/成员产出聚合覆盖索引（含 deleted_at 与所有聚合/筛选列，配合 INDEXED BY 保证免回表）
CREATE INDEX IF NOT EXISTS idx_wf_stats_cov ON whitebox_findings(batch_id, deleted_at, dev_confirmed_at, test_confirmed_at, dev_verdict, id, finding_key, dev_confirmed_by, test_confirmed_by, needs_review);
CREATE INDEX IF NOT EXISTS idx_wf_list_sort ON whitebox_findings(deleted_at, updated_at DESC, finding_key);

-- 白盒 Bug Demo（BUG-DEMO-{key}）
CREATE TABLE IF NOT EXISTS whitebox_demos (
  id             TEXT PRIMARY KEY,
  batch_id       TEXT NOT NULL REFERENCES scan_batches(id),
  case_key       TEXT NOT NULL,              -- 如 BUG-DEMO-0001
  finding_id     TEXT REFERENCES whitebox_findings(id),  -- 产物直关联的 Finding（保留，独立于人工关联表）
  title          TEXT,
  compile_status TEXT,                       -- success/failed
  hap_path       TEXT,
  raw            TEXT,
  -- 注：人工 related/derived_finding_id 两列已于迁移 0023 删除，改由 case_issue_links 表表达
  dev_result     TEXT CHECK (dev_result IS NULL OR dev_result IN ('通过','不通过','待测试')),
  dev_note       TEXT,
  dev_ptype           TEXT,                -- 开发确认：问题类型（对齐白盒问题确认字段）
  dev_severity        TEXT,                -- 开发确认：问题等级
  dev_root_cause      TEXT,                -- 开发确认：根因分析
  dev_ref_links       TEXT,                -- 开发确认：相关资料
  dev_ptype_analysis  TEXT,                -- 开发确认：问题类型分析
  dev_impact_analysis TEXT,                -- 开发确认：问题影响分析
  dev_priority_analysis TEXT,              -- 开发确认：修复优先级分析
  dev_fix_plan        TEXT,                -- 开发确认：修复方案
  dev_confirm_type    TEXT,                -- 开发确认类型：库问题/用例问题/非问题（NULL=待确认；迁移 0023，M11）
  dev_by         TEXT,
  dev_at         INTEGER,
  test_result    TEXT CHECK (test_result IS NULL OR test_result IN ('通过','不通过','待测试')),
  test_note      TEXT,
  test_by        TEXT,
  test_at        INTEGER,
  created_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at     INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_wb_demos ON whitebox_demos(batch_id, case_key) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_wb_demos_lookup ON whitebox_demos(batch_id, case_key);
CREATE INDEX IF NOT EXISTS idx_wd_stats_cov ON whitebox_demos(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at, compile_status, dev_by, test_by);

-- 白盒复核台账（review-ledger.json：每条原始 Finding 的复核处置决策，纯产物无人工列）
CREATE TABLE IF NOT EXISTS whitebox_review_ledger (
  id              TEXT PRIMARY KEY,
  batch_id        TEXT NOT NULL REFERENCES scan_batches(id),
  finding_ref     TEXT NOT NULL,           -- 原始 Finding 引用，如 crash:C03-DEDUP-001
  source_scanner  TEXT,                    -- crash/malfunction/history-patterns/library-check
  original_id     TEXT,                    -- 原始 Finding id
  original_title  TEXT,
  original_symptom TEXT,
  decision        TEXT,                    -- retain/drop
  disposition     TEXT,                    -- 外部输入处置：covered/out_of_scope（decision_stage=external-input 时）
  problem_type    TEXT,
  decision_reason TEXT,
  caller_impact   TEXT,                    -- JSON {status,caller,symptom}
  trigger_paths   TEXT,                    -- JSON [{path_id,status,summary,route[],result}]
  dedup_text      TEXT,                    -- 直接去重：duplicate → target · reason
  created_at      INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at      INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at      INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_wb_ledger ON whitebox_review_ledger(batch_id, finding_ref) WHERE deleted_at IS NULL;

-- 批次报告（.ohos-scan/ 下的 md 报告原文，纯产物）
CREATE TABLE IF NOT EXISTS batch_reports (
  id         TEXT PRIMARY KEY,
  batch_id   TEXT NOT NULL REFERENCES scan_batches(id),
  kind       TEXT NOT NULL,              -- test_analysis/case_review/demo_gen/graybox
  title      TEXT NOT NULL,              -- 展示名（黑盒分析报告 等）
  content    TEXT NOT NULL,              -- markdown 全文
  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_batch_reports ON batch_reports(batch_id, kind) WHERE deleted_at IS NULL;

-- 黑盒用例（F-01-01）
CREATE TABLE IF NOT EXISTS blackbox_cases (
  id                  TEXT PRIMARY KEY,
  batch_id            TEXT NOT NULL REFERENCES scan_batches(id),
  case_key            TEXT NOT NULL,
  module_code         TEXT,                  -- F-01
  module_name         TEXT,
  title               TEXT NOT NULL,
  level               TEXT,                  -- L0/L1
  assertion_strength  TEXT,
  test_steps          TEXT,                  -- JSON
  expected_result     TEXT,
  demo_compile_status TEXT,
  raw                 TEXT,
  -- 注：人工 related/derived_finding_id 两列已于迁移 0023 删除，改由 case_issue_links 表表达
  dev_result          TEXT CHECK (dev_result IS NULL OR dev_result IN ('通过','不通过','待测试')),
  dev_note            TEXT,
  dev_ptype           TEXT,                -- 开发确认：问题类型（对齐白盒问题确认字段）
  dev_severity        TEXT,                -- 开发确认：问题等级
  dev_root_cause      TEXT,                -- 开发确认：根因分析
  dev_ref_links       TEXT,                -- 开发确认：相关资料
  dev_ptype_analysis  TEXT,                -- 开发确认：问题类型分析
  dev_impact_analysis TEXT,                -- 开发确认：问题影响分析
  dev_priority_analysis TEXT,              -- 开发确认：修复优先级分析
  dev_fix_plan        TEXT,                -- 开发确认：修复方案
  dev_confirm_type    TEXT,                -- 开发确认类型：库问题/用例问题/非问题（NULL=待确认；迁移 0023，M11）
  dev_by              TEXT,
  dev_at              INTEGER,
  test_result         TEXT CHECK (test_result IS NULL OR test_result IN ('通过','不通过','待测试')),
  test_note           TEXT,
  test_by             TEXT,
  test_at             INTEGER,
  created_at          INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at          INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at          INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_bb_cases ON blackbox_cases(batch_id, case_key) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_bb_cases_lookup ON blackbox_cases(batch_id, case_key);
CREATE INDEX IF NOT EXISTS idx_bb_stats_cov ON blackbox_cases(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at, demo_compile_status, dev_by, test_by);

-- 灰盒用例（GB-C01-001）
CREATE TABLE IF NOT EXISTS graybox_cases (
  id          TEXT PRIMARY KEY,
  batch_id    TEXT NOT NULL REFERENCES scan_batches(id),
  case_key    TEXT NOT NULL,
  class_code  TEXT,                          -- C01
  title       TEXT,
  raw         TEXT,
  -- 注：人工 related/derived_finding_id 两列已于迁移 0023 删除，改由 case_issue_links 表表达
  dev_result  TEXT CHECK (dev_result IS NULL OR dev_result IN ('通过','不通过','待测试')),
  dev_note    TEXT,
  dev_ptype           TEXT,                -- 开发确认：问题类型（对齐白盒问题确认字段）
  dev_severity        TEXT,                -- 开发确认：问题等级
  dev_root_cause      TEXT,                -- 开发确认：根因分析
  dev_ref_links       TEXT,                -- 开发确认：相关资料
  dev_ptype_analysis  TEXT,                -- 开发确认：问题类型分析
  dev_impact_analysis TEXT,                -- 开发确认：问题影响分析
  dev_priority_analysis TEXT,              -- 开发确认：修复优先级分析
  dev_fix_plan        TEXT,                -- 开发确认：修复方案
  dev_confirm_type    TEXT,                -- 开发确认类型：库问题/用例问题/非问题（NULL=待确认；迁移 0023，M11）
  dev_by      TEXT,
  dev_at      INTEGER,
  test_result TEXT CHECK (test_result IS NULL OR test_result IN ('通过','不通过','待测试')),
  test_note   TEXT,
  test_by     TEXT,
  test_at     INTEGER,
  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at  INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_gb_cases ON graybox_cases(batch_id, case_key) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_gb_cases_lookup ON graybox_cases(batch_id, case_key);
CREATE INDEX IF NOT EXISTS idx_gb_stats_cov ON graybox_cases(batch_id, deleted_at, test_result, dev_result, dev_confirm_type, dev_at, test_at, dev_by, test_by);

-- 用例↔问题 M:N 关联（迁移 0023，todo/20260924.md M8）：转出=role source；关联既有问题=role related。
-- 对称 M:N（迁移 0025）：转出/关联只是来源标记、基数一致——允许一转多、source+related 共存；
-- 仅防呆「同用例+同问题+同角色不重复」（写路径校验）；最小关联原则靠前端软提示引导，不做硬限制。
-- 有意不设 deleted_at：links 是纯关联记录，批次级联删除时随用例直接 DELETE（见 store.cascadeDeleteBatches）。
CREATE TABLE IF NOT EXISTS case_issue_links (
  id         TEXT PRIMARY KEY,
  case_type  TEXT NOT NULL CHECK (case_type IN ('demo','blackbox','graybox')),
  case_id    TEXT NOT NULL,
  finding_id TEXT NOT NULL REFERENCES whitebox_findings(id),
  role       TEXT NOT NULL CHECK (role IN ('source','related')),
  created_by TEXT,
  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);
CREATE INDEX IF NOT EXISTS ix_case_links_case ON case_issue_links(case_type, case_id);
CREATE INDEX IF NOT EXISTS ix_case_links_finding ON case_issue_links(finding_id);

-- 修复组（跨批次/跨版本 commit 自动聚合）
CREATE TABLE IF NOT EXISTS fix_groups (
  id                 TEXT PRIMARY KEY,
  library_id         TEXT NOT NULL REFERENCES libraries(id),
  title              TEXT NOT NULL,
  status             TEXT CHECK (status IN ('待确认','修复中','修复完成')),
  source             TEXT NOT NULL DEFAULT 'commit' CHECK (source IN ('commit','pr')), -- commit=扫 B 仓 pr=目标仓 PR 驱动
  pr_url             TEXT,
  pr_number          INTEGER,
  pr_base_branch     TEXT,
  pr_commit_count    INTEGER NOT NULL DEFAULT 0,
  dev_confirmed_by   TEXT,
  dev_confirmed_at   INTEGER,
  ai_precheck_status TEXT CHECK (ai_precheck_status IS NULL OR ai_precheck_status IN ('pending','done','failed')),
  ai_precheck_result TEXT,                   -- JSON
  ai_precheck_at     INTEGER,
  created_at         INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at         INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at         INTEGER
);
CREATE INDEX IF NOT EXISTS ix_fix_groups_lib ON fix_groups(library_id) WHERE deleted_at IS NULL;
-- 注：uq_fix_groups_pr 唯一索引不在此建（老库启动时 schema 先于迁移执行，列还不存在会炸）；
-- 由迁移 0005 在建列后创建（IF NOT EXISTS，新库同样覆盖到）。

-- 修复 commit（批次分支上产物基线之后的新提交，排除 VOD-SCAN chore）
CREATE TABLE IF NOT EXISTS fix_commits (
  id             TEXT PRIMARY KEY,
  fix_group_id   TEXT NOT NULL REFERENCES fix_groups(id),
  batch_id       TEXT NOT NULL REFERENCES scan_batches(id),
  sha            TEXT NOT NULL,
  author_name    TEXT,
  author_email   TEXT,
  message        TEXT,
  committed_at   INTEGER,
  files_changed  TEXT,                       -- JSON 数组
  diff_stat      TEXT,
  created_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at     INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_fix_commits ON fix_commits(batch_id, sha) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS ix_fix_commits_group ON fix_commits(fix_group_id) WHERE deleted_at IS NULL;

-- 关联（修复组/commit ↔ 四类条目）
CREATE TABLE IF NOT EXISTS fix_links (
  id          TEXT PRIMARY KEY,
  owner_type  TEXT NOT NULL CHECK (owner_type IN ('group','commit')),
  owner_id    TEXT NOT NULL,
  target_type TEXT NOT NULL CHECK (target_type IN ('whitebox_finding','whitebox_demo','blackbox_case','graybox_case')),
  target_id   TEXT NOT NULL,
  source      TEXT CHECK (source IN ('ai','dev')),
  confidence  REAL,
  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);
CREATE INDEX IF NOT EXISTS ix_fix_links_owner ON fix_links(owner_type, owner_id);
CREATE INDEX IF NOT EXISTS ix_fix_links_target ON fix_links(target_type, target_id);
CREATE INDEX IF NOT EXISTS idx_fl_chain_cov ON fix_links(target_type, source, owner_type, owner_id, target_id);

-- 验证测试集（解析自分支 fix_verify/test-cases.json）
CREATE TABLE IF NOT EXISTS test_suites (
  id         TEXT PRIMARY KEY,
  batch_id   TEXT NOT NULL REFERENCES scan_batches(id),
  path       TEXT NOT NULL,
  commit_sha TEXT,
  parsed_at  INTEGER,
  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_test_suites ON test_suites(batch_id, path) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS test_suite_cases (
  id          TEXT PRIMARY KEY,
  suite_id    TEXT NOT NULL REFERENCES test_suites(id),
  case_key    TEXT NOT NULL,                 -- 如 FX-001
  title       TEXT,
  related     TEXT,                          -- JSON：开发声明的关联问题/用例 key
  raw         TEXT,
  dev_result  TEXT CHECK (dev_result IS NULL OR dev_result IN ('通过','不通过','待测试')),
  dev_note    TEXT,
  dev_by      TEXT,
  dev_at      INTEGER,
  test_result TEXT CHECK (test_result IS NULL OR test_result IN ('通过','不通过','待测试')),
  test_note   TEXT,
  test_by     TEXT,
  test_at     INTEGER,
  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at  INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_ts_cases ON test_suite_cases(suite_id, case_key) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_ts_cases_lookup ON test_suite_cases(suite_id, case_key);

-- 原库 PR（人工录入）
CREATE TABLE IF NOT EXISTS upstream_prs (
  id                    TEXT PRIMARY KEY,
  library_id            TEXT NOT NULL REFERENCES libraries(id),
  fix_group_id          TEXT REFERENCES fix_groups(id),
  pr_url                TEXT NOT NULL,
  pr_author             TEXT,                    -- PR 作者（GitCode login；白名单过滤用）
  pr_title              TEXT,
  target_branch         TEXT,
  status                TEXT CHECK (status IN ('评审中','已合入','已关闭')),
  submitted_by          TEXT,
  submitted_at          INTEGER,
  updated_by            TEXT,
  upstream_test_result  TEXT CHECK (upstream_test_result IS NULL OR upstream_test_result IN ('通过','不通过','待定','无结果')),
  upstream_test_note    TEXT,
  upstream_test_at      INTEGER,
  created_at            INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at            INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at            INTEGER
);
CREATE INDEX IF NOT EXISTS ix_upstream_prs_lib ON upstream_prs(library_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS ix_upstream_prs_group ON upstream_prs(fix_group_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_pr_sort ON upstream_prs(deleted_at, created_at);

-- 审计日志（失败不影响主流程；统计归因不依赖本表）
-- library_id：写时反规范化（权限设计 §4，二期按库过滤审计用；平台级操作 NULL）
CREATE TABLE IF NOT EXISTS audit_log (
  id          TEXT PRIMARY KEY,
  username    TEXT,
  action      TEXT,
  entity_type TEXT,
  entity_id   TEXT,
  library_id  TEXT,
  detail      TEXT,
  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);
CREATE INDEX IF NOT EXISTS ix_audit_created ON audit_log(created_at);
CREATE INDEX IF NOT EXISTS ix_audit_entity ON audit_log(entity_type, entity_id);

-- 迁移台账（runMigrations 使用）
CREATE TABLE IF NOT EXISTS schema_migrations (
  id         TEXT PRIMARY KEY,
  applied_at INTEGER NOT NULL
);

-- updated_at 触发器（守卫防递归）
CREATE TRIGGER IF NOT EXISTS trg_libraries_updated AFTER UPDATE ON libraries
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE libraries SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_scan_batches_updated AFTER UPDATE ON scan_batches
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE scan_batches SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_wb_findings_updated AFTER UPDATE ON whitebox_findings
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE whitebox_findings SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_wb_demos_updated AFTER UPDATE ON whitebox_demos
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE whitebox_demos SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_wb_ledger_updated AFTER UPDATE ON whitebox_review_ledger
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE whitebox_review_ledger SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_batch_reports_updated AFTER UPDATE ON batch_reports
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE batch_reports SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_bb_cases_updated AFTER UPDATE ON blackbox_cases
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE blackbox_cases SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_gb_cases_updated AFTER UPDATE ON graybox_cases
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE graybox_cases SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_fix_groups_updated AFTER UPDATE ON fix_groups
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE fix_groups SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_fix_commits_updated AFTER UPDATE ON fix_commits
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE fix_commits SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_test_suites_updated AFTER UPDATE ON test_suites
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE test_suites SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_ts_cases_updated AFTER UPDATE ON test_suite_cases
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE test_suite_cases SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;
CREATE TRIGGER IF NOT EXISTS trg_upstream_prs_updated AFTER UPDATE ON upstream_prs
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE upstream_prs SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- 人员别名映射（GitCode login / git author → 平台用户名；admin 界面在线配置）
-- org/vendor_id 归属（权限设计 §10）：我方人员 org='ours'；供应商人员 org='vendor'+vendor_id。
CREATE TABLE IF NOT EXISTS user_aliases (
  id                TEXT PRIMARY KEY,
  platform_username TEXT NOT NULL,           -- 平台用户名（config users 里的中文名）
  gitcode_login     TEXT,                    -- GitCode 登录名（PR 作者口径）
  git_author        TEXT,                    -- git author name 或 email（commit 口径，可选）
  note              TEXT,
  org               TEXT NOT NULL DEFAULT 'ours' CHECK (org IN ('ours','vendor')),
  vendor_id         TEXT REFERENCES vendors(id),
  created_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at        INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at        INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_alias_login ON user_aliases(gitcode_login) WHERE deleted_at IS NULL AND gitcode_login IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_alias_git ON user_aliases(git_author) WHERE deleted_at IS NULL AND git_author IS NOT NULL;
CREATE TRIGGER IF NOT EXISTS trg_user_aliases_updated AFTER UPDATE ON user_aliases
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE user_aliases SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- 平台级键值设置（admin 在线可配的枚举等；key 主键）
CREATE TABLE IF NOT EXISTS app_settings (
  key        TEXT PRIMARY KEY,
  value      TEXT,
  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);

-- ============ 权限体系（docs/permissions-design.md §4，迁移 0026） ============

-- 供应商公司（一库一家；libraries.vendor_id 在 G2 批落地）
-- seq：数字组织 ID（申请页填「组织 ID」用，不暴露公司名单；我方固定为 0，见 store.OursOrgCode）
CREATE TABLE IF NOT EXISTS vendors (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  seq        INTEGER NOT NULL,               -- 数字组织 ID（唯一，创建时递增分配）
  created_by TEXT,
  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_vendors_name ON vendors(name) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_vendors_seq ON vendors(seq);
CREATE TRIGGER IF NOT EXISTS trg_vendors_updated AFTER UPDATE ON vendors
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE vendors SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- 登录账号（DB 为主账号源；config.json users 仅在 users 表为空时作启动种子）
-- org 与 role 联动：admin/viewer 仅我方；vendor_admin 仅供应商且必有 vendor_id；我方角色一律无 vendor_id。
CREATE TABLE IF NOT EXISTS users (
  id             TEXT PRIMARY KEY,
  username       TEXT NOT NULL,
  password_hash  TEXT NOT NULL,              -- bcrypt
  org            TEXT NOT NULL CHECK (org IN ('ours','vendor')),
  vendor_id      TEXT REFERENCES vendors(id),
  role           TEXT NOT NULL CHECK (role IN ('admin','viewer','dev','test','vendor_admin')),
  must_change_pw INTEGER NOT NULL DEFAULT 0, -- 1=首登强制改密
  suggest_change_pw INTEGER NOT NULL DEFAULT 0, -- 1=临时密码建议改密（登录后提示条，不强制；改密成功自动清）
  created_by     TEXT,
  created_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at     INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  disabled_at    INTEGER,                    -- 停用（非空即拒登、会话即时失效）
  deleted_at     INTEGER,
  CHECK ((role IN ('admin','viewer') AND org='ours') OR (role='vendor_admin' AND org='vendor') OR (role IN ('dev','test'))),
  CHECK ((org='vendor' AND vendor_id IS NOT NULL) OR (org='ours' AND vendor_id IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_users_username ON users(username) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS ix_users_vendor ON users(vendor_id) WHERE deleted_at IS NULL;
CREATE TRIGGER IF NOT EXISTS trg_users_updated AFTER UPDATE ON users
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE users SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- 账号申请（通道二：自助申请+审批；权限设计 §6。审批通过即写 users，自填密码直接生效）
CREATE TABLE IF NOT EXISTS account_requests (
  id            TEXT PRIMARY KEY,
  username      TEXT NOT NULL,
  name          TEXT,                        -- 姓名（展示用）
  org           TEXT NOT NULL CHECK (org IN ('ours','vendor')),
  vendor_id     TEXT REFERENCES vendors(id),
  role          TEXT NOT NULL CHECK (role IN ('dev','test')), -- 申请仅开放 dev/test
  reason        TEXT,
  password_hash TEXT NOT NULL,               -- bcrypt（自填密码）
  query_code    TEXT NOT NULL,               -- 查询码（申请人凭 用户名+查询码 查状态）
  status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
  reviewer      TEXT,
  reviewed_at   INTEGER,
  reject_reason TEXT,
  created_at    INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);
-- 同一用户名只允许一条 pending（审批后释放，可再申请）
CREATE UNIQUE INDEX IF NOT EXISTS uq_acct_req_pending ON account_requests(username) WHERE status='pending';
CREATE INDEX IF NOT EXISTS ix_acct_req_vendor ON account_requests(vendor_id, status);

-- 修复轮次（模仿姊妹工程 fix_rounds；多态挂载 4 类发现条目/问题单，todo 修复轮次方案 2026-10-13）
-- 每轮 = 一次修复尝试：开发填写（方案/结果/关联issue链接/关联PR），测试复核最新一轮（成功/失败+意见）。
-- 问题（owner_type='whitebox_finding'）最新轮状态反哺综合状态：修复成功→保底「修复完成」，修复失败→压回「修复中」。
CREATE TABLE IF NOT EXISTS fix_rounds (
  id           TEXT PRIMARY KEY,               -- UUID
  owner_type   TEXT NOT NULL CHECK (owner_type IN ('whitebox_finding','whitebox_demo','blackbox_case','graybox_case')),
  owner_id     TEXT NOT NULL,
  round_no     INTEGER NOT NULL,               -- 应用层 MAX+1
  fix_type     TEXT CHECK (fix_type IS NULL OR fix_type IN ('lib','用例','无需修复','未修复')),
  fix_plan     TEXT,                           -- 修复方案
  fix_result   TEXT,                           -- 修复结果
  issue_url    TEXT,                           -- 关联 issue 链接（手填 URL）
  pr_url       TEXT,                           -- 关联 PR（下拉选本库 PR 或手填 URL）
  status       TEXT NOT NULL DEFAULT '待测试复核' CHECK (status IN ('待测试复核','修复成功','修复失败')),
  review_note  TEXT,                           -- 复核意见（打修复失败必填）
  reviewed_by  TEXT,
  reviewed_at  INTEGER,
  created_by   TEXT,
  created_at   INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at   INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at   INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_rounds_owner_no ON fix_rounds(owner_type, owner_id, round_no) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS ix_rounds_owner ON fix_rounds(owner_type, owner_id) WHERE deleted_at IS NULL;
CREATE TRIGGER IF NOT EXISTS trg_fix_rounds_updated AFTER UPDATE ON fix_rounds
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE fix_rounds SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- 图片附件（模仿姊妹工程 issue_attachments；多态挂载：4+1 详情页问题附图 + fix_round 复核附图）
-- 文件本体存 data/uploads/（UUID+扩展名），本表存元数据；仅图片（jpeg/png/gif/webp），单文件 ≤10MB。
CREATE TABLE IF NOT EXISTS attachments (
  id            TEXT PRIMARY KEY,
  owner_type    TEXT NOT NULL CHECK (owner_type IN ('whitebox_finding','whitebox_demo','blackbox_case','graybox_case','fix_round','feedback_message')),
  owner_id      TEXT NOT NULL,
  filename      TEXT NOT NULL,                   -- 存储文件名（UUID + 扩展名）
  original_name TEXT NOT NULL,                   -- 原始文件名
  content_type  TEXT,                            -- MIME 类型
  size          INTEGER NOT NULL DEFAULT 0,      -- 文件大小(字节)
  created_by    TEXT,
  created_at    INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at    INTEGER
);
CREATE INDEX IF NOT EXISTS ix_attachments_owner ON attachments(owner_type, owner_id) WHERE deleted_at IS NULL;

-- AI 同修复并组判定缓存（迁移 0032）：pair 按 group id 字典序归一，
-- pair_state 存双方 updated_at 拼接，双方未变则沿用上轮结论不再重判；判同并组成功后删除该组相关行。
CREATE TABLE IF NOT EXISTS ai_merge_verdicts (
  id         TEXT PRIMARY KEY,
  group_a    TEXT NOT NULL,
  group_b    TEXT NOT NULL,
  pair_state TEXT NOT NULL,
  verdict    INTEGER NOT NULL,                 -- 1=判同 0=判否
  reason     TEXT,
  judged_at  INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_ai_merge_verdicts ON ai_merge_verdicts(group_a, group_b);

-- 待办中心（迁移 0033）：状态驱动的待办条目，读时重算+短缓存、完成自动消除（todo/20261027-todo-center.md）。
-- dedup_key = {type}:{object_id}:{username}；同一事同人同时只有一条 open（部分唯一索引）。
CREATE TABLE IF NOT EXISTS todo_items (
  id            TEXT PRIMARY KEY,
  dedup_key     TEXT NOT NULL,
  type          TEXT NOT NULL,             -- D1..D6/T1..T3/R1..R3
  username      TEXT NOT NULL,             -- 归属人（平台用户名）
  library_id    TEXT,
  batch_id      TEXT,
  object_type   TEXT NOT NULL,             -- finding/case/fix_group/round/suite_case/pr/library/account_request
  object_id     TEXT NOT NULL,
  title         TEXT NOT NULL,
  link          TEXT NOT NULL,             -- 前端 hash 路由
  first_seen_at INTEGER NOT NULL,
  last_seen_at  INTEGER NOT NULL,
  status        TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','resolved','dismissed')),
  resolved_at   INTEGER,
  resolve_kind  TEXT,                      -- auto=状态消除 / manual=人工忽略（二期）
  created_at    INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at    INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_todo_dedup ON todo_items(dedup_key) WHERE status='open';
CREATE INDEX IF NOT EXISTS ix_todo_user ON todo_items(username,status,first_seen_at);
CREATE INDEX IF NOT EXISTS ix_todo_lib ON todo_items(library_id,status);
CREATE INDEX IF NOT EXISTS idx_todo_resolved_at ON todo_items(resolved_at) WHERE status='resolved';
CREATE TRIGGER IF NOT EXISTS trg_todo_items_updated AFTER UPDATE ON todo_items
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE todo_items SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- ============ 项目验收（迁移 0034，todo/20261104-acceptance.md） ============
-- 库验收状态（与 libraries 1:1）：admin/我方 test 编辑；置「通过」记验收人/时间，改回其他态清空。
-- 有意不存 vendor_id 等归属信息——归属随库表联查；删库级联见 store.DeleteLibrary。
CREATE TABLE IF NOT EXISTS library_acceptances (
  id          TEXT PRIMARY KEY,
  library_id  TEXT NOT NULL UNIQUE REFERENCES libraries(id),
  status      TEXT NOT NULL DEFAULT '未验收' CHECK (status IN ('未验收','通过','不通过')),
  assignee    TEXT NOT NULL DEFAULT '',     -- 指派的测试验收人（0036，admin 批量指派；空=未指派）
  accepted_by TEXT NOT NULL DEFAULT '',
  accepted_at INTEGER,
  created_by  TEXT NOT NULL DEFAULT '',
  updated_by  TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at  INTEGER
);
CREATE TRIGGER IF NOT EXISTS trg_library_acceptances_updated AFTER UPDATE ON library_acceptances
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE library_acceptances SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- 验收问题（N:1 library）：闭环变化即刷 updated_at/updated_by（不单独记闭环人/时间，2026-11-04 拍板）。
CREATE TABLE IF NOT EXISTS acceptance_issues (
  id          TEXT PRIMARY KEY,
  library_id  TEXT NOT NULL REFERENCES libraries(id),
  description TEXT NOT NULL,
  issue_type  TEXT NOT NULL DEFAULT '交付件问题', -- 交付件问题 / 用例问题（0035）
  branch      TEXT NOT NULL DEFAULT '',          -- 用例问题：分支（批次 branch_name）
  demo        TEXT NOT NULL DEFAULT '',          -- 用例问题：demo（黑盒/白盒/灰盒 仅为候选，自由文本）
  case_no     TEXT NOT NULL DEFAULT '',          -- 用例问题：用例编号（批次产物 case_key）
  verdict     TEXT NOT NULL DEFAULT '是问题' CHECK (verdict IN ('是问题','非问题')), -- 验收判定（0041；统计仅算“是问题”）
  verdict_note TEXT NOT NULL DEFAULT '',         -- 判定理由：非问题必填；人员/时间复用 updated_by/at
  closed      INTEGER NOT NULL DEFAULT 0,   -- 0 未闭环 / 1 已闭环
  created_by  TEXT NOT NULL DEFAULT '',
  updated_by  TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at  INTEGER
);
CREATE INDEX IF NOT EXISTS ix_acc_issues_lib ON acceptance_issues(library_id) WHERE deleted_at IS NULL;
CREATE TRIGGER IF NOT EXISTS trg_acceptance_issues_updated AFTER UPDATE ON acceptance_issues
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE acceptance_issues SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- ============ 验收反馈与复核（迁移 0037，本机私有设计文档） ============
CREATE TABLE IF NOT EXISTS feedback_threads (
  id                   TEXT PRIMARY KEY,
  library_id           TEXT NOT NULL REFERENCES libraries(id),
  acceptance_issue_id  TEXT NOT NULL DEFAULT '', -- 可空语义用空串；删验收问题后清空引用、保留反馈
  status               TEXT NOT NULL DEFAULT '待复核' CHECK (status IN ('待复核','待供应商反馈','已复核')),
  assignee             TEXT NOT NULL DEFAULT '', -- 当前验收人：指派→实际验收人→库测试责任人
  created_by           TEXT NOT NULL DEFAULT '',
  reviewed_by          TEXT NOT NULL DEFAULT '',
  reviewed_at          INTEGER,
  created_at           INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  updated_at           INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at           INTEGER
);
CREATE INDEX IF NOT EXISTS ix_feedback_threads_lib ON feedback_threads(library_id,updated_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS ix_feedback_threads_issue ON feedback_threads(acceptance_issue_id) WHERE deleted_at IS NULL;
CREATE TRIGGER IF NOT EXISTS trg_feedback_threads_updated AFTER UPDATE ON feedback_threads
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE feedback_threads SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

CREATE TABLE IF NOT EXISTS feedback_messages (
  id          TEXT PRIMARY KEY,
  thread_id   TEXT NOT NULL REFERENCES feedback_threads(id),
  body        TEXT NOT NULL,
  author      TEXT NOT NULL DEFAULT '',
  author_role TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at  INTEGER -- 不提供单条编辑/删除；仅供删库级联软删
);
CREATE INDEX IF NOT EXISTS ix_feedback_messages_thread ON feedback_messages(thread_id,created_at) WHERE deleted_at IS NULL;

-- ============ 图片附件异步导出（迁移 0038，todo/20261109-export-tasks.md） ============
-- Excel 只导出结构化数据；附件 ZIP 后台单 worker 流式打包，任务状态持久化。
CREATE TABLE IF NOT EXISTS export_tasks (
  id              TEXT PRIMARY KEY,
  kind            TEXT NOT NULL DEFAULT 'attachment_zip' CHECK (kind='attachment_zip'),
  output_type     TEXT NOT NULL DEFAULT 'zip' CHECK (output_type IN ('zip','xlsx')), -- 附件 ZIP / 含图片 Excel
  status          TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','expired','canceled')),
  source_type     TEXT NOT NULL CHECK (source_type IN ('batch','blackbox','demo','graybox')),
  name            TEXT NOT NULL DEFAULT '',
  filter_json     TEXT NOT NULL,             -- 创建时 ExportFilter 快照
  scope_json      TEXT NOT NULL,             -- 完整 LibScope{Scoped,IDs}；空集不可退化为全量
  requested_by    TEXT NOT NULL,
  total_files     INTEGER NOT NULL DEFAULT 0,
  total_bytes     INTEGER NOT NULL DEFAULT 0,
  processed_files INTEGER NOT NULL DEFAULT 0,
  file_path       TEXT,                      -- 仅服务端使用，不经 JSON 暴露
  file_name       TEXT,
  file_size       INTEGER NOT NULL DEFAULT 0,
  error           TEXT,
  result_json     TEXT,
  created_at      INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  started_at      INTEGER,
  finished_at     INTEGER,
  expires_at      INTEGER,
  downloaded_at   INTEGER,                     -- 首次下载时间；仅影响提醒角标，不影响再次下载/7天保留
  updated_at      INTEGER NOT NULL DEFAULT (strftime('%s','now')),
  deleted_at      INTEGER
);
CREATE INDEX IF NOT EXISTS ix_export_tasks_user ON export_tasks(requested_by,deleted_at,created_at);
CREATE INDEX IF NOT EXISTS ix_export_tasks_status ON export_tasks(status,created_at);
CREATE TRIGGER IF NOT EXISTS trg_export_tasks_updated AFTER UPDATE ON export_tasks
  FOR EACH ROW WHEN NEW.updated_at = OLD.updated_at
  BEGIN UPDATE export_tasks SET updated_at = strftime('%s','now') WHERE id = NEW.id; END;

-- ============ 登录会话持久化（迁移 0045）：进程重启不掉登录，支撑升级过渡自动恢复 ============
CREATE TABLE IF NOT EXISTS auth_sessions (
  token_hash TEXT PRIMARY KEY,              -- SHA-256(token) hex，不明文落库
  username   TEXT NOT NULL,
  expires_at INTEGER NOT NULL,              -- Unix 秒（滑动续期节流回写）
  created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
);
CREATE INDEX IF NOT EXISTS ix_auth_sessions_expires ON auth_sessions(expires_at);
