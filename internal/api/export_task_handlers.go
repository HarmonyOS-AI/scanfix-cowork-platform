// 图片附件异步导出 API：预检、任务 CRUD、下载；Excel 导出仍在 export_handlers.go。
package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"scanfix/internal/auth"
	"scanfix/internal/exporttask"
	"scanfix/internal/store"
)

// SetExportWorker 注入单例附件 worker；main 启动时设置并 Start。
func (s *Server) SetExportWorker(w *exporttask.Worker) { s.exporter = w }

// exportTaskInput 与 GET 预检/Excel 使用相同筛选字段。
type exportTaskInput struct {
	Source     string `json:"source"`
	OutputType string `json:"output_type"` // zip=附件包（默认）；xlsx=含图片 Excel
	BatchID    string `json:"batch_id"`
	LibraryID  string `json:"library_id"`
	Vendor     string `json:"vendor"`
}

func exportTaskInputFromQuery(r *http.Request) exportTaskInput {
	return exportTaskInput{Source: r.URL.Query().Get("source"), BatchID: r.URL.Query().Get("batch_id"),
		LibraryID: r.URL.Query().Get("library_id"), Vendor: r.URL.Query().Get("vendor")}
}

// prepareAttachmentExport 统一可见范围、批次归属、预检和任务名称。
func (s *Server) prepareAttachmentExport(r *http.Request, in exportTaskInput) (store.ExportFilter, store.ExportPreflight, string, error) {
	status := 400
	if !store.ValidExportSource(in.Source) {
		return store.ExportFilter{}, store.ExportPreflight{}, "", &exportRequestError{status, "source 必须为 batch/blackbox/demo/graybox"}
	}
	if in.Source == "batch" && strings.TrimSpace(in.BatchID) == "" {
		return store.ExportFilter{}, store.ExportPreflight{}, "", &exportRequestError{status, "批次全量导出必须指定 batch_id"}
	}
	id := auth.FromContext(r.Context())
	sc, err := s.visibleScope(r.Context(), id)
	if err != nil {
		return store.ExportFilter{}, store.ExportPreflight{}, "", err
	}
	f := store.ExportFilter{BatchID: strings.TrimSpace(in.BatchID), LibraryID: strings.TrimSpace(in.LibraryID), Vendor: strings.TrimSpace(in.Vendor), Scope: sc}
	name := store.ExportSourceLabel(in.Source)
	if f.BatchID != "" {
		libID, err := s.st.BatchLibraryID(r.Context(), f.BatchID)
		if err != nil {
			return f, store.ExportPreflight{}, "", err
		}
		if libID == "" {
			return f, store.ExportPreflight{}, "", &exportRequestError{404, "批次不存在"}
		}
		vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID)
		if err != nil {
			return f, store.ExportPreflight{}, "", err
		}
		if !libVisible(id, vendorID) {
			s.denyAudit(r, id, "read", libID, "scan_batch", f.BatchID)
			return f, store.ExportPreflight{}, "", &exportRequestError{404, "批次不存在"}
		}
		if lib, err := s.st.GetLibrary(r.Context(), libID); err == nil && lib != nil {
			name += "-" + lib.Name
		}
		if b, err := s.st.GetBatch(r.Context(), f.BatchID); err == nil && b != nil {
			name += "-" + b.BranchName
		}
	} else if f.LibraryID != "" {
		lib, err := s.st.GetLibrary(r.Context(), f.LibraryID)
		if err != nil {
			return f, store.ExportPreflight{}, "", err
		}
		if lib == nil || !libVisible(id, lib.VendorID) {
			if lib != nil {
				s.denyAudit(r, id, "read", lib.ID, "library", lib.ID)
			}
			return f, store.ExportPreflight{}, "", &exportRequestError{404, "库不存在"}
		}
		name += "-" + lib.Name
	}
	p, err := s.st.PreflightExportAttachments(r.Context(), in.Source, f)
	return f, p, name, err
}

type exportRequestError struct {
	status  int
	message string
}

func (e *exportRequestError) Error() string { return e.message }

