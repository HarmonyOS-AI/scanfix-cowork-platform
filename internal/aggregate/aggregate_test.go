// 聚合候选缓存等价性测试：缓存路径与无缓存直查（参考实现）归组结果完全一致。
package aggregate

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

func newTestStore(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return store.New(d), context.Background()
}

func seedLibBatch(t *testing.T, st *store.Store, ctx context.Context) (libID, batchID string) {
	t.Helper()
	name, repo := "widgets", "https://gitcode.com/acme/widgets"
	lib, err := st.CreateLibrary(ctx, store.LibraryInput{
		Name:            &name,
		PrivateRepoURL:  &repo,
		UpstreamRepoURL: &repo,
	}, "test")
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	branch := "br_rnoh0.72_0824"
	b, err := st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &branch}, "test")
	if err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	return lib.ID, b.ID
}

// refAssignOrCreate 无缓存直查参考实现（= 加缓存前的旧路径：每 commit ListFixGroups + 逐组 GetFixGroup）。
func refAssignOrCreate(ctx context.Context, st *store.Store, p Params, libraryID, batchID string, c store.FixCommitInput) (string, error) {
	groups, err := st.ListFixGroups(ctx, libraryID, "", store.LibScope{})
	if err != nil {
		return "", err
	}
	best := ""
	var bestAt int64 = -1
	for _, g := range groups {
		if g.Status == "修复完成" {
			continue
		}
		full, err := st.GetFixGroup(ctx, g.ID)
		if err != nil {
			return "", err
		}
		if full == nil || len(full.Commits) == 0 {
			continue
		}
		rep := full.Commits[0]
		latest := int64(0)
		for _, cm := range full.Commits {
			if cm.CommittedAt > latest {
				latest = cm.CommittedAt
			}
		}
		if p.Match(c.AuthorEmail, c.Message, c.Files, c.CommittedAt,
			rep.AuthorEmail, rep.Message, rep.Files, latest) && latest > bestAt {
			best, bestAt = g.ID, latest
		}
	}
	gid := best
	created, err := st.AddFixCommit(ctx, libraryID, batchID, gid, c)
	if err != nil {
		return "", err
	}
	if gid == "" && created {
		if gid, err = st.GroupIDOfCommit(ctx, batchID, c.SHA); err != nil {
			return "", err
		}
	}
	return gid, nil
}

