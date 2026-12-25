package api

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"scanfix/internal/store"
)

func TestExportTaskHTTPFlowAndPermissions(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	store.UploadDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(store.UploadDir, "a.png"), []byte("png-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.UploadDir, "b.png"), []byte("png-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, a := range []*store.Attachment{
		{OwnerType: "whitebox_demo", OwnerID: env.demoA, Filename: "a.png", OriginalName: "A.png", Size: 5},
		{OwnerType: "whitebox_demo", OwnerID: env.demoB, Filename: "b.png", OriginalName: "B.png", Size: 5},
	} {
		if err := env.st.CreateAttachment(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	vadev, vadmin, admin, viewer := env.as(t, "vadev"), env.as(t, "vadmin"), env.as(t, "admin"), env.as(t, "viewer1")
	code, body := env.do(t, "GET", "/api/export/preflight?source=demo&batch_id="+env.batchA, vadev, nil)
	if code != 200 {
		t.Fatalf("本方预检=%d %s", code, body)
	}
	var pre store.ExportPreflight
	if err := json.Unmarshal(body, &pre); err != nil || pre.Files != 1 || pre.Bytes != 5 || pre.Items != 1 {
		t.Fatalf("预检内容=%s err=%v", body, err)
	}
	code, _ = env.do(t, "GET", "/api/export/preflight?source=demo&batch_id="+env.batchB, vadev, nil)
	if code != 404 {
		t.Fatalf("跨供应商批次预检应 404，实际 %d", code)
	}
	code, _ = env.do(t, "GET", "/api/export/preflight?source=whitebox", viewer, nil)
	if code != 400 {
		t.Fatalf("非法 source 应 400，实际 %d", code)
	}
	code, body = env.do(t, "POST", "/api/export-tasks", vadev, map[string]string{"source": "demo", "batch_id": env.batchA})
	if code != 202 {
		t.Fatalf("创建任务=%d %s", code, body)
	}
	var task store.ExportTask
	if err := json.Unmarshal(body, &task); err != nil || task.ID == "" || task.Status != "queued" {
		t.Fatalf("任务响应=%s err=%v", body, err)
	}
	code, _ = env.do(t, "POST", "/api/export-tasks", vadev, map[string]string{"source": "demo", "batch_id": env.batchB})
	if code != 404 {
		t.Fatalf("跨供应商创建应 404，实际 %d", code)
	}
	code, _ = env.do(t, "POST", "/api/export-tasks", admin, map[string]string{"source": "demo", "batch_id": env.batchOwn})
	if code != 400 {
		t.Fatalf("无图片不应创建任务，实际 %d", code)
	}
	code, body = env.do(t, "GET", "/api/export-tasks", vadmin, nil)
	if code != 200 || string(body) == "" {
		t.Fatalf("任务列表=%d %s", code, body)
	}
	var list struct{ Items []store.ExportTask }
	_ = json.Unmarshal(body, &list)
	if len(list.Items) != 0 {
		t.Fatal("同供应商其他账号也不能查看本人以外的任务")
	}
	if done, err := env.exporter.RunOnce(ctx); err != nil || !done {
		t.Fatalf("worker done=%v err=%v", done, err)
	}
	code, body = env.do(t, "GET", "/api/export-tasks/"+task.ID, vadev, nil)
	if code != 200 {
		t.Fatalf("读取任务=%d %s", code, body)
	}
	_ = json.Unmarshal(body, &task)
	if task.Status != "succeeded" || task.FileName == "" || task.FilePath != "" ||
		bytes.Contains(body, []byte("/exports/")) || bytes.Contains(body, []byte("filter_json")) || bytes.Contains(body, []byte("scope_json")) {
		t.Fatalf("任务完成响应泄露路径/快照或状态错误: %+v body=%s", task, body)
	}
	// admin 先代下载不能清除创建人的未读提醒。
	code, body = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", admin, nil)
	if code != 200 {
		t.Fatalf("admin 代下载=%d", code)
	}
	ready, err := env.st.CountReadyExportTasks(ctx, "vadev")
	if err != nil || ready != 1 {
		t.Fatalf("admin 下载他人任务不应清除本人提醒: ready=%d err=%v", ready, err)
	}
	code, body = env.do(t, "GET", "/api/export-tasks", vadev, nil)
	var listWithReady struct {
		Items      []store.ExportTask
		CanViewAll bool
		Ready      int
	}
	if code != 200 || json.Unmarshal(body, &listWithReady) != nil || listWithReady.Ready != 1 || listWithReady.CanViewAll {
		t.Fatalf("下载前列表 ready 应为本人 1 且 can_view_all=false: %d %s", code, body)
	}
	code, body = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", vadev, nil)
	if code != 200 || len(body) == 0 {
		t.Fatalf("本人下载=%d bytes=%d", code, len(body))
	}
	got, _ := env.st.GetExportTask(ctx, task.ID)
	if got.DownloadedAt == 0 || got.Status != "succeeded" {
		t.Fatalf("首次下载应记已读但不改变可下载状态: %+v", got)
	}
	ready, err = env.st.CountReadyExportTasks(ctx, "vadev")
	if err != nil || ready != 0 {
		t.Fatalf("下载后提醒应清零: ready=%d err=%v", ready, err)
	}
	code, body = env.do(t, "GET", "/api/export-tasks", vadev, nil)
	if code != 200 || json.Unmarshal(body, &listWithReady) != nil || listWithReady.Ready != 0 {
		t.Fatalf("下载后列表 ready 应为 0: %d %s", code, body)
	}
	code, body = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", vadev, nil)
	if code != 200 {
		t.Fatalf("已读不影响再次下载: %d", code)
	}
	again, _ := env.st.GetExportTask(ctx, task.ID)
	if again.DownloadedAt != got.DownloadedAt {
		t.Fatal("重复下载不应覆盖首次下载时间")
	}
	code, _ = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", vadmin, nil)
	if code != 404 {
		t.Fatalf("他人任务下载应 404，实际 %d", code)
	}
	code, _ = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", admin, nil)
	if code != 200 {
		t.Fatalf("admin 下载应 200，实际 %d", code)
	}
	code, _ = env.do(t, "POST", "/api/export-tasks/"+task.ID+"/cancel", vadev, nil)
	if code != 409 {
		t.Fatalf("成功任务不能伪取消，实际 %d", code)
	}
	code, _ = env.do(t, "POST", "/api/export-tasks", admin, map[string]string{"source": "batch"})
	if code != 400 {
		t.Fatalf("批次全量缺少 batch_id 应 400，实际 %d", code)
	}
	// 权限回收后即使任务和历史 ZIP 仍在，也禁止再次下载。
	if _, err := env.st.DB.ExecContext(ctx, `UPDATE libraries SET vendor_id=? WHERE id=?`, env.vendBID, env.libA); err != nil {
		t.Fatal(err)
	}
	code, _ = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", vadev, nil)
	if code != 403 {
		t.Fatalf("权限回收后下载应 403，实际 %d", code)
	}
	if _, err := env.st.DB.ExecContext(ctx, `UPDATE libraries SET vendor_id=? WHERE id=?`, env.vendAID, env.libA); err != nil {
		t.Fatal(err)
	}
	// viewer 也可管理本人任务，不因业务只读角色被禁止。
	code, body = env.do(t, "POST", "/api/export-tasks", viewer, map[string]string{"source": "demo", "batch_id": env.batchA})
	if code != 202 {
		t.Fatalf("viewer 创建本人任务=%d %s", code, body)
	}
	var viewerTask store.ExportTask
	_ = json.Unmarshal(body, &viewerTask)
	if _, err := env.st.DB.ExecContext(ctx, `UPDATE export_tasks SET status='failed' WHERE id=?`, viewerTask.ID); err != nil {
		t.Fatal(err)
	}
	code, _ = env.do(t, "POST", "/api/export-tasks/"+viewerTask.ID+"/retry", viewer, nil)
	if code != 200 {
		t.Fatalf("viewer 原地重试=%d", code)
	}
	code, _ = env.do(t, "POST", "/api/export-tasks/"+viewerTask.ID+"/cancel", viewer, nil)
	if code != 200 {
		t.Fatalf("viewer 取消=%d", code)
	}
	code, _ = env.do(t, "DELETE", "/api/export-tasks/"+viewerTask.ID, viewer, nil)
	if code != 200 {
		t.Fatalf("viewer 删除历史任务=%d", code)
	}
	code, body = env.do(t, "GET", "/api/export-tasks?all=1", admin, nil)
	if code != 200 {
		t.Fatalf("admin 全部任务=%d", code)
	}
	var allList struct{ Items []store.ExportTask }
	_ = json.Unmarshal(body, &allList)
	if len(allList.Items) == 0 {
		t.Fatal("admin 应能查看他人任务")
	}
	for _, action := range []string{"export_task_create", "export_task_download", "export_task_cancel", "export_task_retry", "export_task_delete", "authz_deny"} {
		var n int
		if err := env.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action=?`, action).Scan(&n); err != nil || n == 0 {
			t.Errorf("缺少审计 %s: n=%d err=%v", action, n, err)
		}
	}
}

func TestScopeStillAllowsNeverFailsOpen(t *testing.T) {
	vendorEmpty := store.LibScope{Scoped: true, IDs: []string{}}
	if scopeStillAllows(vendorEmpty, store.LibScope{}) {
		t.Fatal("原全量任务不能因当前空供应商范围而下载")
	}
	if !scopeStillAllows(vendorEmpty, vendorEmpty) {
		t.Fatal("原空供应商快照不产生数据，应允许安全下载")
	}
	current := store.LibScope{Scoped: true, IDs: []string{"a"}}
	if scopeStillAllows(current, store.LibScope{Scoped: true, IDs: []string{"a", "b"}}) {
		t.Fatal("当前权限缩窄后不能下载超范围任务")
	}
}

func TestExportTaskDownloadStateBranches(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	store.UploadDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(store.UploadDir, "state.png"), []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.st.CreateAttachment(ctx, &store.Attachment{OwnerType: "whitebox_demo", OwnerID: env.demoA, Filename: "state.png", OriginalName: "state.png"}); err != nil {
		t.Fatal(err)
	}
	admin := env.as(t, "admin")
	code, body := env.do(t, "POST", "/api/export-tasks", admin, map[string]string{"source": "demo", "batch_id": env.batchA})
	if code != 202 {
		t.Fatalf("建任务=%d %s", code, body)
	}
	var task store.ExportTask
	_ = json.Unmarshal(body, &task)
	if done, err := env.exporter.RunOnce(ctx); err != nil || !done {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status   string
		expires  int64
		expected int
	}{
		{"queued", 0, 409}, {"running", 0, 409}, {"failed", 0, 409}, {"canceled", 0, 409},
		{"succeeded", 1, 410}, {"expired", 0, 409},
	} {
		if _, err := env.st.DB.ExecContext(ctx, `UPDATE export_tasks SET status=?,expires_at=? WHERE id=?`, tc.status, tc.expires, task.ID); err != nil {
			t.Fatal(err)
		}
		code, _ = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", admin, nil)
		if code != tc.expected {
			t.Errorf("状态 %s 下载=%d，期望 %d", tc.status, code, tc.expected)
		}
	}
}

func TestExportPreflightMissingAndLibraryGuards(t *testing.T) {
	env := newHTTPEnv(t)
	vadev, admin := env.as(t, "vadev"), env.as(t, "admin")
	code, _ := env.do(t, "GET", "/api/export/preflight?source=demo&batch_id=missing", admin, nil)
	if code != 404 {
		t.Fatalf("不存在批次应 404: %d", code)
	}
	code, _ = env.do(t, "GET", "/api/export/preflight?source=demo&library_id="+env.libA, vadev, nil)
	if code != 200 {
		t.Fatalf("本方库预检应 200: %d", code)
	}
	code, _ = env.do(t, "GET", "/api/export/preflight?source=demo&library_id="+env.libB, vadev, nil)
	if code != 404 {
		t.Fatalf("跨供应商库预检应 404: %d", code)
	}
}
