// Package store 封装所有数据库读写（软删、审计、库/批次 CRUD、双角色确认更新）。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Store 数据访问层。
type Store struct {
	DB              *sql.DB
	auditArchiveDir string
	auditHotDays    int
	auditAutoRun    bool
	archMaxUntil    int64
}

// New 创建 Store。
func New(db *sql.DB) *Store { return &Store{DB: db} }

func newID() string { return uuid.NewString() }

// nz 空串转 NULL；nzi 0 转 NULL。
func nz(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func nzi(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// Audit 写一条审计记录（失败仅忽略，不影响主流程）。
func (s *Store) Audit(ctx context.Context, username, action, entityType, entityID string, detail any) {
	var d string
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil {
			d = string(b)
		}
	}
	_, _ = s.DB.ExecContext(ctx,
		`INSERT INTO audit_log(id,username,action,entity_type,entity_id,detail) VALUES(?,?,?,?,?,?)`,
		newID(), username, action, entityType, nz(entityID), d)
}

// ---------- Library ----------

// Library 一个三方库（原始仓 A + 备份私仓 B）。
type Library struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	PrivateRepoURL  string `json:"private_repo_url"`
	UpstreamRepoURL string `json:"upstream_repo_url"`
	ProjectType     string `json:"project_type"`
	Tags            string `json:"tags"`        // 库标签（逗号分隔）
	Pkg             string `json:"pkg"`         // 多包仓子库包名（空=整仓单库）
	VendorID        string `json:"vendor_id"`   // 归属供应商（权限 G2；空=未分配我方直管）
	VendorName      string `json:"vendor_name"` // 归属供应商名（联表带出，展示用）
	DevOwner        string `json:"dev_owner"`
	TestOwner       string `json:"test_owner"`
	Reviewer        string `json:"reviewer"`         // 评审人（admin 指派）
	DefaultBatchID  string `json:"default_batch_id"` // 默认验收批次（库与批次页人工确认；项目验收页展示用）
	CreatedBy       string `json:"created_by"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	BatchCount      int    `json:"batch_count"`     // 列表附带：未删批次数
	AutoRegistered  bool   `json:"auto_registered"` // 自动发现待人工确认（编辑保存即确认）
}

// CountLibrariesByRepo 同私仓 URL 的存活库数（删库时守卫共享 mirror）。
func (s *Store) CountLibrariesByRepo(ctx context.Context, privateURL string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM libraries WHERE private_repo_url=? AND deleted_at IS NULL`, privateURL).Scan(&n)
	return n, err
}

// MirrorName mirror 目录名：取仓 URL 末段 slug（同仓多子库共享一个 mirror）。
func (l Library) MirrorName() string {
	u := strings.TrimSuffix(strings.TrimSpace(l.PrivateRepoURL), "/")
	if i := strings.LastIndex(u, "/"); i >= 0 {
		u = u[i+1:]
	}
	return u
}

type LibraryInput struct {
	Name            *string `json:"name"`
	PrivateRepoURL  *string `json:"private_repo_url"`
	UpstreamRepoURL *string `json:"upstream_repo_url"`
	ProjectType     *string `json:"project_type"`
	Tags            *string `json:"tags"` // 逗号分隔；空串=清空
	Pkg             *string `json:"pkg"`  // 多包仓子库包名（空=整仓单库）
	DevOwner        *string `json:"dev_owner"`
	TestOwner       *string `json:"test_owner"`
	Reviewer        *string `json:"reviewer"`         // 评审人；空串=清空
	DefaultBatchID  *string `json:"default_batch_id"` // 默认验收批次；空串=清空（批次须属于该库）
}

