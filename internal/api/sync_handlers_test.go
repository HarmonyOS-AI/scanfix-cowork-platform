package api

import (
	"context"
	"testing"
	"time"

	"scanfix/internal/store"
)

// TestSyncLibrariesValidationAndDedup 多选同步 API：空选择/未知库/越权被拒绝，
// 重复 ID 去重后只启动一个任务，状态接口可观察完成结果。
func TestSyncLibrariesValidationAndDedup(t *testing.T) {
	env := newHTTPEnv(t)
	admin := env.as(t, "admin")
	code, m := env.doMap(t, "POST", "/api/libraries/sync", admin, map[string]any{"library_ids": []string{}})
	if code != 400 {
		t.Fatalf("空选择应 400，实际 %d body=%v", code, m)
	}
	code, m = env.doMap(t, "POST", "/api/libraries/sync", admin, map[string]any{"library_ids": []string{"missing"}})
	if code != 404 {
		t.Fatalf("未知库应 404，实际 %d body=%v", code, m)
	}
	code, m = env.doMap(t, "POST", "/api/libraries/sync", env.as(t, "dev1"), map[string]any{"library_ids": []string{env.libOwn}})
	if code != 403 {
		t.Fatalf("非 admin 应 403，实际 %d body=%v", code, m)
	}

	name := "sync-batch-no-batches"
	privateURL := "https://gitcode.test/example-scan/sync-batch-no-batches.git"
	upstreamURL := "https://gitcode.test/EXAMPLE-RN/sync-batch-no-batches.git"
	lib, err := env.st.CreateLibrary(context.Background(), store.LibraryInput{
		Name: &name, PrivateRepoURL: &privateURL, UpstreamRepoURL: &upstreamURL,
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	code, m = env.doMap(t, "POST", "/api/libraries/sync", admin, map[string]any{
		"library_ids": []string{lib.ID, lib.ID},
	})
	if code != 202 {
		t.Fatalf("有效多选应 202，实际 %d body=%v", code, m)
	}
	if got := m["total"]; got != float64(1) {
		t.Fatalf("重复 ID 应去重为 1，实际 %v", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, st := env.doMap(t, "GET", "/api/sync/status", admin, nil)
		batch, _ := st["library_batch"].(map[string]any)
		if batch != nil && batch["running"] == false && batch["completed"] == float64(1) {
			if batch["succeeded"] != float64(1) || batch["failed"] != float64(0) {
				t.Fatalf("无批次库应成功空跑，实际 %v", batch)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("批量任务未在预期时间内完成")
}
