// Package exporttask 以单 worker 流式生成图片附件 ZIP；任务状态由 SQLite 持久化。
package exporttask

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"scanfix/internal/store"
)

// ImageXLSXBuilder 由 API 层注入，复用既有 Excel 表头和行数据，在后台生成含图片工作簿。
type ImageXLSXBuilder func(ctx context.Context, dest, source string, f store.ExportFilter, attachments []store.ExportAttachment) (string, error)

// Worker 全局串行打包，避免多个大导出同时占用内存、CPU 和磁盘。
type Worker struct {
	st          *store.Store
	dir         string
	wake        chan struct{}
	timeout     time.Duration
	XLSXBuilder ImageXLSXBuilder

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
}

func New(st *store.Store, dbPath string) *Worker {
	return &Worker{
		st: st, dir: filepath.Join(filepath.Dir(dbPath), "exports"), timeout: 30 * time.Minute,
		wake: make(chan struct{}, 1), cancels: map[string]context.CancelFunc{},
	}
}

// Start 恢复中断任务、清理临时文件，并启动队列与周期过期清理。
func (w *Worker) Start(ctx context.Context) {
	if err := os.MkdirAll(w.dir, 0o750); err != nil {
		slog.Error("创建导出目录失败", "err", err)
		return
	}
	if err := w.st.RecoverExportTasks(ctx); err != nil {
		slog.Error("恢复导出任务失败", "err", err)
	}
	if matches, err := filepath.Glob(filepath.Join(w.dir, "*.tmp")); err == nil {
		for _, p := range matches {
			_ = os.Remove(p)
		}
	}
	w.CleanupExpired(ctx)
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.CleanupExpired(ctx)
			case <-w.wake:
			}
			for {
				if ctx.Err() != nil {
					return
				}
				done, err := w.RunOnce(ctx)
				if err != nil {
					slog.Error("附件导出任务失败", "err", err)
				}
				if !done {
					break
				}
			}
		}
	}()
	// 启动恢复/历史 queued 任务立即排空，不等首轮 15 分钟清理 ticker。
	w.Notify()
}

// Notify 唤醒 worker；容量为 1，重复创建不会堆积信号。
func (w *Worker) Notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// CleanupExpired 删除到期产物，任务记录保留为已过期。
func (w *Worker) CleanupExpired(ctx context.Context) {
	paths, err := w.st.ExpireExportTasks(ctx, time.Now().Unix())
	if err != nil {
		slog.Error("清理过期导出失败", "err", err)
		return
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			slog.Warn("删除过期附件包失败", "err", err)
		}
	}
}

// HasSpace 新任务至少保留 256MB 余量，避免 ZIP 写满系统盘。
func (w *Worker) HasSpace(need int64) error {
	if err := os.MkdirAll(w.dir, 0o750); err != nil {
		return err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(w.dir, &st); err != nil {
		return err
	}
	avail := int64(st.Bavail) * int64(st.Bsize)
	if need > 0 && avail < need+256*1024*1024 {
		return fmt.Errorf("服务器剩余空间不足，无法创建附件导出任务")
	}
	return nil
}

// RunOnce 认领并执行一个任务；done=false 表示当前没有排队任务。
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	t, err := w.st.ClaimNextExportTask(ctx)
	if err != nil || t == nil {
		return false, err
	}
	taskCtx, cancel := context.WithTimeout(ctx, w.timeout)
	w.mu.Lock()
	w.cancels[t.ID] = cancel
	w.mu.Unlock()
	defer func() {
		cancel()
		w.mu.Lock()
		delete(w.cancels, t.ID)
		w.mu.Unlock()
	}()
	err = w.run(taskCtx, t)
	if taskCtx.Err() == context.DeadlineExceeded {
		// 超时是可重试失败，不能走用户取消/服务关闭的“保留 running”路径。
		uerr := w.st.FinishExportTask(context.Background(), t.ID, "failed", "", "", 0, nil, "打包超时，请重试")
		if uerr != nil && !errors.Is(uerr, sql.ErrNoRows) {
			return true, uerr
		}
		if uerr == nil { // 已成功提交的任务不补失败审计。
			w.st.Audit(context.Background(), t.RequestedBy, "export_task_failed", "export_task", t.ID, map[string]string{"reason": "timeout"})
		}
		if errors.Is(uerr, sql.ErrNoRows) {
			return true, nil
		}
		return true, context.DeadlineExceeded
	}
	if err != nil && (taskCtx.Err() != nil || err == errTaskCanceled) {
		return true, nil
	}
	return true, err
}

var errTaskCanceled = fmt.Errorf("任务已取消")

// Cancel 取消数据库状态；运行中任务再发 context 信号。
func (w *Worker) Cancel(ctx context.Context, id, username string, admin bool) error {
	running, err := w.st.CancelExportTask(ctx, id, username, admin)
	if err != nil {
		return err
	}
	if running {
		w.mu.Lock()
		if cancel := w.cancels[id]; cancel != nil {
			cancel()
		}
		w.mu.Unlock()
	}
	return nil
}

