package exporttask_test

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"scanfix/internal/db"
	"scanfix/internal/exporttask"
	"scanfix/internal/store"
)

func setupWorker(t *testing.T) (*store.Store, *exporttask.Worker, string) {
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
	return st, exporttask.New(st, filepath.Join(dir, "app.db")), dir
}

func addWorkerAttachment(t *testing.T, st *store.Store, libName, suffix string, withFile bool) string {
	t.Helper()
	ctx := context.Background()
	up := "https://gitcode.test/EXAMPLE-RN/" + suffix + ".git"
	repo := "https://gitcode.test/example-scan/" + suffix + ".git"
	branch := "br/" + suffix
	lib, err := st.CreateLibrary(ctx, store.LibraryInput{Name: &libName, PrivateRepoURL: &repo, UpstreamRepoURL: &up}, "test")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &branch}, "test")
	if err != nil {
		t.Fatal(err)
	}
	caseID := "case-" + suffix
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO blackbox_cases(id,batch_id,case_key,title) VALUES(?,?,?,'标题')`, caseID, b.ID, "F-"+suffix); err != nil {
		t.Fatal(err)
	}
	filename := suffix + ".png"
	if withFile {
		if err := os.WriteFile(filepath.Join(store.UploadDir, filename), []byte("image-"+suffix), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a := &store.Attachment{OwnerType: "blackbox_case", OwnerID: caseID, Filename: filename,
		OriginalName: "截图:" + suffix + ".png", Size: 7, CreatedBy: "tester"}
	if err := st.CreateAttachment(ctx, a); err != nil {
		t.Fatal(err)
	}
	return lib.ID
}

func createWorkerTask(t *testing.T, st *store.Store, f store.ExportFilter) *store.ExportTask {
	t.Helper()
	fj, _ := json.Marshal(f)
	sj, _ := json.Marshal(f.Scope)
	task := &store.ExportTask{SourceType: "blackbox", Name: "黑盒导出", FilterJSON: string(fj), ScopeJSON: string(sj), RequestedBy: "tester", TotalFiles: 1}
	if err := st.CreateExportTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestWorkerStreamsZIPWithManifestAndSafeUniqueDirs(t *testing.T) {
	st, w, _ := setupWorker(t)
	lib1 := addWorkerAttachment(t, st, "同名/库", "a", true)
	addWorkerAttachment(t, st, "同名/库", "b", true)
	addWorkerAttachment(t, st, "同名/库", "missing", false)
	task := createWorkerTask(t, st, store.ExportFilter{Scope: store.LibScope{Scoped: true, IDs: []string{lib1}}})
	// 另外两库故意不在权限快照，即使其文件存在也绝不能进入 ZIP。
	done, err := w.RunOnce(context.Background())
	if err != nil || !done {
		t.Fatalf("RunOnce done=%v err=%v", done, err)
	}
	got, _ := st.GetExportTask(context.Background(), task.ID)
	if got.Status != "succeeded" || got.ProcessedFiles != 1 || got.FileSize == 0 {
		t.Fatalf("任务未完成: %+v", got)
	}
	if got.FileName == "" || got.ExpiresAt == 0 || got.Result == nil {
		t.Fatalf("成功产物元数据不完整: %+v", got)
	}
	if !strings.HasPrefix(got.FileName, "scanfix-黑盒导出-") || !strings.HasSuffix(got.FileName, ".zip") {
		t.Fatalf("附件包命名应与表格一样包含导出主题: %q", got.FileName)
	}
	zr, err := zip.OpenReader(got.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 2 { // 一张图片 + 根目录 manifest
		t.Fatalf("ZIP 应只含权限范围内 1 图+manifest，实际 %d", len(zr.File))
	}
	for _, zf := range zr.File {
		if strings.Contains(zf.Name, "\\") || strings.HasPrefix(zf.Name, "/") || strings.Contains(zf.Name, "../") {
			t.Fatalf("危险 ZIP 路径: %q", zf.Name)
		}
		if strings.HasSuffix(zf.Name, ".png") {
			rc, _ := zf.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			if string(b) != "image-a" || !strings.HasPrefix(zf.Name, "同名-库/br-a/黑盒用例/F-a/") {
				t.Fatalf("图片内容/目录错误: %q %q", zf.Name, b)
			}
		}
	}
	mf, err := zr.Open("attachment-manifest.csv")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(io.MultiReader(strings.NewReader("\xef\xbb\xbf"), mf)).ReadAll()
	mf.Close()
	if err != nil || len(rows) != 2 || rows[1][6] != "F-a" || rows[1][9] == "" || rows[1][13] != "" {
		t.Fatalf("manifest 映射错误: %+v err=%v", rows, err)
	}
}

func TestWorkerDuplicateLibraryNamesAndMissingFiles(t *testing.T) {
	st, w, _ := setupWorker(t)
	addWorkerAttachment(t, st, "重复库", "a", true)
	addWorkerAttachment(t, st, "重复库", "b", true)
	addWorkerAttachment(t, st, "重复库", "missing", false)
	task := createWorkerTask(t, st, store.ExportFilter{})
	done, err := w.RunOnce(context.Background())
	if err != nil || !done {
		t.Fatalf("RunOnce err=%v", err)
	}
	got, _ := st.GetExportTask(context.Background(), task.ID)
	if got.Status != "succeeded" || got.ProcessedFiles != 3 {
		t.Fatalf("任务状态/进度错误: %+v", got)
	}
	var raw map[string]int
	if err := json.Unmarshal(got.Result, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["packed_files"] != 2 || raw["missing_files"] != 1 {
		t.Fatalf("成功/缺失统计错误: %s", got.Result)
	}
	zr, err := zip.OpenReader(got.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	dirs := map[string]bool{}
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, ".png") {
			dirs[strings.Split(f.Name, "/")[0]] = true
		}
	}
	if len(dirs) != 2 {
		t.Fatalf("同名库必须拆成两个稳定目录: %v", dirs)
	}
}

func TestWorkerEmptyLiveSetFailsAndCancelSkipsQueue(t *testing.T) {
	st, w, _ := setupWorker(t)
	task := createWorkerTask(t, st, store.ExportFilter{})
	done, err := w.RunOnce(context.Background())
	if err == nil || !done {
		t.Fatal("无存活图片的执行任务应失败")
	}
	got, _ := st.GetExportTask(context.Background(), task.ID)
	if got.Status != "failed" || !strings.Contains(got.Error, "无存活图片") {
		t.Fatalf("失败状态错误: %+v", got)
	}
	queued := createWorkerTask(t, st, store.ExportFilter{})
	if err := w.Cancel(context.Background(), queued.ID, "other", false); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetExportTask(context.Background(), queued.ID)
	if got.Status != "queued" {
		t.Fatal("他人不能取消")
	}
	if err := w.Cancel(context.Background(), queued.ID, "tester", false); err != nil {
		t.Fatal(err)
	}
	done, err = w.RunOnce(context.Background())
	if done || err != nil {
		t.Fatalf("已取消任务不应被认领: done=%v err=%v", done, err)
	}
}