// TestCachedAssignMatchesDirect 一批标题相似的连续 commit（含 72h 窗口接力与窗口外分裂）
// 经缓存路径（AssignOrCreate）与无缓存直查参考实现归组结果必须完全一致（分组划分相同）。
func TestCachedAssignMatchesDirect(t *testing.T) {
	p := Params{WindowHours: 72, JaccardThreshold: 0.5, TitleRatio: 0.7}
	base := int64(1700000000)
	mk := func(i int, msg string, hours int, files ...string) store.FixCommitInput {
		return store.FixCommitInput{
			SHA:         fmt.Sprintf("sha%02d", i),
			AuthorName:  "dev1",
			AuthorEmail: "dev1@corp.com",
			Message:     msg,
			CommittedAt: base + int64(hours)*3600,
			Files:       files,
		}
	}
	commits := []store.FixCommitInput{
		// 簇 1：同标题族，48h 接力（考验缓存 latestAt 前推：锚点不前推则第 3 条 96h>72h 会被拆出）
		mk(0, "fix: 修复按钮点击闪退", 0, "src/button.ets"),
		mk(1, "fix: 修复按钮点击闪退问题", 48, "src/button.ets"),
		mk(2, "修复按钮点击闪退补充", 96, "src/button.ets"),
		// 簇 2：另一标题族
		mk(3, "fix: 列表滚动越界崩溃", 1, "src/list.ets"),
		mk(4, "fix: 列表滚动越界崩溃（0.77 同步）", 2, "src/list.ets"),
		// 簇 1 窗口外（距簇 1 最新 96h 已过 76h>72h）：必须新开组
		mk(5, "fix: 修复按钮点击闪退", 172, "src/button.ets"),
		// 不相似：不同作者 + 不同标题 → 独立组
		{SHA: "sha06", AuthorName: "dev2", AuthorEmail: "dev2@corp.com",
			Message: "docs: 更新 README", CommittedAt: base + 3*3600, Files: []string{"README.md"}},
	}
	// 路径 A：缓存聚合器
	stA, ctx := newTestStore(t)
	libA, batchA := seedLibBatch(t, stA, ctx)
	agg := New(stA, p)
	gidA := make([]string, len(commits))
	for i, c := range commits {
		gid, created, _, err := agg.AssignOrCreate(ctx, libA, batchA, c)
		if err != nil || !created {
			t.Fatalf("A 路径 commit %d: gid=%q created=%v err=%v", i, gid, created, err)
		}
		gidA[i] = gid
	}
	// 路径 B：无缓存直查参考实现
	stB, ctxB := newTestStore(t)
	libB, batchB := seedLibBatch(t, stB, ctxB)
	gidB := make([]string, len(commits))
	for i, c := range commits {
		gid, err := refAssignOrCreate(ctxB, stB, p, libB, batchB, c)
		if err != nil {
			t.Fatalf("B 路径 commit %d: %v", i, err)
		}
		gidB[i] = gid
	}
	// 分组划分一致：任意两条 commit 同组关系在两路径下相同
	for i := range commits {
		for j := range commits {
			if (gidA[i] == gidA[j]) != (gidB[i] == gidB[j]) {
				t.Errorf("commit %d/%d 同组关系不一致: A(%s,%s) B(%s,%s)", i, j, gidA[i], gidA[j], gidB[i], gidB[j])
			}
		}
	}
	// 期望划分（参考实现自检）：{0,1,2} {3,4} {5} {6}，共 4 组
	wantSame := map[[2]int]bool{{0, 1}: true, {1, 2}: true, {3, 4}: true, {2, 5}: false, {0, 3}: false, {4, 6}: false}
	for pair, same := range wantSame {
		if got := gidA[pair[0]] == gidA[pair[1]]; got != same {
			t.Errorf("commit %d/%d 同组=%v, want %v", pair[0], pair[1], got, same)
		}
	}
	uniq := map[string]bool{}
	for _, g := range gidA {
		uniq[g] = true
	}
	if len(uniq) != 4 {
		t.Errorf("A 路径组数=%d, want 4", len(uniq))
	}
}

// TestCachedAssignSkipsClosedGroup 组被外部关闭（修复完成）后，缓存不得幻读：
// 后续相似 commit 不得再归进已关闭组，须新开组。
func TestCachedAssignSkipsClosedGroup(t *testing.T) {
	p := Params{WindowHours: 72, JaccardThreshold: 0.5, TitleRatio: 0.7}
	st, ctx := newTestStore(t)
	libID, batchID := seedLibBatch(t, st, ctx)
	agg := New(st, p)
	base := int64(1700000000)
	c1 := store.FixCommitInput{SHA: "c1", AuthorEmail: "dev1@corp.com",
		Message: "fix: 修复按钮点击闪退", CommittedAt: base, Files: []string{"src/button.ets"}}
	gid1, _, _, err := agg.AssignOrCreate(ctx, libID, batchID, c1)
	if err != nil || gid1 == "" {
		t.Fatalf("首 commit 建组: gid=%q err=%v", gid1, err)
	}
	// 外部确认组为修复完成（不经聚合器，模拟人工操作）
	ok, err := st.ConfirmFixGroup(ctx, gid1, "修复完成", nil, "dev1")
	if err != nil || !ok {
		t.Fatalf("关闭组: ok=%v err=%v", ok, err)
	}
	// 缓存仍在（未整体失效），下一条相似 commit 必须绕过已关闭组新开组
	c2 := store.FixCommitInput{SHA: "c2", AuthorEmail: "dev1@corp.com",
		Message: "fix: 修复按钮点击闪退问题", CommittedAt: base + 3600, Files: []string{"src/button.ets"}}
	gid2, _, newGroup, err := agg.AssignOrCreate(ctx, libID, batchID, c2)
	if err != nil {
		t.Fatalf("次 commit: %v", err)
	}
	if !newGroup || gid2 == gid1 {
		t.Errorf("已关闭组被命中（缓存幻读）: gid2=%q gid1=%q newGroup=%v", gid2, gid1, newGroup)
	}
}