func writeExportRequestError(w http.ResponseWriter, err error) {
	var re *exportRequestError
	if errors.As(err, &re) {
		writeErr(w, re.status, re.message)
		return
	}
	writeErr(w, 500, err.Error())
}

// exportPreflight GET /api/export/preflight?source=&batch_id=&library_id=&vendor=
func (s *Server) exportPreflight(w http.ResponseWriter, r *http.Request) {
	_, p, name, err := s.prepareAttachmentExport(r, exportTaskInputFromQuery(r))
	if err != nil {
		writeExportRequestError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": p.Items, "files": p.Files, "bytes": p.Bytes, "name": name})
}

// createExportTask POST /api/export-tasks {source,batch_id,library_id,vendor}
func (s *Server) createExportTask(w http.ResponseWriter, r *http.Request) {
	if s.exporter == nil {
		writeErr(w, 503, "导出服务未启用")
		return
	}
	var in exportTaskInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&in); err != nil {
		writeErr(w, 400, "请求 JSON 无效")
		return
	}
	if in.OutputType == "" {
		in.OutputType = store.ExportOutputZIP
	}
	if in.OutputType != store.ExportOutputZIP && in.OutputType != store.ExportOutputXLSX {
		writeErr(w, 400, "output_type 必须为 zip 或 xlsx")
		return
	}
	f, p, name, err := s.prepareAttachmentExport(r, in)
	if err != nil {
		writeExportRequestError(w, err)
		return
	}
	if p.Files == 0 {
		writeErr(w, 400, store.ErrExportNoImages.Error())
		return
	}
	if err := s.exporter.HasSpace(p.Bytes); err != nil {
		writeErr(w, 507, err.Error())
		return
	}
	fj, _ := json.Marshal(f)
	sj, _ := json.Marshal(f.Scope)
	id := auth.FromContext(r.Context())
	if in.OutputType == store.ExportOutputXLSX {
		name += "-含图片"
	}
	t := &store.ExportTask{SourceType: in.Source, OutputType: in.OutputType, Name: name, FilterJSON: string(fj), ScopeJSON: string(sj),
		RequestedBy: id.Username, TotalFiles: p.Files, TotalBytes: p.Bytes}
	if err := s.st.CreateExportTask(r.Context(), t); err != nil {
		if errors.Is(err, store.ErrExportTaskLimit) {
			writeErr(w, 429, err.Error())
		} else {
			writeErr(w, 500, err.Error())
		}
		return
	}
	s.st.Audit(r.Context(), id.Username, "export_task_create", "export_task", t.ID,
		map[string]any{"source": in.Source, "output_type": in.OutputType, "filter": f, "files": p.Files, "bytes": p.Bytes})
	s.exporter.Notify()
	writeJSON(w, 202, t)
}

// listExportTasks GET /api/export-tasks?all=1（all 仅 admin）。
func (s *Server) listExportTasks(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	all := r.URL.Query().Get("all") == "1" && id.IsAdmin()
	items, err := s.st.ListExportTasks(r.Context(), id.Username, all)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	ready, err := s.st.CountReadyExportTasks(r.Context(), id.Username)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "can_view_all": id.IsAdmin(), "ready": ready})
}

// ownedExportTask 跨用户统一 404，不泄露任务存在性。
func (s *Server) ownedExportTask(r *http.Request) (*store.ExportTask, *auth.Identity, bool, error) {
	id := auth.FromContext(r.Context())
	t, err := s.st.GetExportTask(r.Context(), r.PathValue("id"))
	if err != nil || t == nil {
		return nil, id, false, err
	}
	owned := store.ExportTaskOwned(t, id.Username, id.IsAdmin())
	if !owned {
		s.denyAudit(r, id, "manage", "", "export_task", t.ID)
	}
	return t, id, owned, nil
}

func (s *Server) getExportTask(w http.ResponseWriter, r *http.Request) {
	t, _, ok, err := s.ownedExportTask(r)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "导出任务不存在")
		return
	}
	writeJSON(w, 200, t)
}

