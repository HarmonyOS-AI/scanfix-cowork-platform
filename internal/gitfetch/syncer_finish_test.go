// 同步收尾独立 ctx 与全量错误透出测试（internal/gitfetch/syncer.go）。
package gitfetch

import (
	"context"
	"strings"
	"testing"
	"time"

	"scanfix/internal/store"
)

func TestFinishWithExpiredContextStillPersistsResult(t *testing.T) {
	s := newSyncTaskSyncer(t)
	ctx := context.Background()
	n := "lib-finish"
	priv := "https://gitcode.test/example-scan/lib-finish.git"
	up := "https://gitcode.test/EXAMPLE-RN/lib-finish.git"
	lib, err := s.st.CreateLibrary(ctx, store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "test")
	if err != nil {
		t.Fatal(err)
	}
	br := "br1"
	b, err := s.st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &br}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.st.SetBatchSyncing(ctx, b.ID); err != nil {
		t.Fatal(err)
	}

	// 业务轮次 ctx 已超时取消（模拟 ParseBatch/拉 commit 超时后走到 finish）。
	deadCtx, cancel := context.WithTimeout(ctx, time.Nanosecond)
	time.Sleep(2 * time.Millisecond)
	defer cancel()

	s.finish(deadCtx, *b, "headsha", "basesha", 12345, errString("模拟解析超时"))

	got, err := s.st.GetBatch(ctx, b.ID)
	if err != nil || got == nil {
		t.Fatalf("读取批次失败: %v", err)
	}
	if got.SyncStatus != "failed" || got.HeadSHA != "headsha" {
		t.Fatalf("过期 ctx 收尾后批次状态未正确落库（可能仍卡 syncing）: status=%s head=%s", got.SyncStatus, got.HeadSHA)
	}
}

func TestRunOnceSurfacesLibraryErrors(t *testing.T) {
	s := newSyncTaskSyncer(t)
	gm := NewManager(t.TempDir(), "", "", "")
	s.gm = gm
	s.AfterSync = nil
	ctx := context.Background()
	n := "lib-bad"
	priv := "http://127.0.0.1:1/nonexistent-repo.git" // 本地端口 1 立即拒绝连接，测试快速失败
	up := "https://gitcode.test/EXAMPLE-RN/lib-bad.git"
	lib, err := s.st.CreateLibrary(ctx, store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "test")
	if err != nil {
		t.Fatal(err)
	}
	br := "br1"
	b, err := s.st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &br}, "test")
	if err != nil {
		t.Fatal(err)
	}

	err = s.RunOnce(ctx)
	if err == nil || !strings.Contains(err.Error(), "个库同步失败") {
		t.Fatalf("RunOnce 应汇总并返回库级错误而不是吞掉返回 nil，实际 err=%v", err)
	}
	got, gerr := s.st.GetBatch(ctx, b.ID)
	if gerr != nil || got.SyncStatus != "failed" {
		t.Fatalf("失败批次应标 failed 以便下轮全量重试: got=%+v err=%v", got, gerr)
	}
}