// ListLibraries 库列表（含归属供应商；sc 为可见库集合过滤，权限 G4——内部引擎传 LibScope{} 不过滤）。
func (s *Store) ListLibraries(ctx context.Context, sc LibScope) ([]Library, error) {
	args := []any{}
	cond := `l.deleted_at IS NULL` + sc.SQL("l.id", &args)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT l.id,l.name,l.private_repo_url,l.upstream_repo_url,COALESCE(l.project_type,''),
		       COALESCE(l.tags,''),COALESCE(l.dev_owner,''),COALESCE(l.test_owner,''),COALESCE(l.reviewer,''),COALESCE(l.created_by,''),
		       l.created_at,l.updated_at,COALESCE(l.auto_registered,0),COALESCE(l.pkg,''),
		       COALESCE(l.vendor_id,''),COALESCE((SELECT v.name FROM vendors v WHERE v.id=l.vendor_id AND v.deleted_at IS NULL),''),
		       COALESCE(l.default_batch_id,''),
		       (SELECT COUNT(*) FROM scan_batches b WHERE b.library_id=l.id AND b.deleted_at IS NULL)
		FROM libraries l WHERE `+cond+` ORDER BY l.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Library{}
	for rows.Next() {
		var l Library
		var autoReg int
		if err := rows.Scan(&l.ID, &l.Name, &l.PrivateRepoURL, &l.UpstreamRepoURL, &l.ProjectType,
			&l.Tags, &l.DevOwner, &l.TestOwner, &l.Reviewer, &l.CreatedBy, &l.CreatedAt, &l.UpdatedAt, &autoReg, &l.Pkg,
			&l.VendorID, &l.VendorName, &l.DefaultBatchID, &l.BatchCount); err != nil {
			return nil, err
		}
		l.AutoRegistered = autoReg != 0
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) GetLibrary(ctx context.Context, id string) (*Library, error) {
	var l Library
	var autoReg int
	err := s.DB.QueryRowContext(ctx, `
		SELECT l.id,l.name,l.private_repo_url,l.upstream_repo_url,COALESCE(l.project_type,''),
		       COALESCE(l.tags,''),COALESCE(l.dev_owner,''),COALESCE(l.test_owner,''),COALESCE(l.reviewer,''),COALESCE(l.created_by,''),
		       l.created_at,l.updated_at,COALESCE(l.auto_registered,0),COALESCE(l.pkg,''),
		       COALESCE(l.vendor_id,''),COALESCE((SELECT v.name FROM vendors v WHERE v.id=l.vendor_id AND v.deleted_at IS NULL),''),
		       COALESCE(l.default_batch_id,''),0
		FROM libraries l WHERE l.id=? AND l.deleted_at IS NULL`, id).
		Scan(&l.ID, &l.Name, &l.PrivateRepoURL, &l.UpstreamRepoURL, &l.ProjectType,
			&l.Tags, &l.DevOwner, &l.TestOwner, &l.Reviewer, &l.CreatedBy, &l.CreatedAt, &l.UpdatedAt, &autoReg, &l.Pkg,
			&l.VendorID, &l.VendorName, &l.DefaultBatchID, &l.BatchCount)
	l.AutoRegistered = autoReg != 0
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

func (s *Store) CreateLibrary(ctx context.Context, in LibraryInput, createdBy string) (*Library, error) {
	if in.Name == nil || *in.Name == "" {
		return nil, fmt.Errorf("name 不能为空")
	}
	if in.PrivateRepoURL == nil || *in.PrivateRepoURL == "" {
		return nil, fmt.Errorf("private_repo_url 不能为空")
	}
	if in.UpstreamRepoURL == nil || *in.UpstreamRepoURL == "" {
		return nil, fmt.Errorf("upstream_repo_url 不能为空")
	}
	if in.ProjectType != nil && *in.ProjectType != "" &&
		*in.ProjectType != "flutter" && *in.ProjectType != "rn" && *in.ProjectType != "sdk" {
		return nil, fmt.Errorf("project_type 非法，应为 flutter|rn|sdk")
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,project_type,tags,pkg,dev_owner,test_owner,reviewer,created_by)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		id, *in.Name, *in.PrivateRepoURL, *in.UpstreamRepoURL,
		nz(deref(in.ProjectType)), nz(deref(in.Tags)), nz(deref(in.Pkg)), nz(deref(in.DevOwner)), nz(deref(in.TestOwner)), nz(deref(in.Reviewer)), nz(createdBy)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("已存在同仓同包的库")
		}
		return nil, err
	}
	return s.GetLibrary(ctx, id)
}

func (s *Store) UpdateLibrary(ctx context.Context, id string, in LibraryInput) (*Library, error) {
	cur, err := s.GetLibrary(ctx, id)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		return nil, nil
	}
	if in.Name != nil {
		cur.Name = *in.Name
	}
	if in.PrivateRepoURL != nil {
		cur.PrivateRepoURL = *in.PrivateRepoURL
	}
	if in.UpstreamRepoURL != nil {
		cur.UpstreamRepoURL = *in.UpstreamRepoURL
	}
	if in.ProjectType != nil {
		cur.ProjectType = *in.ProjectType
	}
	if in.DevOwner != nil {
		cur.DevOwner = *in.DevOwner
	}
	if in.TestOwner != nil {
		cur.TestOwner = *in.TestOwner
	}
	if in.Reviewer != nil {
		cur.Reviewer = *in.Reviewer
	}
	if in.Tags != nil {
		cur.Tags = *in.Tags
	}
	if in.Pkg != nil {
		cur.Pkg = *in.Pkg
	}
	if in.DefaultBatchID != nil {
		if bid := *in.DefaultBatchID; bid != "" {
			// 默认批次校验：批次须存在且属于该库（权限 G3 多对象同库规则）
			var blib string
			if err := s.DB.QueryRowContext(ctx,
				`SELECT library_id FROM scan_batches WHERE id=? AND deleted_at IS NULL`, bid).Scan(&blib); err != nil {
				return nil, fmt.Errorf("默认批次不存在")
			}
			if blib != id {
				return nil, fmt.Errorf("默认批次不属于该库")
			}
			cur.DefaultBatchID = bid
		} else {
			cur.DefaultBatchID = ""
		}
	}
	if _, err := s.DB.ExecContext(ctx, `
		UPDATE libraries SET name=?,private_repo_url=?,upstream_repo_url=?,project_type=?,tags=?,pkg=?,dev_owner=?,test_owner=?,reviewer=?,default_batch_id=?,auto_registered=0 WHERE id=?`,
		cur.Name, cur.PrivateRepoURL, cur.UpstreamRepoURL, nz(cur.ProjectType), nz(cur.Tags), nz(cur.Pkg), nz(cur.DevOwner), nz(cur.TestOwner), nz(cur.Reviewer), nz(cur.DefaultBatchID), id); err != nil {
		return nil, err
	}
	return s.GetLibrary(ctx, id)
}