// scopeStillAllows 下载时重验当前可见范围：当前范围必须覆盖创建时快照。
func scopeStillAllows(current, saved store.LibScope) bool {
	if !current.Scoped {
		return true
	}
	if !saved.Scoped {
		return false
	}
	allow := map[string]bool{}
	for _, id := range current.IDs {
		allow[id] = true
	}
	for _, id := range saved.IDs {
		if !allow[id] {
			return false
		}
	}
	return true
}

func (s *Server) downloadExportTask(w http.ResponseWriter, r *http.Request) {
	t, id, ok, err := s.ownedExportTask(r)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "导出任务不存在")
		return
	}
	f, err := t.Filter()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	current, err := s.visibleScope(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !scopeStillAllows(current, f.Scope) {
		writeErr(w, 403, "当前账号已无权下载此附件包")
		return
	}
	if t.Status == "succeeded" && t.ExpiresAt > 0 && t.ExpiresAt <= time.Now().Unix() {
		// 周期清理是主路径；这里仅提示过期，文件由 sweeper 删除。
		writeErr(w, 410, "附件包已过期，请重新导出")
		return
	}
	if t.Status != "succeeded" || t.FilePath == "" {
		messages := map[string]string{"failed": "附件打包失败，请先重试", "canceled": "任务已取消", "expired": "附件包已过期，请重新导出"}
		msg := messages[t.Status]
		if msg == "" {
			msg = "附件包尚未生成"
		}
		writeErr(w, 409, msg)
		return
	}
	if _, err := os.Stat(t.FilePath); err != nil {
		writeErr(w, 410, "附件文件不存在或已清理，请重新导出")
		return
	}
	// 仅任务本人下载清除本人的提醒；admin 代下载不改变创建人的未读状态。
	if id.Username == t.RequestedBy {
		if err := s.st.MarkExportTaskDownloaded(r.Context(), t.ID); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	contentType, fallback := "application/zip", "scanfix-attachments.zip"
	if t.OutputType == store.ExportOutputXLSX {
		contentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		fallback = "scanfix-images.xlsx"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", fallback, url.PathEscape(t.FileName)))
	s.st.Audit(r.Context(), id.Username, "export_task_download", "export_task", t.ID, map[string]string{"file_name": t.FileName})
	http.ServeFile(w, r, t.FilePath)
}

func (s *Server) cancelExportTask(w http.ResponseWriter, r *http.Request) {
	t, id, ok, err := s.ownedExportTask(r)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "导出任务不存在")
		return
	}
	if t.Status != "queued" && t.Status != "running" {
		writeErr(w, 409, "仅排队中或打包中的任务可以取消")
		return
	}
	if s.exporter == nil {
		writeErr(w, 503, "导出服务未启用")
		return
	}
	if err := s.exporter.Cancel(r.Context(), t.ID, id.Username, id.IsAdmin()); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "export_task_cancel", "export_task", t.ID, t.Status)
	writeJSON(w, 200, map[string]string{"status": "canceled"})
}

func (s *Server) retryExportTask(w http.ResponseWriter, r *http.Request) {
	t, id, ok, err := s.ownedExportTask(r)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "导出任务不存在")
		return
	}
	if s.exporter == nil {
		writeErr(w, 503, "导出服务未启用")
		return
	}
	if err := s.st.RetryExportTask(r.Context(), t.ID, id.Username, id.IsAdmin()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, 409, "仅失败任务可以重试")
		} else {
			writeErr(w, 500, err.Error())
		}
		return
	}
	s.exporter.Notify()
	s.st.Audit(r.Context(), id.Username, "export_task_retry", "export_task", t.ID, nil)
	writeJSON(w, 200, map[string]string{"status": "queued"})
}

func (s *Server) deleteExportTask(w http.ResponseWriter, r *http.Request) {
	t, id, ok, err := s.ownedExportTask(r)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "导出任务不存在")
		return
	}
	path, err := s.st.DeleteExportTask(r.Context(), t.ID, id.Username, id.IsAdmin())
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	if path != "" {
		_ = os.Remove(path)
	}
	s.st.Audit(r.Context(), id.Username, "export_task_delete", "export_task", t.ID, nil)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