func (w *Worker) run(ctx context.Context, t *store.ExportTask) error {
	fail := func(err error) error {
		if err == context.Canceled || err == context.DeadlineExceeded || err == errTaskCanceled {
			return err
		}
		slog.Error("附件打包失败", "task_id", t.ID, "err", err)
		if uerr := w.st.FinishExportTask(context.Background(), t.ID, "failed", "", "", 0, nil, "打包失败："+err.Error()); uerr != nil {
			return uerr
		}
		w.st.Audit(context.Background(), t.RequestedBy, "export_task_failed", "export_task", t.ID, nil)
		return err
	}
	f, err := t.Filter()
	if err != nil {
		return fail(err)
	}
	entries, err := w.st.ExportAttachmentList(ctx, t.SourceType, f)
	if err != nil {
		return fail(err)
	}
	if len(entries) == 0 {
		return fail(fmt.Errorf("当前范围内已无存活图片附件"))
	}
	var totalBytes int64
	for _, a := range entries {
		totalBytes += a.Size
	}
	if err := w.st.UpdateExportTaskProgress(ctx, t.ID, 0, len(entries), totalBytes); err != nil {
		return fail(err)
	}
	if t.OutputType == store.ExportOutputXLSX {
		return w.runXLSX(ctx, t, f, entries, fail)
	}
	if err := os.MkdirAll(w.dir, 0o750); err != nil {
		return fail(err)
	}
	tmp := filepath.Join(w.dir, t.ID+".tmp")
	final := filepath.Join(w.dir, t.ID+".zip")
	_ = os.Remove(tmp)
	defer os.Remove(tmp)
	fh, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(err)
	}
	zw := zip.NewWriter(fh)
	closed := false
	defer func() {
		if !closed {
			_ = zw.Close()
			_ = fh.Close()
		}
	}()

	manifestRows := [][]string{{"库名", "库ID", "批次ID", "批次分支", "条目类型", "条目ID", "用例编号", "附件ID", "原始文件名", "ZIP相对路径", "上传人", "上传时间", "原文件字节数", "错误"}}
	libDirs := map[string]string{}
	usedLibDirs := map[string]bool{}
	packed, missing := 0, 0
	for i, a := range entries {
		if err := w.checkCanceled(ctx, t.ID); err != nil {
			return fail(err)
		}
		zipPath, errText := w.packOne(zw, a, i+1, libDirs, usedLibDirs)
		if errText != "" {
			missing++
		} else {
			packed++
		}
		manifestRows = append(manifestRows, []string{
			csvSafe(a.LibraryName), a.LibraryID, a.BatchID, csvSafe(a.BranchName), ownerLabel(a.OwnerType), a.OwnerID,
			csvSafe(a.CaseKey), a.ID, csvSafe(a.OriginalName), csvSafe(zipPath), csvSafe(a.CreatedBy),
			time.Unix(a.CreatedAt, 0).Format("2006-01-02 15:04:05"), fmt.Sprint(a.Size), csvSafe(errText),
		})
		processed := i + 1
		if processed%20 == 0 || processed == len(entries) {
			if err := w.st.UpdateExportTaskProgress(ctx, t.ID, processed, len(entries), totalBytes); err != nil {
				return fail(err)
			}
		}
	}
	// manifest 最后一次性写入；ZIP 不允许多个 entry 交替写，图片打包后不可再 flush 旧 entry。
	manifest, err := zw.CreateHeader(&zip.FileHeader{Name: "attachment-manifest.csv", Method: zip.Store})
	if err != nil {
		return fail(err)
	}
	if _, err := manifest.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return fail(err)
	}
	cw := csv.NewWriter(manifest)
	if err := cw.WriteAll(manifestRows); err != nil {
		return fail(err)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return fail(err)
	}
	if err := zw.Close(); err != nil {
		closed = true
		_ = fh.Close()
		return fail(err)
	}
	if err := fh.Close(); err != nil {
		closed = true
		return fail(err)
	}
	closed = true
	if packed == 0 {
		return fail(fmt.Errorf("全部 %d 个附件读取失败", missing))
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	st, err := os.Stat(final)
	if err != nil {
		return fail(err)
	}
	result, _ := json.Marshal(map[string]any{"packed_files": packed, "missing_files": missing, "total_files": len(entries)})
	subject := t.Name
	if subject == "" {
		subject = store.ExportSourceLabel(t.SourceType)
	}
	// 与 Excel 一致：scanfix-<导出主题（含库/批次）>-<日期>-<时分>.zip，下载后可直接辨认范围。
	name := fmt.Sprintf("scanfix-%s-%s.zip", safeExportFilePart(subject), time.Now().Format("20060102-1504"))
	if err := w.st.FinishExportTask(ctx, t.ID, "succeeded", final, name, st.Size(), result, ""); err != nil {
		_ = os.Remove(final)
		return fail(err)
	}
	return nil
}