// DeleteLibrary 软删库（单事务内级联软删：批次→四类条目/测试集/修复commit；库级：修复组/PR）。
func (s *Store) DeleteLibrary(ctx context.Context, id string) (bool, error) {
	return s.cascadeDelete(ctx, func(tx *sql.Tx) (int64, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE feedback_messages SET deleted_at=strftime('%s','now')
			WHERE deleted_at IS NULL AND thread_id IN (SELECT id FROM feedback_threads WHERE library_id=?)`, id); err != nil {
			return 0, err
		}
		for _, t := range []string{"upstream_prs", "fix_groups", "library_acceptances", "acceptance_issues", "feedback_threads"} {
			if _, err := tx.ExecContext(ctx, `UPDATE `+t+` SET deleted_at=strftime('%s','now') WHERE library_id=? AND deleted_at IS NULL`, id); err != nil {
				return 0, err
			}
		}
		if err := cascadeDeleteBatches(ctx, tx, `library_id=?`, id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE scan_batches SET deleted_at=strftime('%s','now') WHERE library_id=? AND deleted_at IS NULL`, id); err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `UPDATE libraries SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	})
}

// BulkAssignOwners 批量指派开发/测试负责人/评审人（统一委派；空串=该列不动）。
func (s *Store) BulkAssignOwners(ctx context.Context, ids []string, devOwner, testOwner, reviewer string) (int, error) {
	n := 0
	for _, id := range ids {
		res, err := s.DB.ExecContext(ctx, `
			UPDATE libraries SET dev_owner=COALESCE(NULLIF(?,''),dev_owner),
			       test_owner=COALESCE(NULLIF(?,''),test_owner),
			       reviewer=COALESCE(NULLIF(?,''),reviewer)
			WHERE id=? AND deleted_at IS NULL`, devOwner, testOwner, reviewer, id)
		if err != nil {
			return n, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, nil
}

// ---------- ScanBatch ----------

// ScanBatch 一个扫描批次（库 × 私仓扫描分支）。
type ScanBatch struct {
	ID               string `json:"id"`
	LibraryID        string `json:"library_id"`
	BranchName       string `json:"branch_name"`
	FrameworkVersion string `json:"framework_version"`
	BatchDate        string `json:"batch_date"`
	BaseBranch       string `json:"base_branch"`
	ProductPath      string `json:"product_path"` // 产物根前缀（多包仓包目录，空=仓根）
	PushedBy         string `json:"pushed_by"`    // 批次推送人（基线 commit 作者，同步自动回填空值，可人工改）
	HeadSHA          string `json:"head_sha"`
	BaselineSHA      string `json:"baseline_sha"`
	LastSyncedAt     int64  `json:"last_synced_at"`
	SyncStatus       string `json:"sync_status"`
	SyncError        string `json:"sync_error"`
	CreatedBy        string `json:"created_by"`
	CreatedAt        int64  `json:"created_at"`
	AutoRegistered   bool   `json:"auto_registered"` // 自动发现待人工确认（编辑保存即确认）
}

type BatchInput struct {
	BranchName       *string `json:"branch_name"`
	FrameworkVersion *string `json:"framework_version"`
	BatchDate        *string `json:"batch_date"`
	BaseBranch       *string `json:"base_branch"`
	ProductPath      *string `json:"product_path"`
	PushedBy         *string `json:"pushed_by"` // 批次推送人（人工修正用；同步只回填空值）
}

const batchCols = `id,library_id,branch_name,COALESCE(framework_version,''),COALESCE(batch_date,''),
	COALESCE(base_branch,''),COALESCE(head_sha,''),COALESCE(baseline_sha,''),
	COALESCE(last_synced_at,0),COALESCE(sync_status,'pending'),COALESCE(sync_error,''),
	COALESCE(created_by,''),created_at,COALESCE(auto_registered,0),COALESCE(product_path,''),COALESCE(pushed_by,'')`

func scanBatch(sc interface{ Scan(...any) error }) (*ScanBatch, error) {
	var b ScanBatch
	var autoReg int
	if err := sc.Scan(&b.ID, &b.LibraryID, &b.BranchName, &b.FrameworkVersion, &b.BatchDate,
		&b.BaseBranch, &b.HeadSHA, &b.BaselineSHA, &b.LastSyncedAt, &b.SyncStatus, &b.SyncError,
		&b.CreatedBy, &b.CreatedAt, &autoReg, &b.ProductPath, &b.PushedBy); err != nil {
		return nil, err
	}
	b.AutoRegistered = autoReg != 0
	return &b, nil
}

func (s *Store) ListBatches(ctx context.Context, libraryID string) ([]ScanBatch, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+batchCols+` FROM scan_batches WHERE library_id=? AND deleted_at IS NULL ORDER BY created_at DESC`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScanBatch{}
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// ScanBatchWithLib 带库名/库类型的批次（跨库汇总视图用）。
type ScanBatchWithLib struct {
	ScanBatch
	LibraryName string `json:"library_name"`
	LibraryType string `json:"library_type"`
}

// ListAllBatches 全库批次一次查（替代前端按库扇出 N 次单库批次请求；sc 可见库集合过滤）。
func (s *Store) ListAllBatches(ctx context.Context, sc LibScope) ([]ScanBatchWithLib, error) {
	args := []any{}
	cond := `b.deleted_at IS NULL AND l.deleted_at IS NULL` + sc.SQL("b.library_id", &args)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT b.id,b.library_id,b.branch_name,COALESCE(b.framework_version,''),COALESCE(b.batch_date,''),
		       COALESCE(b.base_branch,''),COALESCE(b.head_sha,''),COALESCE(b.baseline_sha,''),
		       COALESCE(b.last_synced_at,0),COALESCE(b.sync_status,'pending'),COALESCE(b.sync_error,''),
		       COALESCE(b.created_by,''),b.created_at,COALESCE(b.auto_registered,0),COALESCE(b.product_path,''),
		       COALESCE(b.pushed_by,''),
		       COALESCE(l.name,''),COALESCE(l.project_type,'')
		FROM scan_batches b JOIN libraries l ON l.id=b.library_id
		WHERE `+cond+` ORDER BY b.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScanBatchWithLib{}
	for rows.Next() {
		var b ScanBatchWithLib
		var autoReg int
		if err := rows.Scan(&b.ID, &b.LibraryID, &b.BranchName, &b.FrameworkVersion, &b.BatchDate,
			&b.BaseBranch, &b.HeadSHA, &b.BaselineSHA, &b.LastSyncedAt, &b.SyncStatus, &b.SyncError,
			&b.CreatedBy, &b.CreatedAt, &autoReg, &b.ProductPath, &b.PushedBy, &b.LibraryName, &b.LibraryType); err != nil {
			return nil, err
		}
		b.AutoRegistered = autoReg != 0
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) GetBatch(ctx context.Context, id string) (*ScanBatch, error) {
	row := s.DB.QueryRowContext(ctx,
		`SELECT `+batchCols+` FROM scan_batches WHERE id=? AND deleted_at IS NULL`, id)
	b, err := scanBatch(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (s *Store) CreateBatch(ctx context.Context, libraryID string, in BatchInput, createdBy string) (*ScanBatch, error) {
	if in.BranchName == nil || *in.BranchName == "" {
		return nil, fmt.Errorf("branch_name 不能为空")
	}
	if _, err := s.GetLibrary(ctx, libraryID); err != nil {
		return nil, err
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO scan_batches(id,library_id,branch_name,framework_version,batch_date,base_branch,product_path,created_by,sync_status)
		VALUES(?,?,?,?,?,?,?,?,'pending')`,
		id, libraryID, *in.BranchName, nz(deref(in.FrameworkVersion)), nz(deref(in.BatchDate)), nz(deref(in.BaseBranch)), nz(deref(in.ProductPath)), nz(createdBy)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("该库已登记同名分支")
		}
		return nil, err
	}
	return s.GetBatch(ctx, id)
}

