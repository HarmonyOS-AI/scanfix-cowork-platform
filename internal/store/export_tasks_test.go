package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

func newExportTaskStore(t *testing.T) (*store.Store, string, string, string) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	s := store.New(d)
	ctx := context.Background()
	name, repo, branch := "库A", "https://gitcode.test/example-scan/a.git", "br_a"
	upstream := "https://gitcode.test/EXAMPLE-RN/a.git"
	lib, err := s.CreateLibrary(ctx, store.LibraryInput{Name: &name, PrivateRepoURL: &repo, UpstreamRepoURL: &upstream}, "test")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &branch}, "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO blackbox_cases(id,batch_id,case_key,title) VALUES('bb1',?,'F-01','黑盒一')`,
		`INSERT INTO whitebox_demos(id,batch_id,case_key,title) VALUES('demo1',?,'D-01','Demo一')`,
	} {
		if _, err := s.DB.ExecContext(ctx, q, b.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO attachments(id,owner_type,owner_id,filename,original_name,size) VALUES('a1','blackbox_case','bb1','a1.png','截图.png',100)`,
		`INSERT INTO attachments(id,owner_type,owner_id,filename,original_name,size) VALUES('a2','whitebox_demo','demo1','a2.png','demo.png',200)`,
		`INSERT INTO attachments(id,owner_type,owner_id,filename,original_name,size,deleted_at) VALUES('a3','blackbox_case','bb1','a3.png','已删.png',999,1)`,
	} {
		if _, err := s.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return s, lib.ID, b.ID, "bb1"
}

func taskForTest(t *testing.T, s *store.Store, source, user string, f store.ExportFilter) *store.ExportTask {
	t.Helper()
	fj, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	sj, err := json.Marshal(f.Scope)
	if err != nil {
		t.Fatal(err)
	}
	return &store.ExportTask{SourceType: source, Name: "测试导出", FilterJSON: string(fj), ScopeJSON: string(sj), RequestedBy: user, TotalFiles: 1, TotalBytes: 100}
}

func TestExportAttachmentPreflightScopeAndFilters(t *testing.T) {
	s, libID, batchID, _ := newExportTaskStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		source string
		files  int
		bytes  int64
	}{
		{"batch", 2, 300}, {"blackbox", 1, 100}, {"demo", 1, 200}, {"graybox", 0, 0},
	} {
		p, err := s.PreflightExportAttachments(ctx, tc.source, store.ExportFilter{BatchID: batchID})
		if err != nil || p.Files != tc.files || p.Bytes != tc.bytes || (tc.files > 0 && p.Items == 0) {
			t.Fatalf("%s 预检=%+v err=%v", tc.source, p, err)
		}
	}
	p, err := s.PreflightExportAttachments(ctx, "batch", store.ExportFilter{Scope: store.LibScope{Scoped: true, IDs: []string{}}})
	if err != nil || p.Files != 0 || p.Items != 0 {
		t.Fatalf("供应商空可见集必须恒空: %+v err=%v", p, err)
	}
	p, err = s.PreflightExportAttachments(ctx, "blackbox", store.ExportFilter{LibraryID: libID})
	if err != nil || p.Files != 1 {
		t.Fatalf("库筛选预检失败: %+v err=%v", p, err)
	}
	entries, err := s.ExportAttachmentList(ctx, "batch", store.ExportFilter{BatchID: batchID})
	if err != nil || len(entries) != 2 {
		t.Fatalf("附件清单 len=%d err=%v", len(entries), err)
	}
	if entries[0].LibraryName != "库A" || entries[0].CaseKey == "" || entries[0].Filename == "" {
		t.Fatalf("附件映射信息不完整: %+v", entries[0])
	}
}

func TestExportTaskLifecycleAndSnapshot(t *testing.T) {
	s, _, batchID, _ := newExportTaskStore(t)
	ctx := context.Background()
	f := store.ExportFilter{BatchID: batchID, Scope: store.LibScope{Scoped: true, IDs: []string{}}}
	task := taskForTest(t, s, "batch", "用户", f)
	if err := s.CreateExportTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetExportTask(ctx, task.ID)
	if err != nil || got == nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	restored, err := got.Filter()
	if err != nil || !restored.Scope.Scoped || len(restored.Scope.IDs) != 0 || restored.BatchID != batchID {
		t.Fatalf("筛选/空权限快照未原样恢复: %+v err=%v", restored, err)
	}
	claimed, err := s.ClaimNextExportTask(ctx)
	if err != nil || claimed == nil || claimed.ID != task.ID || claimed.Status != "running" {
		t.Fatalf("认领任务失败: %+v err=%v", claimed, err)
	}
	if err := s.RecoverExportTasks(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetExportTask(ctx, task.ID)
	if got.Status != "queued" || got.StartedAt != 0 {
		t.Fatalf("重启恢复失败: %+v", got)
	}
	runningCancel, err := s.CancelExportTask(ctx, task.ID, "用户", false)
	if err != nil || runningCancel {
		t.Fatalf("queued 取消不应要求中断 worker: %v %v", runningCancel, err)
	}
	got, _ = s.GetExportTask(ctx, task.ID)
	if got.Status != "canceled" {
		t.Fatalf("取消状态错误: %s", got.Status)
	}
	if err := s.RetryExportTask(ctx, task.ID, "用户", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("非失败任务不能重试: %v", err)
	}
}

func TestExportTaskOwnershipLimitRetryAndExpiry(t *testing.T) {
	s, _, batchID, _ := newExportTaskStore(t)
	ctx := context.Background()
	f := store.ExportFilter{BatchID: batchID}
	for i := 0; i < 3; i++ {
		if err := s.CreateExportTask(ctx, taskForTest(t, s, "blackbox", "u1", f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateExportTask(ctx, taskForTest(t, s, "blackbox", "u1", f)); !errors.Is(err, store.ErrExportTaskLimit) {
		t.Fatalf("第 4 个未完成任务应限流: %v", err)
	}
	if err := s.CreateExportTask(ctx, taskForTest(t, s, "blackbox", "u2", f)); err != nil {
		t.Fatalf("额度应按本人隔离: %v", err)
	}
	list, err := s.ListExportTasks(ctx, "u1", false)
	if err != nil || len(list) != 3 {
		t.Fatalf("本人任务列表 len=%d err=%v", len(list), err)
	}
	all, _ := s.ListExportTasks(ctx, "admin", true)
	if len(all) != 4 {
		t.Fatalf("admin 全量列表 len=%d", len(all))
	}
	id := list[0].ID
	if _, err := s.CancelExportTask(ctx, id, "u2", false); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetExportTask(ctx, id)
	if got.Status != "queued" {
		t.Fatal("他人不能取消任务")
	}
	claimed, _ := s.ClaimNextExportTask(ctx)
	if err := s.FinishExportTask(ctx, claimed.ID, "failed", "", "", 0, nil, "失败"); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryExportTask(ctx, claimed.ID, claimed.RequestedBy, false); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetExportTask(ctx, claimed.ID)
	if got.Status != "queued" || got.Error != "" || got.ProcessedFiles != 0 {
		t.Fatalf("原地重试未重置: %+v", got)
	}
	claimed, _ = s.ClaimNextExportTask(ctx)
	if err := s.FinishExportTask(ctx, claimed.ID, "succeeded", "/tmp/a.zip", "a.zip", 123, json.RawMessage(`{"packed_files":1}`), ""); err != nil {
		t.Fatal(err)
	}
	paths, err := s.ExpireExportTasks(ctx, timeNowPlusDays(8))
	if err != nil || len(paths) != 1 || paths[0] != "/tmp/a.zip" {
		t.Fatalf("过期清理 paths=%v err=%v", paths, err)
	}
	got, _ = s.GetExportTask(ctx, claimed.ID)
	if got.Status != "expired" {
		t.Fatalf("过期状态错误: %s", got.Status)
	}
	path, err := s.DeleteExportTask(ctx, claimed.ID, claimed.RequestedBy, false)
	if err != nil || path != "/tmp/a.zip" {
		t.Fatalf("删除任务 path=%q err=%v", path, err)
	}
	got, _ = s.GetExportTask(ctx, claimed.ID)
	if got != nil {
		t.Fatal("删除后任务不应可读")
	}
}

func timeNowPlusDays(days int) int64 {
	return time.Now().Add(time.Duration(days) * 24 * time.Hour).Unix()
}

func TestFinishExportTaskRejectsCancelledOrMissingTask(t *testing.T) {
	s, _, batchID, _ := newExportTaskStore(t)
	task := taskForTest(t, s, "blackbox", "u1", store.ExportFilter{BatchID: batchID})
	if err := s.CreateExportTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelExportTask(context.Background(), task.ID, "u1", false); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishExportTask(context.Background(), task.ID, "succeeded", "/tmp/orphan.zip", "x.zip", 1, nil, ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("取消竞态必须显式失败以便清理产物: %v", err)
	}
}

func TestExportTaskFilterRejectsCorruptSnapshot(t *testing.T) {
	for _, task := range []*store.ExportTask{
		{FilterJSON: `{bad`, ScopeJSON: `{"Scoped":true,"IDs":[]}`},
		{FilterJSON: `{}`, ScopeJSON: `{bad`},
		{FilterJSON: ``, ScopeJSON: ``},
	} {
		if _, err := task.Filter(); err == nil {
			t.Fatalf("损坏快照必须 fail-closed: %+v", task)
		}
	}
}

func TestExportTaskOwnershipGuardsAndVendorPreflight(t *testing.T) {
	s, libID, batchID, _ := newExportTaskStore(t)
	ctx := context.Background()
	v, err := s.CreateVendor(ctx, "供应商一", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE libraries SET vendor_id=? WHERE id=?`, v.ID, libID); err != nil {
		t.Fatal(err)
	}
	p, err := s.PreflightExportAttachments(ctx, "blackbox", store.ExportFilter{Vendor: v.ID})
	if err != nil || p.Files != 1 {
		t.Fatalf("vendor 预检错误: %+v %v", p, err)
	}
	for _, vendor := range []string{"v2", "_ours"} {
		p, err = s.PreflightExportAttachments(ctx, "blackbox", store.ExportFilter{Vendor: vendor})
		if err != nil || p.Files != 0 {
			t.Fatalf("%s 应过滤当前库: %+v %v", vendor, p, err)
		}
	}
	task := taskForTest(t, s, "blackbox", "owner", store.ExportFilter{BatchID: batchID})
	if err := s.CreateExportTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteExportTask(ctx, task.ID, "owner", false); err == nil {
		t.Fatal("queued 任务不能删除")
	}
	if err := s.RetryExportTask(ctx, task.ID, "owner", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("queued 不能重试: %v", err)
	}
	claimed, err := s.ClaimNextExportTask(ctx)
	if err != nil || claimed == nil {
		t.Fatal(err)
	}
	running, err := s.CancelExportTask(ctx, task.ID, "owner", false)
	if err != nil || !running {
		t.Fatalf("running 取消应通知 worker: %v %v", running, err)
	}
	if _, err := s.DeleteExportTask(ctx, task.ID, "other", false); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetExportTask(ctx, task.ID)
	if got == nil || got.Status != "canceled" {
		t.Fatal("他人删除不得改变任务")
	}
	if err := s.FinishExportTask(ctx, task.ID, "failed", "", "", 0, nil, "x"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET status='failed' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryExportTask(ctx, task.ID, "other", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("他人不能重试: %v", err)
	}
	if err := s.RetryExportTask(ctx, task.ID, "admin", true); err != nil {
		t.Fatalf("admin 可重试他人失败任务: %v", err)
	}
}

func TestExportTaskOutputType(t *testing.T) {
	s, _, batchID, _ := newExportTaskStore(t)
	ctx := context.Background()
	task := taskForTest(t, s, "batch", "u1", store.ExportFilter{BatchID: batchID})
	if task.OutputType != "" {
		t.Fatal("测试前置应未指定输出类型")
	}
	if err := s.CreateExportTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetExportTask(ctx, task.ID)
	if got.OutputType != store.ExportOutputZIP {
		t.Fatalf("历史/默认任务应为 zip: %q", got.OutputType)
	}
	xlsx := taskForTest(t, s, "batch", "u2", store.ExportFilter{BatchID: batchID})
	xlsx.OutputType = store.ExportOutputXLSX
	if err := s.CreateExportTask(ctx, xlsx); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetExportTask(ctx, xlsx.ID)
	if got.OutputType != store.ExportOutputXLSX {
		t.Fatalf("含图片任务应保存 xlsx 输出类型: %q", got.OutputType)
	}
	bad := taskForTest(t, s, "batch", "u3", store.ExportFilter{BatchID: batchID})
	bad.OutputType = "pdf"
	if err := s.CreateExportTask(ctx, bad); err == nil {
		t.Fatal("未知输出类型应拒绝")
	}
}

func TestRetryExportTaskResetsDownloadReminder(t *testing.T) {
	s, _, batchID, _ := newExportTaskStore(t)
	ctx := context.Background()
	task := taskForTest(t, s, "batch", "u1", store.ExportFilter{BatchID: batchID})
	if err := s.CreateExportTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	claimed, _ := s.ClaimNextExportTask(ctx)
	if err := s.FinishExportTask(ctx, claimed.ID, "succeeded", "/tmp/old.zip", "old.zip", 1, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkExportTaskDownloaded(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE export_tasks SET status='failed' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RetryExportTask(ctx, task.ID, "u1", false); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetExportTask(ctx, task.ID)
	if got.DownloadedAt != 0 {
		t.Fatalf("重试必须重置旧下载已读状态: %+v", got)
	}
	claimed, _ = s.ClaimNextExportTask(ctx)
	if err := s.FinishExportTask(ctx, claimed.ID, "succeeded", "/tmp/new.zip", "new.zip", 1, nil, ""); err != nil {
		t.Fatal(err)
	}
	ready, err := s.CountReadyExportTasks(ctx, "u1")
	if err != nil || ready != 1 {
		t.Fatalf("重试生成新产物后应重新提醒: ready=%d err=%v", ready, err)
	}
}
