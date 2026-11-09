// 图片附件异步导出：任务持久化、预检和 ZIP 所需的附件元数据查询。
// 任务快照完整保存 ExportFilter（含 LibScope.Scoped），worker 不重新推导权限。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrExportTaskLimit = errors.New("进行中或排队中的导出任务已达 3 个，请稍后再试")
	ErrExportNoImages  = errors.New("当前导出范围没有图片附件")
)

const (
	ExportOutputZIP  = "zip"
	ExportOutputXLSX = "xlsx"
)

// ExportTask 一个图片附件 ZIP 或含图片 Excel 任务。FilePath/FilterJSON/ScopeJSON 仅服务端使用。
type ExportTask struct {
	ID             string          `json:"id"`
	Kind           string          `json:"kind"`
	OutputType     string          `json:"output_type"`
	Status         string          `json:"status"`
	SourceType     string          `json:"source_type"`
	Name           string          `json:"name"`
	FilterJSON     string          `json:"-"`
	ScopeJSON      string          `json:"-"`
	RequestedBy    string          `json:"requested_by"`
	TotalFiles     int             `json:"total_files"`
	TotalBytes     int64           `json:"total_bytes"`
	ProcessedFiles int             `json:"processed_files"`
	FilePath       string          `json:"-"`
	FileName       string          `json:"file_name"`
	FileSize       int64           `json:"file_size"`
	Error          string          `json:"error"`
	Result         json.RawMessage `json:"result"`
	CreatedAt      int64           `json:"created_at"`
	StartedAt      int64           `json:"started_at"`
	FinishedAt     int64           `json:"finished_at"`
	ExpiresAt      int64           `json:"expires_at"`
	DownloadedAt   int64           `json:"downloaded_at"`
	UpdatedAt      int64           `json:"updated_at"`
}

// Filter 恢复创建时筛选快照。空/损坏快照 fail-closed，绝不退化为全量。
func (t *ExportTask) Filter() (ExportFilter, error) {
	var f ExportFilter
	if err := json.Unmarshal([]byte(t.FilterJSON), &f); err != nil {
		return f, fmt.Errorf("任务筛选快照无效: %w", err)
	}
	var sc LibScope
	if err := json.Unmarshal([]byte(t.ScopeJSON), &sc); err != nil {
		return f, fmt.Errorf("任务权限快照无效: %w", err)
	}
	f.Scope = sc
	return f, nil
}