func (s *Store) UpdateBatch(ctx context.Context, id string, in BatchInput) (*ScanBatch, error) {
	cur, err := s.GetBatch(ctx, id)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		return nil, nil
	}
	if in.BranchName != nil {
		cur.BranchName = *in.BranchName
	}
	if in.FrameworkVersion != nil {
		cur.FrameworkVersion = *in.FrameworkVersion
	}
	if in.BatchDate != nil {
		cur.BatchDate = *in.BatchDate
	}
	if in.BaseBranch != nil {
		cur.BaseBranch = *in.BaseBranch
	}
	if in.ProductPath != nil {
		cur.ProductPath = *in.ProductPath
	}
	if in.PushedBy != nil {
		cur.PushedBy = *in.PushedBy
	}
	if _, err := s.DB.ExecContext(ctx, `
		UPDATE scan_batches SET branch_name=?,framework_version=?,batch_date=?,base_branch=?,product_path=?,pushed_by=?,auto_registered=0 WHERE id=?`,
		cur.BranchName, nz(cur.FrameworkVersion), nz(cur.BatchDate), nz(cur.BaseBranch), nz(cur.ProductPath), nz(cur.PushedBy), id); err != nil {
		return nil, err
	}
	return s.GetBatch(ctx, id)
}

// DeleteBatch 软删批次（单事务内级联软删四类条目/测试集/修复commit）。
func (s *Store) DeleteBatch(ctx context.Context, id string) (bool, error) {
	return s.cascadeDelete(ctx, func(tx *sql.Tx) (int64, error) {
		if err := cascadeDeleteBatches(ctx, tx, `id=?`, id); err != nil {
			return 0, err
		}
		// 该批次若被某库设为默认验收批次，删除后引用置空
		if _, err := tx.ExecContext(ctx, `UPDATE libraries SET default_batch_id=NULL WHERE default_batch_id=?`, id); err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `UPDATE scan_batches SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	})
}

func (s *Store) cascadeDelete(ctx context.Context, fn func(tx *sql.Tx) (int64, error)) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	n, err := fn(tx)
	if err != nil {
		_ = tx.Rollback()
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// cascadeDeleteBatches 软删批次的全部子表，cond 是 scan_batches 的 WHERE 片段（不含 deleted_at 过滤）。
func cascadeDeleteBatches(ctx context.Context, tx *sql.Tx, cond string, args ...any) error {
	for _, t := range []string{
		"whitebox_findings", "whitebox_demos", "blackbox_cases", "graybox_cases",
		"whitebox_review_ledger", "batch_reports", "test_suites", "fix_commits",
	} {
		if _, err := tx.ExecContext(ctx, `UPDATE `+t+` SET deleted_at=strftime('%s','now')
			WHERE deleted_at IS NULL AND batch_id IN (SELECT id FROM scan_batches WHERE `+cond+` AND deleted_at IS NULL)`, args...); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE test_suite_cases SET deleted_at=strftime('%s','now')
		WHERE deleted_at IS NULL AND suite_id IN (SELECT id FROM test_suites WHERE batch_id IN (SELECT id FROM scan_batches WHERE `+cond+` AND deleted_at IS NULL))`, args...); err != nil {
		return err
	}
	// case_issue_links 有意无 deleted_at（纯关联记录）：批次内用例的 links 直接 DELETE。
	// 用例子查询不随 deleted_at 过滤——连历史已软删用例的残留 links 一并清掉。
	for _, tc := range []struct{ typ, tbl string }{
		{"demo", "whitebox_demos"}, {"blackbox", "blackbox_cases"}, {"graybox", "graybox_cases"},
	} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM case_issue_links WHERE case_type='`+tc.typ+`' AND case_id IN
			(SELECT id FROM `+tc.tbl+` WHERE batch_id IN (SELECT id FROM scan_batches WHERE `+cond+`))`, args...); err != nil {
			return err
		}
	}
	// 四类条目子查询（owner 多态挂载用）：条目子查询不随 deleted_at 过滤，
	// 连历史已软删条目上的残留轮次/附件/关联一并清掉。
	itemOwner := []struct{ typ, tbl string }{
		{"whitebox_finding", "whitebox_findings"}, {"whitebox_demo", "whitebox_demos"},
		{"blackbox_case", "blackbox_cases"}, {"graybox_case", "graybox_cases"},
	}
	// 修复轮次：挂在批次内四类条目上的 fix_rounds 软删。
	for _, it := range itemOwner {
		if _, err := tx.ExecContext(ctx, `UPDATE fix_rounds SET deleted_at=strftime('%s','now')
			WHERE deleted_at IS NULL AND owner_type='`+it.typ+`' AND owner_id IN
			(SELECT id FROM `+it.tbl+` WHERE batch_id IN (SELECT id FROM scan_batches WHERE `+cond+`))`, args...); err != nil {
			return err
		}
	}
	// 附件元数据软删（文件本体回收不在删批路径）：条目附图 + 批次条目轮次上的复核附图
	// （owner_type='fix_round'；轮次子查询不随 deleted_at 过滤，前一步刚软删的本批轮次也要覆盖）。
	for _, it := range itemOwner {
		if _, err := tx.ExecContext(ctx, `UPDATE attachments SET deleted_at=strftime('%s','now')
			WHERE deleted_at IS NULL AND (owner_type='`+it.typ+`' AND owner_id IN
			(SELECT id FROM `+it.tbl+` WHERE batch_id IN (SELECT id FROM scan_batches WHERE `+cond+`))
			OR (owner_type='fix_round' AND owner_id IN
			(SELECT id FROM fix_rounds WHERE owner_type='`+it.typ+`' AND owner_id IN
			(SELECT id FROM `+it.tbl+` WHERE batch_id IN (SELECT id FROM scan_batches WHERE `+cond+`)))))`,
			append(args, args...)...); err != nil {
			return err
		}
	}
	// fix_links 无 deleted_at（与 case_issue_links 同为纯关联记录）：两个方向直接 DELETE——
	// ① owner_type='commit' 指向本批 fix_commits 的行；② target 指向本批四类条目的行。
	if _, err := tx.ExecContext(ctx, `DELETE FROM fix_links WHERE owner_type='commit' AND owner_id IN
		(SELECT id FROM fix_commits WHERE batch_id IN (SELECT id FROM scan_batches WHERE `+cond+`))`, args...); err != nil {
		return err
	}
	for _, it := range itemOwner {
		if _, err := tx.ExecContext(ctx, `DELETE FROM fix_links WHERE target_type='`+it.typ+`' AND target_id IN
			(SELECT id FROM `+it.tbl+` WHERE batch_id IN (SELECT id FROM scan_batches WHERE `+cond+`))`, args...); err != nil {
			return err
		}
	}
	return nil
}

// ---------- 白盒问题（列表 + 开发单侧确认；终版单一口径 dev_verdict） ----------

// Finding 列表行。
type Finding struct {
	ID                string `json:"id"`
	BatchID           string `json:"batch_id"`
	LibraryID         string `json:"library_id"` // 归属库（行级双责任人豁免/归属方渲染用）
	FindingKey        string `json:"finding_key"`
	Title             string `json:"title"`
	ProblemType       string `json:"problem_type"`
	ChecklistCategory string `json:"checklist_category"`
	File              string `json:"file"`
	Line              int    `json:"line"`
	Symbol            string `json:"symbol"`
	Description       string `json:"description"`
	NeedsReview       bool   `json:"needs_review"`
	LibraryName       string `json:"library_name"`      // 全局总表展示用（ListAllFindings 填）
	FrameworkVersion  string `json:"framework_version"` // 批次框架版本（ListAllFindings 填）
	BranchName        string `json:"branch_name"`       // 批次分支名（ListAllFindings 填）
	DevOwner          string `json:"dev_owner"`         // 库开发负责人（ListAllFindings 填）
	TestOwner         string `json:"test_owner"`        // 库测试负责人（ListAllFindings 填）
	UpdatedAt         int64  `json:"updated_at"`        // 最近更新时间（ListAllFindings 填）
	DerivedStatus     string `json:"derived_status"`    // 综合状态（设计 6.2，查询期派生）
	DevVerdict        string `json:"dev_verdict"`
	DevProblemType    string `json:"dev_problem_type"`
	DevSeverity       string `json:"dev_severity"`
	DevNote           string `json:"dev_note"`
	DevConfirmedBy    string `json:"dev_confirmed_by"`
	DevConfirmedAt    int64  `json:"dev_confirmed_at"`
	TestVerdict       string `json:"test_verdict"`
	TestNote          string `json:"test_note"`
	TestConfirmedBy   string `json:"test_confirmed_by"`
	TestConfirmedAt   int64  `json:"test_confirmed_at"`
	VendorID          string `json:"-"`        // 归属库供应商（writable 计算用，不下发）
	Writable          bool   `json:"writable"` // 当前身份对本行可写（权限 G4 下发；api 层按 CanWriteLibrary 填）
}

func (s *Store) ListFindings(ctx context.Context, batchID string) ([]Finding, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id,f.batch_id,b.library_id,f.finding_key,f.title,COALESCE(f.problem_type,''),COALESCE(f.checklist_category,''),
		       COALESCE(f.file,''),COALESCE(f.line,0),COALESCE(f.symbol,''),COALESCE(f.description,''),
		       COALESCE(f.needs_review,0),
		       COALESCE(f.dev_verdict,'待确认'),COALESCE(f.dev_problem_type,''),COALESCE(f.dev_severity,''),
		       COALESCE(f.dev_note,''),COALESCE(f.dev_confirmed_by,''),COALESCE(f.dev_confirmed_at,0),
		       COALESCE(f.test_verdict,'待确认'),COALESCE(f.test_note,''),COALESCE(f.test_confirmed_by,''),COALESCE(f.test_confirmed_at,0)
		FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id
		WHERE f.batch_id=? AND f.deleted_at IS NULL ORDER BY f.finding_key`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Finding{}
	for rows.Next() {
		var f Finding
		if err := rows.Scan(&f.ID, &f.BatchID, &f.LibraryID, &f.FindingKey, &f.Title, &f.ProblemType, &f.ChecklistCategory,
			&f.File, &f.Line, &f.Symbol, &f.Description,
			&f.NeedsReview,
			&f.DevVerdict, &f.DevProblemType, &f.DevSeverity, &f.DevNote, &f.DevConfirmedBy, &f.DevConfirmedAt,
			&f.TestVerdict, &f.TestNote, &f.TestConfirmedBy, &f.TestConfirmedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 综合状态派生（批量链式加载，避免逐行 N+1）
	ids := make([]string, len(out))
	for i := range out {
		ids[i] = out[i].ID
	}
	chains, err := s.loadChainsBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		chain := chains[out[i].ID]
		if chain == nil {
			chain = &findingChain{}
		}
		out[i].DerivedStatus = deriveFindingStatus(out[i].DevVerdict,
			chain.GroupStatuses, chain.VerifyTotal, chain.VerifyPass, chain.LatestPRStatus, chain.LatestUpstreamRes, chain.LatestRound)
	}
	return out, nil
}

// DevConfirm 写开发确认列（含类型/影响/优先级分析、修复方案、根因、资料，对齐姊妹工程问题表单字段）。
func (s *Store) DevConfirm(ctx context.Context, id, verdict, problemType, severity, note, rootCause, refLinks, ptypeAnalysis, impactAnalysis, priorityAnalysis, fixPlan, by string) (bool, error) {
	if verdict != "是问题" && verdict != "非问题" && verdict != "待确认" {
		return false, fmt.Errorf("verdict 非法")
	}
	if verdict == "待确认" {
		// 撤销确认：清空归因，统计口径（confirmed_at IS NOT NULL）不再计入
		res, err := s.DB.ExecContext(ctx, `
			UPDATE whitebox_findings SET dev_verdict='待确认',dev_problem_type=NULL,dev_severity=NULL,dev_note=NULL,dev_root_cause=NULL,dev_ref_links=NULL,
				dev_ptype_analysis=NULL,dev_impact_analysis=NULL,dev_priority_analysis=NULL,dev_fix_plan=NULL,
				dev_confirmed_by=NULL,dev_confirmed_at=NULL,needs_review=0
			WHERE id=? AND deleted_at IS NULL`, id)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}
	res, err := s.DB.ExecContext(ctx, `
		UPDATE whitebox_findings SET dev_verdict=?,dev_problem_type=?,dev_severity=?,dev_note=?,dev_root_cause=?,dev_ref_links=?,
			dev_ptype_analysis=?,dev_impact_analysis=?,dev_priority_analysis=?,dev_fix_plan=?,
			dev_confirmed_by=?,dev_confirmed_at=strftime('%s','now'),needs_review=0
		WHERE id=? AND deleted_at IS NULL`, verdict, nz(problemType), nz(severity), nz(note), nz(rootCause), nz(refLinks),
		nz(ptypeAnalysis), nz(impactAnalysis), nz(priorityAnalysis), nz(fixPlan), nz(by), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---------- 概览统计 ----------

// StatItem 一个分组计数。
type StatItem struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

// Stats 概览。
type Stats struct {
	Libraries        int `json:"libraries"`
	Batches          int `json:"batches"`
	Findings         int `json:"findings"`
	FindingsValid    int `json:"findings_valid"`    // 确认问题总数（dev_verdict='是问题'，问题总表默认口径）
	FindingsDevDone  int `json:"findings_dev_done"` // 开发已确认（终版单一口径：白盒仅开发判）
	PRsTotal         int `json:"prs_total"`         // 目标库 PR 总数
	FixGroupsPending int `json:"fix_groups_pending"`
	PRsReviewing     int `json:"prs_reviewing"` // 目标库 PR 评审中总数（导航气泡）
	// 三类用例：总数 + 待测试（test_result 未填 NULL 或撤销确认后的字面量 '待测试'；工作台顶部统计卡）
	DemosTotal      int        `json:"demos_total"`
	DemosPending    int        `json:"demos_pending"`
	BlackboxTotal   int        `json:"blackbox_total"`
	BlackboxPending int        `json:"blackbox_pending"`
	GrayboxTotal    int        `json:"graybox_total"`
	GrayboxPending  int        `json:"graybox_pending"`
	ByFramework     []StatItem `json:"by_framework"`
}

// Stats 概览（sc 可见库集合过滤：供应商只统计本方库）。
func (s *Store) Stats(ctx context.Context, sc LibScope) (*Stats, error) {
	st := &Stats{ByFramework: []StatItem{}}
	libArgs := []any{}
	libCond := sc.SQL("id", &libArgs) // libraries 主键列
	bArgs := []any{}
	bCond := sc.SQL("library_id", &bArgs) // scan_batches/fix_groups 的库列
	// 条目表经批次挂库：批次子查询 + 可见集
	fArgs := []any{}
	fCond := ` AND batch_id IN (SELECT id FROM scan_batches WHERE deleted_at IS NULL` + sc.SQL("library_id", &fArgs) + `)`
	q := func(sqlq string, args []any, dst *int) error {
		return s.DB.QueryRowContext(ctx, sqlq, args...).Scan(dst)
	}
	if err := q(`SELECT COUNT(*) FROM libraries WHERE deleted_at IS NULL`+libCond, libArgs, &st.Libraries); err != nil {
		return nil, err
	}
	if err := q(`SELECT COUNT(*) FROM scan_batches WHERE deleted_at IS NULL`+bCond, bArgs, &st.Batches); err != nil {
		return nil, err
	}
	// 白盒与用例均单表单遍条件聚合（INDEXED BY 固定走覆盖索引免回表，替代 13 次独立全量 COUNT）
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(dev_confirmed_at IS NOT NULL),0), COALESCE(SUM(dev_verdict='是问题'),0)
		FROM whitebox_findings INDEXED BY idx_wf_stats_cov WHERE deleted_at IS NULL`+fCond, fArgs...).Scan(&st.Findings, &st.FindingsDevDone, &st.FindingsValid); err != nil {
		return nil, err
	}
	if err := q(`SELECT COUNT(*) FROM fix_groups WHERE deleted_at IS NULL AND status='待确认'`+bCond, bArgs, &st.FixGroupsPending); err != nil {
		return nil, err
	}
	if err := q(`SELECT COUNT(*) FROM upstream_prs WHERE deleted_at IS NULL`+bCond, bArgs, &st.PRsTotal); err != nil {
		return nil, err
	}
	if err := q(`SELECT COUNT(*) FROM upstream_prs WHERE deleted_at IS NULL AND status='评审中'`+bCond, bArgs, &st.PRsReviewing); err != nil {
		return nil, err
	}
	// 三类用例总数与待测试数（条目表均经批次挂库，复用 fCond 可见集口径；一表一条覆盖聚合 SQL）
	covIdx := map[string]string{"whitebox_demos": "idx_wd_stats_cov", "blackbox_cases": "idx_bb_stats_cov", "graybox_cases": "idx_gb_stats_cov"}
	caseQ := func(table string, total, pend *int) error {
		return s.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(COALESCE(test_result,'待测试')='待测试'),0) FROM `+table+` INDEXED BY `+covIdx[table]+` WHERE deleted_at IS NULL`+fCond, fArgs...).Scan(total, pend)
	}
	if err := caseQ("whitebox_demos", &st.DemosTotal, &st.DemosPending); err != nil {
		return nil, err
	}
	if err := caseQ("blackbox_cases", &st.BlackboxTotal, &st.BlackboxPending); err != nil {
		return nil, err
	}
	if err := caseQ("graybox_cases", &st.GrayboxTotal, &st.GrayboxPending); err != nil {
		return nil, err
	}
	fwArgs := []any{}
	fwCond := sc.SQL("library_id", &fwArgs)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(framework_version,''),'(未标注)') k, COUNT(*) c
		FROM scan_batches WHERE deleted_at IS NULL`+fwCond+` GROUP BY k ORDER BY c DESC`, fwArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var it StatItem
		if err := rows.Scan(&it.Key, &it.Count); err != nil {
			return nil, err
		}
		st.ByFramework = append(st.ByFramework, it)
	}
	return st, rows.Err()
}

// ---------- 审计查询 ----------

type AuditRow struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	Action     string `json:"action"`
	EntityType string `json:"entity_type"`
	EntityID   string `json:"entity_id"`
	Detail     string `json:"detail"`
	CreatedAt  int64  `json:"created_at"`
}

// auditSortable 审计列表排序白名单。
var auditSortable = map[string]string{
	"created_at": "created_at", "username": "username", "action": "action",
	"entity_type": "entity_type", "entity_id": "entity_id",
}

// AuditFilter 审计筛选（用户名/动作/实体类型模糊匹配 + 时间范围 Unix 秒）。
type AuditFilter struct {
	Username string
	Action   string
	Entity   string // entity_type
	From, To int64
}

// AuditLog 审计列表（筛选 + 排序白名单，默认 created_at DESC）。
// 配置归档目录后走「主库热数据 + 命中月份归档文件」合并查询（未填 from 默认只查热窗口），未配置走原单库查询。
func (s *Store) AuditLog(ctx context.Context, limit int, sort string, desc bool, f AuditFilter) ([]AuditRow, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	col, ok := auditSortable[sort]
	if !ok {
		col = "created_at"
		desc = true
	}
	dir := "ASC"
	if desc {
		dir = "DESC"
	}
	if s.auditArchiveDir != "" {
		return s.queryAuditMerged(ctx, limit, col, dir, f, time.Now())
	}
	cond := `1=1`
	args := []any{}
	if f.Username != "" {
		cond += ` AND username LIKE ?`
		args = append(args, "%"+f.Username+"%")
	}
	if f.Action != "" {
		cond += ` AND action LIKE ?`
		args = append(args, "%"+f.Action+"%")
	}
	if f.Entity != "" {
		cond += ` AND entity_type = ?`
		args = append(args, f.Entity)
	}
	if f.From > 0 {
		cond += ` AND created_at >= ?`
		args = append(args, f.From)
	}
	if f.To > 0 {
		cond += ` AND created_at <= ?`
		args = append(args, f.To)
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id,COALESCE(username,''),COALESCE(action,''),COALESCE(entity_type,''),COALESCE(entity_id,''),COALESCE(detail,''),created_at
		FROM audit_log WHERE `+cond+` ORDER BY `+col+` `+dir+`, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditRow{}
	for rows.Next() {
		var r AuditRow
		if err := rows.Scan(&r.ID, &r.Username, &r.Action, &r.EntityType, &r.EntityID, &r.Detail, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PurgeAuditBefore 物理删除 created_at < before(Unix 秒)的审计记录，返回删除条数。
func (s *Store) PurgeAuditBefore(ctx context.Context, before int64) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM audit_log WHERE created_at < ?`, before)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// AutoRegisterLibrary 自动发现注册库（upstream 可空待人工补标；已存在同私仓 URL 则跳过）。
// 墓碑守卫：同仓同包的库曾被管理员删除（软删）时不再自动复活（与 AutoRegisterBatch 同口径，
// 墓碑匹配键对齐唯一索引 uq_libraries_repo_pkg：私仓 URL + 包名（包名经 COALESCE 归一后参与唯一性）。
// 返回 created=true 表示新登记。
func (s *Store) AutoRegisterLibrary(ctx context.Context, name, privateURL, upstreamURL, projectType, tags, pkg string) (string, bool, error) {
	var existID string
	err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM libraries WHERE private_repo_url=? AND COALESCE(pkg,'')=COALESCE(?,'') AND deleted_at IS NULL`, privateURL, nz(pkg)).Scan(&existID)
	if err == nil {
		return existID, false, nil
	}
	if err != sql.ErrNoRows {
		return "", false, err
	}
	// 软删墓碑存在 → 保持已删除，不重新注册
	var tomb string
	err = s.DB.QueryRowContext(ctx,
		`SELECT id FROM libraries WHERE private_repo_url=? AND COALESCE(pkg,'')=COALESCE(?,'') AND deleted_at IS NOT NULL LIMIT 1`, privateURL, nz(pkg)).Scan(&tomb)
	if err == nil {
		return "", false, nil
	}
	if err != sql.ErrNoRows {
		return "", false, err
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,project_type,tags,pkg,created_by,auto_registered)
		VALUES(?,?,?,?,?,?,?,'auto',1)`,
		id, name, privateURL, upstreamURL, nz(projectType), nz(tags), nz(pkg)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", false, nil // 并发/软删残留，视为已存在
		}
		return "", false, err
	}
	return id, true, nil
}