func (w *Worker) runXLSX(ctx context.Context, t *store.ExportTask, f store.ExportFilter, entries []store.ExportAttachment, fail func(error) error) error {
	if w.XLSXBuilder == nil {
		return fail(fmt.Errorf("含图片表格生成器未配置"))
	}
	if err := os.MkdirAll(w.dir, 0o750); err != nil {
		return fail(err)
	}
	tmp := filepath.Join(w.dir, t.ID+".tmp")
	final := filepath.Join(w.dir, t.ID+".xlsx")
	_ = os.Remove(tmp)
	defer os.Remove(tmp)
	name, err := w.XLSXBuilder(ctx, tmp, t.SourceType, f, entries)
	if err != nil {
		return fail(err)
	}
	if err := w.checkCanceled(ctx, t.ID); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	st, err := os.Stat(final)
	if err != nil {
		return fail(err)
	}
	if name == "" {
		subject := t.Name
		if subject == "" {
			subject = store.ExportSourceLabel(t.SourceType)
		}
		name = fmt.Sprintf("scanfix-%s-含图片-%s.xlsx", safeExportFilePart(subject), time.Now().Format("20060102-1504"))
	}
	result, _ := json.Marshal(map[string]any{"packed_files": len(entries), "missing_files": 0, "total_files": len(entries)})
	if err := w.st.UpdateExportTaskProgress(ctx, t.ID, len(entries), len(entries), t.TotalBytes); err != nil {
		_ = os.Remove(final)
		return fail(err)
	}
	if err := w.st.FinishExportTask(ctx, t.ID, "succeeded", final, name, st.Size(), result, ""); err != nil {
		_ = os.Remove(final)
		return fail(err)
	}
	return nil
}

func (w *Worker) checkCanceled(ctx context.Context, id string) error {
	if ctx.Err() != nil {
		return errTaskCanceled
	}
	status, err := w.st.ExportTaskStatus(ctx, id)
	if err != nil {
		return err
	}
	if status != "running" {
		return errTaskCanceled
	}
	return nil
}

func (w *Worker) packOne(zw *zip.Writer, a store.ExportAttachment, seq int, libDirs map[string]string, used map[string]bool) (path, errText string) {
	libDir := libDirs[a.LibraryID]
	if libDir == "" {
		libDir = safeZipPart(a.LibraryName, "未命名库")
		if used[libDir] {
			libDir += "~" + shortID(a.LibraryID)
		}
		used[libDir] = true
		libDirs[a.LibraryID] = libDir
	}
	path = strings.Join([]string{libDir, safeZipPart(a.BranchName, "未命名批次"), ownerLabel(a.OwnerType),
		safeZipPart(a.CaseKey, shortID(a.OwnerID)), fmt.Sprintf("%02d-%s", seq, safeZipPart(a.OriginalName, "image"))}, "/")
	src, err := os.Open(store.AttachmentPath(a.Filename))
	if err != nil {
		return path, "源文件不可读"
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return path, "源文件状态读取失败"
	}
	h := &zip.FileHeader{Name: path, Method: zip.Store, Modified: time.Unix(a.CreatedAt, 0)}
	h.UncompressedSize64 = uint64(st.Size())
	dst, err := zw.CreateHeader(h)
	if err != nil {
		return path, "ZIP 写入失败：" + err.Error()
	}
	if _, err := io.Copy(dst, src); err != nil {
		return path, "文件读取失败：" + err.Error()
	}
	return path, ""
}

func ownerLabel(ownerType string) string {
	switch ownerType {
	case "blackbox_case":
		return "黑盒用例"
	case "whitebox_demo":
		return "白盒Demo"
	case "graybox_case":
		return "灰盒用例"
	}
	return safeZipPart(ownerType, "其他")
}

func shortID(id string) string {
	id = strings.ReplaceAll(id, "-", "")
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// safeZipPart 仅净化 ZIP 内部名称，不用于拼接服务器文件系统路径。
func safeZipPart(s, fallback string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\\:*?"<>|`, r) {
			return '-'
		}
		return r
	}, strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "..", "-")
	s = strings.Trim(s, " .-")
	r := []rune(s)
	if len(r) > 120 {
		s = string(r[:120])
	}
	if s == "" {
		return fallback
	}
	// Windows 保留设备名（含带扩展名形式）在解压端不可创建，统一加下划线。
	base := strings.ToUpper(strings.SplitN(s, ".", 2)[0])
	if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" ||
		(len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9') {
		s = "_" + s
	}
	return s
}

// safeExportFilePart 与 Excel 文件名口径一致：中英文/数字/.-_ 保留，其余转 -。
func safeExportFilePart(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
}

func csvSafe(s string) string {
	if s != "" && (strings.ContainsRune("=+-@\t", rune(s[0]))) {
		return "'" + s
	}
	return s
}