// ExportPreflight 当前筛选下的条目、存活图片和原始大小。
type ExportPreflight struct {
	Items int   `json:"items"`
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// ExportAttachment ZIP 单文件元数据；源文件路径只在 worker 内由 Filename 推导。
type ExportAttachment struct {
	ID           string
	OwnerType    string
	OwnerID      string
	Filename     string
	OriginalName string
	Size         int64
	CreatedBy    string
	CreatedAt    int64
	LibraryID    string
	LibraryName  string
	BatchID      string
	BranchName   string
	CaseKey      string
}

var exportSources = map[string][]struct {
	typ       CaseType
	table     string
	ownerType string
	label     string
}{
	"blackbox": {{CaseBlackbox, "blackbox_cases", "blackbox_case", "黑盒用例"}},
	"demo":     {{CaseDemo, "whitebox_demos", "whitebox_demo", "白盒Demo"}},
	"graybox":  {{CaseGraybox, "graybox_cases", "graybox_case", "灰盒用例"}},
	"batch": {
		{CaseDemo, "whitebox_demos", "whitebox_demo", "白盒Demo"},
		{CaseBlackbox, "blackbox_cases", "blackbox_case", "黑盒用例"},
		{CaseGraybox, "graybox_cases", "graybox_case", "灰盒用例"},
	},
}

// ValidExportSource 一期仅支持原本会嵌图的四类导出。
func ValidExportSource(source string) bool { _, ok := exportSources[source]; return ok }

// ExportSourceLabel 任务/界面中文名。
func ExportSourceLabel(source string) string {
	switch source {
	case "batch":
		return "批次全量"
	case "blackbox":
		return "黑盒用例"
	case "demo":
		return "白盒Demo"
	case "graybox":
		return "灰盒用例"
	}
	return source
}

// PreflightExportAttachments 只查元数据，不打开图片文件。
func (s *Store) PreflightExportAttachments(ctx context.Context, source string, f ExportFilter) (ExportPreflight, error) {
	var out ExportPreflight
	sources, ok := exportSources[source]
	if !ok {
		return out, fmt.Errorf("不支持的导出类型 %q", source)
	}
	for _, src := range sources {
		scope, args := f.caseScopeCond()
		//nolint:gosec // table/ownerType 只来自上方固定白名单，筛选值全参数化。
		q := `SELECT COUNT(DISTINCT c.id), COUNT(a.id), COALESCE(SUM(a.size),0)
			FROM ` + src.table + ` c
			JOIN scan_batches b ON b.id=c.batch_id AND b.deleted_at IS NULL
			JOIN libraries l ON l.id=b.library_id AND l.deleted_at IS NULL
			LEFT JOIN attachments a ON a.owner_type=? AND a.owner_id=c.id AND a.deleted_at IS NULL
			WHERE c.deleted_at IS NULL` + scope
		qargs := append([]any{src.ownerType}, args...)
		var p ExportPreflight
		if err := s.DB.QueryRowContext(ctx, q, qargs...).Scan(&p.Items, &p.Files, &p.Bytes); err != nil {
			return out, err
		}
		out.Items += p.Items
		out.Files += p.Files
		out.Bytes += p.Bytes
	}
	return out, nil
}

// ExportAttachmentList 读取执行时仍存活的条目和附件；只读元数据，文件由 worker 流式打开。
func (s *Store) ExportAttachmentList(ctx context.Context, source string, f ExportFilter) ([]ExportAttachment, error) {
	sources, ok := exportSources[source]
	if !ok {
		return nil, fmt.Errorf("不支持的导出类型 %q", source)
	}
	out := []ExportAttachment{}
	for _, src := range sources {
		scope, args := f.caseScopeCond()
		//nolint:gosec // 表名来自固定白名单；筛选参数全部绑定。
		q := `SELECT a.id, a.owner_type, a.owner_id, a.filename, a.original_name, a.size,
		       COALESCE(a.created_by,''), a.created_at,
		       l.id, l.name, b.id, b.branch_name, c.case_key
			FROM ` + src.table + ` c
			JOIN scan_batches b ON b.id=c.batch_id AND b.deleted_at IS NULL
			JOIN libraries l ON l.id=b.library_id AND l.deleted_at IS NULL
			JOIN attachments a ON a.owner_type=? AND a.owner_id=c.id AND a.deleted_at IS NULL
			WHERE c.deleted_at IS NULL` + scope + `
			ORDER BY l.name, b.created_at, c.case_key, a.created_at, a.id`
		qargs := append([]any{src.ownerType}, args...)
		rows, err := s.DB.QueryContext(ctx, q, qargs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a ExportAttachment
			if err := rows.Scan(&a.ID, &a.OwnerType, &a.OwnerID, &a.Filename, &a.OriginalName,
				&a.Size, &a.CreatedBy, &a.CreatedAt, &a.LibraryID, &a.LibraryName,
				&a.BatchID, &a.BranchName, &a.CaseKey); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, a)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

const exportTaskColumns = `id,kind,output_type,status,source_type,name,filter_json,scope_json,requested_by,
	total_files,total_bytes,processed_files,COALESCE(file_path,''),COALESCE(file_name,''),file_size,
	COALESCE(error,''),COALESCE(result_json,''),created_at,COALESCE(started_at,0),COALESCE(finished_at,0),
	COALESCE(expires_at,0),COALESCE(downloaded_at,0),updated_at`

func scanExportTask(row interface{ Scan(...any) error }) (*ExportTask, error) {
	var t ExportTask
	var result string
	err := row.Scan(&t.ID, &t.Kind, &t.OutputType, &t.Status, &t.SourceType, &t.Name, &t.FilterJSON, &t.ScopeJSON,
		&t.RequestedBy, &t.TotalFiles, &t.TotalBytes, &t.ProcessedFiles, &t.FilePath, &t.FileName,
		&t.FileSize, &t.Error, &result, &t.CreatedAt, &t.StartedAt, &t.FinishedAt, &t.ExpiresAt, &t.DownloadedAt, &t.UpdatedAt)
	if result != "" {
		t.Result = json.RawMessage(result)
	}
	return &t, err
}

// CreateExportTask 原子检查本人未完成任务额度并落 queued。
func (s *Store) CreateExportTask(ctx context.Context, t *ExportTask) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM export_tasks
		WHERE requested_by=? AND status IN ('queued','running') AND deleted_at IS NULL`, t.RequestedBy).Scan(&n); err != nil {
		return err
	}
	if n >= 3 {
		return ErrExportTaskLimit
	}
	t.ID = newID()
	t.Kind = "attachment_zip"
	if t.OutputType == "" {
		t.OutputType = ExportOutputZIP
	}
	if t.OutputType != ExportOutputZIP && t.OutputType != ExportOutputXLSX {
		return fmt.Errorf("不支持的导出产物类型 %q", t.OutputType)
	}
	t.Status = "queued"
	now := time.Now().Unix()
	t.CreatedAt, t.UpdatedAt = now, now
	_, err = tx.ExecContext(ctx, `INSERT INTO export_tasks(
		id,kind,output_type,status,source_type,name,filter_json,scope_json,requested_by,total_files,total_bytes,
		processed_files,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,0,?,?)`,
		t.ID, t.Kind, t.OutputType, t.Status, t.SourceType, t.Name, t.FilterJSON, t.ScopeJSON, t.RequestedBy,
		t.TotalFiles, t.TotalBytes, now, now)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// GetExportTask 按 ID 读取（权限由 API 校验）。
func (s *Store) GetExportTask(ctx context.Context, id string) (*ExportTask, error) {
	t, err := scanExportTask(s.DB.QueryRowContext(ctx, `SELECT `+exportTaskColumns+`
		FROM export_tasks WHERE id=? AND deleted_at IS NULL`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// ListExportTasks 本人任务；all 仅由 admin 请求传入。
func (s *Store) ListExportTasks(ctx context.Context, username string, all bool) ([]ExportTask, error) {
	where := `WHERE deleted_at IS NULL`
	args := []any{}
	if !all {
		where += ` AND requested_by=?`
		args = append(args, username)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+exportTaskColumns+` FROM export_tasks `+where+`
		ORDER BY created_at DESC,id DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExportTask{}
	for rows.Next() {
		t, err := scanExportTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ClaimNextExportTask 原子认领最早 queued；并发 worker 也只能认领到一行。
func (s *Store) ClaimNextExportTask(ctx context.Context) (*ExportTask, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM export_tasks
		WHERE status='queued' AND deleted_at IS NULL ORDER BY created_at,id LIMIT 1`).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `UPDATE export_tasks SET status='running',started_at=?,finished_at=NULL,
		error='',processed_files=0,updated_at=? WHERE id=? AND status='queued'`, now, now, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetExportTask(ctx, id)
}

// ExportTaskStatus 轻量状态查询（worker 每文件取消检查）。
func (s *Store) ExportTaskStatus(ctx context.Context, id string) (string, error) {
	var status string
	err := s.DB.QueryRowContext(ctx, `SELECT status FROM export_tasks WHERE id=? AND deleted_at IS NULL`, id).Scan(&status)
	return status, err
}

// UpdateExportTaskProgress 节流更新已处理数和实际总数。
func (s *Store) UpdateExportTaskProgress(ctx context.Context, id string, processed, total int, totalBytes int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET processed_files=?,total_files=?,total_bytes=?,updated_at=?
		WHERE id=? AND status='running'`, processed, total, totalBytes, time.Now().Unix(), id)
	return err
}

// FinishExportTask 成功/失败终态。result 必须是合法 JSON；成功产物已原子发布。
func (s *Store) FinishExportTask(ctx context.Context, id, status, filePath, fileName string, fileSize int64, result json.RawMessage, errText string) error {
	if status != "succeeded" && status != "failed" {
		return fmt.Errorf("非法导出终态 %q", status)
	}
	now := time.Now().Unix()
	var expires any
	if status == "succeeded" {
		expires = now + 7*86400
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET status=?,file_path=?,file_name=?,file_size=?,
		result_json=?,error=?,finished_at=?,expires_at=?,updated_at=? WHERE id=? AND status='running'`,
		status, nz(filePath), nz(fileName), fileSize, nz(string(result)), errText, now, expires, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows // 取消/删除竞态：调用方必须删除未登记的产物，不能静默成功。
	}
	return nil
}

// CancelExportTask 本人/admin 取消 queued/running；返回是否从 running 取消。
func (s *Store) CancelExportTask(ctx context.Context, id, username string, admin bool) (bool, error) {
	t, err := s.GetExportTask(ctx, id)
	if err != nil || t == nil {
		return false, err
	}
	if !admin && t.RequestedBy != username {
		return false, nil
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET status='canceled',finished_at=?,updated_at=?
		WHERE id=? AND status IN ('queued','running')`, time.Now().Unix(), time.Now().Unix(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0 && t.Status == "running", nil
}

// RetryExportTask 失败任务原地重试，保留创建时快照。
func (s *Store) RetryExportTask(ctx context.Context, id, username string, admin bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET status='queued',processed_files=0,error='',result_json=NULL,
		started_at=NULL,finished_at=NULL,expires_at=NULL,downloaded_at=NULL,updated_at=? WHERE id=? AND status='failed' AND deleted_at IS NULL
		AND (? OR requested_by=?)`, time.Now().Unix(), id, admin, username)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteExportTask 软删终态任务，返回需清理的产物路径。
func (s *Store) DeleteExportTask(ctx context.Context, id, username string, admin bool) (string, error) {
	t, err := s.GetExportTask(ctx, id)
	if err != nil || t == nil {
		return "", err
	}
	if !admin && t.RequestedBy != username {
		return "", nil
	}
	if t.Status == "queued" || t.Status == "running" {
		return "", fmt.Errorf("请先取消进行中的任务")
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE export_tasks SET deleted_at=?,updated_at=? WHERE id=?`,
		time.Now().Unix(), time.Now().Unix(), id)
	return t.FilePath, err
}

// RecoverExportTasks 重启后 running 任务回到队列，由 worker 清理临时文件。
func (s *Store) RecoverExportTasks(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET status='queued',started_at=NULL,processed_files=0,
		updated_at=? WHERE status='running' AND deleted_at IS NULL`, time.Now().Unix())
	return err
}

// ExpireExportTasks 到期成功任务转 expired，返回待删文件路径。
func (s *Store) ExpireExportTasks(ctx context.Context, now int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT COALESCE(file_path,'') FROM export_tasks
		WHERE status='succeeded' AND expires_at>0 AND expires_at<=? AND deleted_at IS NULL`, now)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return nil, err
		}
		if p != "" {
			paths = append(paths, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE export_tasks SET status='expired',updated_at=?
		WHERE status='succeeded' AND expires_at>0 AND expires_at<=?`, time.Now().Unix(), now)
	return paths, err
}

// CountReadyExportTasks 导航角标：本人已生成但从未下载的附件包；下载不删除任务，仅清提醒。
func (s *Store) CountReadyExportTasks(ctx context.Context, username string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM export_tasks WHERE requested_by=?
		AND status='succeeded' AND downloaded_at IS NULL AND deleted_at IS NULL`, username).Scan(&n)
	return n, err
}

// MarkExportTaskDownloaded 首次下载时间，重复下载不覆盖，也不改变 7 天过期策略。
func (s *Store) MarkExportTaskDownloaded(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET downloaded_at=? WHERE id=?
		AND status='succeeded' AND downloaded_at IS NULL AND deleted_at IS NULL`, time.Now().Unix(), id)
	return err
}

// ExportTaskOwned 任务归属/404 判定助手。
func ExportTaskOwned(t *ExportTask, username string, admin bool) bool {
	return t != nil && (admin || strings.EqualFold(t.RequestedBy, username))
}

// ExportOrderedCaseIDs 返回与现有 Excel 行顺序一致的用例 ID，供含图片异步 Excel 按行嵌图。
// key 为附件 owner_type；不会把同名 case_key 跨库/跨批次错配。
func (s *Store) ExportOrderedCaseIDs(ctx context.Context, source string, f ExportFilter) (map[string][]string, error) {
	out := map[string][]string{}
	sources, ok := exportSources[source]
	if !ok {
		return nil, fmt.Errorf("不支持的导出类型 %q", source)
	}
	for _, src := range sources {
		var ids []string
		if src.typ == CaseBlackbox {
			scope, args := f.scopeSQL()
			if f.BatchID != "" {
				scope = strings.Replace(scope, "f.batch_id", "c.batch_id", 1)
			}
			rows, err := s.DB.QueryContext(ctx, `SELECT c.id FROM blackbox_cases c
				JOIN scan_batches b ON b.id=c.batch_id AND b.deleted_at IS NULL
				JOIN libraries l ON l.id=b.library_id AND l.deleted_at IS NULL
				WHERE c.deleted_at IS NULL`+scope+` ORDER BY l.name,b.created_at,c.case_key,c.id`, args...)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return nil, err
				}
				ids = append(ids, id)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()
		} else {
			cond, args := `t.batch_id=?`, []any{f.BatchID}
			if source != "batch" {
				scope, scopeArgs := f.caseScopeCond()
				cond = `t.batch_id IN (SELECT b.id FROM scan_batches b JOIN libraries l ON l.id=b.library_id
					WHERE b.deleted_at IS NULL AND l.deleted_at IS NULL` + scope + `)`
				args = scopeArgs
			}
			cases, err := s.queryCases(ctx, string(src.typ), cond, false, false, args...)
			if err != nil {
				return nil, err
			}
			ids = caseIDs(cases)
		}
		out[src.ownerType] = ids
	}
	return out, nil
}