// SetBatchProductPath 落库自动探测的产物根前缀（不清 auto_registered）。
func (s *Store) SetBatchProductPath(ctx context.Context, batchID, productPath string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE scan_batches SET product_path=? WHERE id=?`, nz(productPath), batchID)
	return err
}

// SetBatchPushedByIfEmpty 回填批次推送人（只在空值时写，人工编辑过的值不覆盖）。
func (s *Store) SetBatchPushedByIfEmpty(ctx context.Context, batchID, pushedBy string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE scan_batches SET pushed_by=? WHERE id=? AND (pushed_by IS NULL OR pushed_by='')`, nz(pushedBy), batchID)
	return err
}

// AutoRegisterBatch 自动发现注册批次（best-effort 标注版本/日期/基础分支，待人工确认）。已存在同分支则跳过。
// 墓碑守卫：同分支批次曾被管理员删除（软删）时不再自动复活（2026-10-19，防 pr/fix-datetimepicker 类批次删了又回）。
func (s *Store) AutoRegisterBatch(ctx context.Context, libraryID, branch, frameworkVersion, batchDate, baseBranch, productPath string) (bool, error) {
	var exist string
	err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM scan_batches WHERE library_id=? AND branch_name=? AND deleted_at IS NULL`, libraryID, branch).Scan(&exist)
	if err == nil {
		return false, nil
	}
	if err != sql.ErrNoRows {
		return false, err
	}
	// 软删墓碑存在 → 保持已删除，不重新注册
	var tomb string
	err = s.DB.QueryRowContext(ctx,
		`SELECT id FROM scan_batches WHERE library_id=? AND branch_name=? AND deleted_at IS NOT NULL LIMIT 1`, libraryID, branch).Scan(&tomb)
	if err == nil {
		return false, nil
	}
	if err != sql.ErrNoRows {
		return false, err
	}
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO scan_batches(id,library_id,branch_name,framework_version,batch_date,base_branch,product_path,created_by,sync_status,auto_registered)
		VALUES(?,?,?,?,?,?,?,'auto','pending',1)`,
		newID(), libraryID, branch, nz(frameworkVersion), nz(batchDate), nz(baseBranch), nz(productPath)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// BackfillAutoBatchMeta 回填未确认自动批次的版本/基础分支（规则修正后重算；仅 auto_registered=1 的行，人工确认过的不动）。
func (s *Store) BackfillAutoBatchMeta(ctx context.Context, batchID, frameworkVersion, baseBranch string) error {
	_, err := s.DB.ExecContext(ctx, `
		UPDATE scan_batches SET framework_version=?, base_branch=COALESCE(NULLIF(?,''),base_branch)
		WHERE id=? AND auto_registered=1 AND deleted_at IS NULL`,
		nz(frameworkVersion), baseBranch, batchID)
	return err
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
