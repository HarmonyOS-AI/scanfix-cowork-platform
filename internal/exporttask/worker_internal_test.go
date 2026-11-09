package exporttask

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

func newInternalWorker(t *testing.T) (*store.Store, *Worker) {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "app.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	st := store.New(d)
	store.UploadDir = filepath.Join(dir, "uploads")
	if err := os.MkdirAll(store.UploadDir, 0o750); err != nil {
		t.Fatal(err)
	}
	w := New(st, filepath.Join(dir, "app.db"))
	return st, w
}

func seedInternalTask(t *testing.T, st *store.Store) *store.ExportTask {
	t.Helper()
	ctx := context.Background()
	name, repo, up, branch := "lib", "https://gitcode.test/example-scan/a", "https://gitcode.test/EXAMPLE-RN/a", "br"
	lib, err := st.CreateLibrary(ctx, store.LibraryInput{Name: &name, PrivateRepoURL: &repo, UpstreamRepoURL: &up}, "test")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &branch}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO blackbox_cases(id,batch_id,case_key,title) VALUES('c1',?,'F-01','用例')`, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.UploadDir, "a.png"), []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAttachment(ctx, &store.Attachment{OwnerType: "blackbox_case", OwnerID: "c1", Filename: "a.png", OriginalName: "a.png"}); err != nil {
		t.Fatal(err)
	}
	f := store.ExportFilter{BatchID: b.ID}
	fj, _ := json.Marshal(f)
	sj, _ := json.Marshal(f.Scope)
	task := &store.ExportTask{SourceType: "blackbox", FilterJSON: string(fj), ScopeJSON: string(sj), RequestedBy: "tester", TotalFiles: 1}
	if err := st.CreateExportTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestTimeoutBecomesRetryableFailure(t *testing.T) {
	st, w := newInternalWorker(t)
	w.timeout = time.Nanosecond
	task := seedInternalTask(t, st)
	done, err := w.RunOnce(context.Background())
	if !done || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("超时应返回 deadline: done=%v err=%v", done, err)
	}
	got, _ := st.GetExportTask(context.Background(), task.ID)
	if got.Status != "failed" || got.Error != "打包超时，请重试" {
		t.Fatalf("超时必须落可重试失败态: %+v", got)
	}
	if err := st.RetryExportTask(context.Background(), task.ID, "tester", false); err != nil {
		t.Fatalf("超时任务应可重试: %v", err)
	}
}

func TestStartImmediatelyDrainsRecoveredTask(t *testing.T) {
	st, w := newInternalWorker(t)
	task := seedInternalTask(t, st)
	if _, err := st.DB.ExecContext(context.Background(), `UPDATE export_tasks SET status='running' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := st.GetExportTask(context.Background(), task.ID)
		if got.Status == "succeeded" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, _ := st.GetExportTask(context.Background(), task.ID)
	t.Fatalf("启动恢复任务未立即执行: %+v", got)
}

func TestSafeZipPartWindowsReservedNames(t *testing.T) {
	for input, want := range map[string]string{"CON": "_CON", "nul.png": "_nul.png", "COM1": "_COM1", "LPT9.txt": "_LPT9.txt", "COM0": "COM0", "normal": "normal", "../a": "a"} {
		if got := safeZipPart(input, "fallback"); got != want {
			t.Errorf("safeZipPart(%q)=%q, want %q", input, got, want)
		}
	}
}

func TestWorkerCancelRunningTaskKeepsCanceled(t *testing.T) {
	st, w := newInternalWorker(t)
	task := seedInternalTask(t, st)
	claimed, err := st.ClaimNextExportTask(context.Background())
	if err != nil || claimed == nil {
		t.Fatal(err)
	}
	if err := w.Cancel(context.Background(), task.ID, "tester", false); err != nil {
		t.Fatal(err)
	}
	if err := w.run(context.Background(), claimed); !errors.Is(err, errTaskCanceled) {
		t.Fatalf("运行中取消应停止打包: %v", err)
	}
	got, _ := st.GetExportTask(context.Background(), task.ID)
	if got.Status != "canceled" {
		t.Fatalf("取消态不能被 failed/succeeded 覆盖: %+v", got)
	}
	entries, _ := filepath.Glob(filepath.Join(w.dir, task.ID+".*"))
	if len(entries) != 0 {
		t.Fatalf("取消后不应残留 zip/tmp: %v", entries)
	}
}

