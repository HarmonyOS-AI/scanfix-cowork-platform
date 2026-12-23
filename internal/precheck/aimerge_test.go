// AI 同修复并组链路测试（内存库 + 注入桩，不走真实 AI 子进程/GitCode 网络）：
// 判同先合并成功才落 verdict=1 缓存；合并失败不落缓存（下轮重判重试）；
// 判同缓存命中且源组仍存活（旧版失败残留）→ 不重判直接重试合并；判否缓存命中跳过；
// TryAIMergeGroups goroutine panic recover + 锁释放。
package precheck

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

func newTestPrechecker(t *testing.T) (*Prechecker, *store.Store, context.Context) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	st := store.New(d)
	p := New(st, nil, "", nil, "", time.Minute, 0, 0, time.Minute)
	p.prBodyForTest = func(context.Context, string, string, int) (string, error) { return "", nil }
	return p, st, context.Background()
}

// seedMergePair 造一库两 PR 组（created_at 显式拉开：a 先 b 后，目标=a 源=b）。
func seedMergePair(t *testing.T, st *store.Store, ctx context.Context) (*store.Library, string, string) {
	t.Helper()
	name := "widgets"
	url := "https://gitcode.com/acme/widgets"
	lib, err := st.CreateLibrary(ctx, store.LibraryInput{Name: &name, PrivateRepoURL: &url, UpstreamRepoURL: &url}, "test")
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	a, err := st.CreatePRGroup(ctx, lib.ID, "修复定位偏移（0.72）", url+"/pulls/1", 1, "br_a", 2)
	if err != nil {
		t.Fatalf("CreatePRGroup a: %v", err)
	}
	b, err := st.CreatePRGroup(ctx, lib.ID, "位置偏移问题修复（0.77）", url+"/pulls/2", 2, "br_b", 3)
	if err != nil {
		t.Fatalf("CreatePRGroup b: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE fix_groups SET created_at=? WHERE id=?`, 1000, a); err != nil {
		t.Fatalf("created_at a: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE fix_groups SET created_at=? WHERE id=?`, 2000, b); err != nil {
		t.Fatalf("created_at b: %v", err)
	}
	return lib, a, b
}

// judgeSame AI 桩：判同。
func judgeSame(calls *int) func(context.Context, string, any) error {
	return func(_ context.Context, _ string, v any) error {
		*calls++
		vv := v.(*sameFixVerdict)
		vv.SameFix = true
		vv.Reason = "同一修复跨分支移植"
		return nil
	}
}

// pairStateOf 读两组当前 updated_at 拼 pair_state（与 aiMergeLibrary 同口径）。
func pairStateOf(t *testing.T, st *store.Store, ctx context.Context, libID string) string {
	t.Helper()
	groups, err := st.ListOpenPRGroups(ctx, libID)
	if err != nil || len(groups) != 2 {
		t.Fatalf("ListOpenPRGroups: n=%d err=%v", len(groups), err)
	}
	return fmt.Sprintf("%d:%d", groups[0].UpdatedAt, groups[1].UpdatedAt)
}

// TestAIMergeCacheAfterMergeSuccess 判同：先合并、成功才落 verdict=1 缓存（随后随源组清理）。
func TestAIMergeCacheAfterMergeSuccess(t *testing.T) {
	p, st, ctx := newTestPrechecker(t)
	lib, a, b := seedMergePair(t, st, ctx)
	calls := 0
	p.runJSONForTest = judgeSame(&calls)

	n, err := p.aiMergeLibrary(ctx, lib.ID, lib.PrivateRepoURL, "test")
	if err != nil || n != 1 {
		t.Fatalf("aiMergeLibrary: n=%d err=%v, want 1", n, err)
	}
	if calls != 1 {
		t.Errorf("AI 判定次数=%d, want 1", calls)
	}
	if gb, _ := st.GetFixGroup(ctx, b); gb != nil {
		t.Errorf("源组应已软删")
	}
	if v, _ := st.GetAIMergeVerdict(ctx, a, b); v != nil {
		t.Errorf("并组成功后缓存行应随源组清理, got %+v", v)
	}
}

// TestAIMergeFailureNoCache 判同但合并失败（ok=false/err）：不落 verdict=1 缓存，下轮重判重试。
func TestAIMergeFailureNoCache(t *testing.T) {
	p, st, ctx := newTestPrechecker(t)
	lib, a, b := seedMergePair(t, st, ctx)
	calls := 0
	p.runJSONForTest = judgeSame(&calls)

	// 第一轮：合并返回 ok=false（未生效）
	p.mergeGroupsForTest = func(context.Context, string, string) (bool, error) { return false, nil }
	n, err := p.aiMergeLibrary(ctx, lib.ID, lib.PrivateRepoURL, "test")
	if err != nil || n != 0 {
		t.Fatalf("合并失败轮: n=%d err=%v, want 0", n, err)
	}
	if v, _ := st.GetAIMergeVerdict(ctx, a, b); v != nil {
		t.Fatalf("合并失败不应落缓存, got verdict=%d", v.Verdict)
	}
	if gb, _ := st.GetFixGroup(ctx, b); gb == nil {
		t.Fatalf("合并失败源组应存活")
	}

	// 合并报错：错误上抛，同样不落缓存
	p.mergeGroupsForTest = func(context.Context, string, string) (bool, error) { return false, errors.New("db busy") }
	if _, err := p.aiMergeLibrary(ctx, lib.ID, lib.PrivateRepoURL, "test"); err == nil {
		t.Fatalf("合并报错应上抛")
	}
	if v, _ := st.GetAIMergeVerdict(ctx, a, b); v != nil {
		t.Fatalf("合并报错不应落缓存, got verdict=%d", v.Verdict)
	}

	// 第二轮：摘掉失败桩，无缓存压制 → 重判并重试合并成功
	p.mergeGroupsForTest = nil
	n2, err := p.aiMergeLibrary(ctx, lib.ID, lib.PrivateRepoURL, "test")
	if err != nil || n2 != 1 {
		t.Fatalf("重试轮: n=%d err=%v, want 1", n2, err)
	}
	if calls != 3 {
		t.Errorf("AI 判定次数=%d, want 3（每轮失败都重判）", calls)
	}
	if gb, _ := st.GetFixGroup(ctx, b); gb != nil {
		t.Errorf("重试后源组应已软删")
	}
}

// TestAIMergeCachedSameRetriesMerge 判同缓存命中且源组仍存活（旧版先落缓存后合并的失败残留）：
// 不重判 AI，直接重试合并。
func TestAIMergeCachedSameRetriesMerge(t *testing.T) {
	p, st, ctx := newTestPrechecker(t)
	lib, a, b := seedMergePair(t, st, ctx)
	// 预置残留：verdict=1 + 当前 pair_state，但源组存活（上次合并没生效）
	if err := st.SaveAIMergeVerdict(ctx, a, b, pairStateOf(t, st, ctx, lib.ID), 1, "旧版残留"); err != nil {
		t.Fatalf("SaveAIMergeVerdict: %v", err)
	}
	judged := false
	p.runJSONForTest = func(context.Context, string, any) error {
		judged = true
		return errors.New("不应重判")
	}
	n, err := p.aiMergeLibrary(ctx, lib.ID, lib.PrivateRepoURL, "test")
	if err != nil || n != 1 {
		t.Fatalf("aiMergeLibrary: n=%d err=%v, want 1（缓存判同直接重试合并）", n, err)
	}
	if judged {
		t.Errorf("判同缓存命中不应重判 AI")
	}
	if gb, _ := st.GetFixGroup(ctx, b); gb != nil {
		t.Errorf("重试合并后源组应已软删")
	}
	if v, _ := st.GetAIMergeVerdict(ctx, a, b); v != nil {
		t.Errorf("重试成功后缓存行应清理, got %+v", v)
	}
}

// TestAIMergeCachedNoSkips 判否缓存命中：跳过，不重判不合并。
func TestAIMergeCachedNoSkips(t *testing.T) {
	p, st, ctx := newTestPrechecker(t)
	lib, a, b := seedMergePair(t, st, ctx)
	if err := st.SaveAIMergeVerdict(ctx, a, b, pairStateOf(t, st, ctx, lib.ID), 0, "不同问题"); err != nil {
		t.Fatalf("SaveAIMergeVerdict: %v", err)
	}
	judged := false
	p.runJSONForTest = func(context.Context, string, any) error {
		judged = true
		return errors.New("不应重判")
	}
	n, err := p.aiMergeLibrary(ctx, lib.ID, lib.PrivateRepoURL, "test")
	if err != nil || n != 0 {
		t.Fatalf("aiMergeLibrary: n=%d err=%v, want 0", n, err)
	}
	if judged {
		t.Errorf("判否缓存命中不应重判 AI")
	}
	if gb, _ := st.GetFixGroup(ctx, b); gb == nil {
		t.Errorf("判否缓存命中不应合并")
	}
}

// TestTryAIMergeGroupsRecover 并组 goroutine panic：recover 兜住、onDone 收到错误、mergeMu 释放。
func TestTryAIMergeGroupsRecover(t *testing.T) {
	p, st, ctx := newTestPrechecker(t)
	seedMergePair(t, st, ctx)
	p.runJSONForTest = func(context.Context, string, any) error { panic("boom") }

	done := make(chan error, 1)
	if !p.TryAIMergeGroups("test", func(_ int, err error) { done <- err }) {
		t.Fatal("应拿到 mergeMu")
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "panic") {
			t.Errorf("onDone 应收到 panic 错误, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("onDone 未回调（recover 缺失）")
	}
	// 锁已释放：再次进入应成功（recover defer 先于 Unlock defer 执行，轮询等解锁）
	ok := false
	for i := 0; i < 100; i++ {
		if p.TryAIMergeGroups("test", nil) {
			ok = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ok {
		t.Error("panic 后 mergeMu 未释放")
	}
}