func TestWorkerAllMissingAndCorruptSnapshotFailClosed(t *testing.T) {
	t.Run("全部源文件缺失", func(t *testing.T) {
		st, w := newInternalWorker(t)
		task := seedInternalTask(t, st)
		if err := os.Remove(filepath.Join(store.UploadDir, "a.png")); err != nil {
			t.Fatal(err)
		}
		done, err := w.RunOnce(context.Background())
		if !done || err == nil {
			t.Fatal("全部缺失应失败")
		}
		got, _ := st.GetExportTask(context.Background(), task.ID)
		if got.Status != "failed" || got.FilePath != "" {
			t.Fatalf("全部缺失不应发布 ZIP: %+v", got)
		}
	})
	t.Run("损坏快照", func(t *testing.T) {
		st, w := newInternalWorker(t)
		task := seedInternalTask(t, st)
		if _, err := st.DB.ExecContext(context.Background(), `UPDATE export_tasks SET scope_json='{bad' WHERE id=?`, task.ID); err != nil {
			t.Fatal(err)
		}
		done, err := w.RunOnce(context.Background())
		if !done || err == nil {
			t.Fatal("损坏快照应失败")
		}
		got, _ := st.GetExportTask(context.Background(), task.ID)
		if got.Status != "failed" || got.FilePath != "" {
			t.Fatalf("损坏快照不得退化为全量或卡 running: %+v", got)
		}
	})
}

func TestCsvSafeFormulaInjection(t *testing.T) {
	for input, want := range map[string]string{"=cmd": "'=cmd", "+x": "'+x", "-x": "'-x", "@x": "'@x", "\tx": "'\tx", "normal": "normal", "中文": "中文", "": ""} {
		if got := csvSafe(input); got != want {
			t.Errorf("csvSafe(%q)=%q, want %q", input, got, want)
		}
	}
}

func TestWorkerDiskSpaceGuard(t *testing.T) {
	_, w := newInternalWorker(t)
	if err := w.HasSpace(0); err != nil {
		t.Fatalf("零附件预检不应报磁盘错误: %v", err)
	}
	if err := w.HasSpace(1 << 60); err == nil {
		t.Fatal("明显超出磁盘容量应拒绝新任务")
	}
}

func TestWorkerBatchSourcesAndPhysicalExpiry(t *testing.T) {
	st, w := newInternalWorker(t)
	first := seedInternalTask(t, st)
	f, err := first.Filter()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct{ table, id, key, owner string }{
		{"whitebox_demos", "demo1", "D-01", "whitebox_demo"},
		{"graybox_cases", "gray1", "G-01", "graybox_case"},
	} {
		if _, err := st.DB.ExecContext(ctx, `INSERT INTO `+tc.table+`(id,batch_id,case_key,title) VALUES(?,?,?,'用例')`, tc.id, f.BatchID, tc.key); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateAttachment(ctx, &store.Attachment{OwnerType: tc.owner, OwnerID: tc.id, Filename: "a.png", OriginalName: tc.key + ".png"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE export_tasks SET status='canceled' WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	task := &store.ExportTask{SourceType: "batch", Name: "批次全量-同名/库-br/a", FilterJSON: first.FilterJSON, ScopeJSON: first.ScopeJSON, RequestedBy: "tester"}
	if err := st.CreateExportTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	done, err := w.RunOnce(ctx)
	if !done || err != nil {
		t.Fatalf("批次多类型打包失败: %v", err)
	}
	got, _ := st.GetExportTask(ctx, task.ID)
	if got.Status != "succeeded" || got.TotalFiles != 3 {
		t.Fatalf("批次源应包含黑盒/demo/灰盒三类: %+v", got)
	}
	if !strings.HasPrefix(got.FileName, "scanfix-批次全量-同名-库-br-a-") {
		t.Fatalf("附件包命名应包含库名和批次: %q", got.FileName)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE export_tasks SET expires_at=1 WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	w.CleanupExpired(ctx)
	got, _ = st.GetExportTask(ctx, task.ID)
	if got.Status != "expired" {
		t.Fatalf("物理过期状态错误: %s", got.Status)
	}
	if _, err := os.Stat(got.FilePath); !os.IsNotExist(err) {
		t.Fatalf("过期 ZIP 应删除: %v", err)
	}
	ready, err := st.CountReadyExportTasks(ctx, "tester")
	if err != nil || ready != 0 {
		t.Fatalf("过期后角标应清零: %d %v", ready, err)
	}
}

func TestXLSXTimeoutAndBuilderCancellation(t *testing.T) {
	st, w := newInternalWorker(t)
	task := seedInternalTask(t, st)
	if _, err := st.DB.ExecContext(context.Background(), `UPDATE export_tasks SET output_type='xlsx' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	w.timeout = time.Nanosecond
	w.XLSXBuilder = func(ctx context.Context, dest, source string, f store.ExportFilter, attachments []store.ExportAttachment) (string, error) {
		return "", ctx.Err() // 构建器应在 context 取消时停止，不能继续发布 xlsx。
	}
	done, err := w.RunOnce(context.Background())
	if !done || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("xlsx 超时应返回 deadline: done=%v err=%v", done, err)
	}
	got, _ := st.GetExportTask(context.Background(), task.ID)
	if got.Status != "failed" || got.FilePath != "" {
		t.Fatalf("取消/超时不得发布 xlsx: %+v", got)
	}
	if _, statErr := os.Stat(filepath.Join(w.dir, task.ID+".xlsx")); !os.IsNotExist(statErr) {
		t.Fatalf("取消后不应残留 xlsx: %v", statErr)
	}
}
