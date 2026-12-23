// PR 驱动建组链路测试：resolvePRGroup 的 pr_url 归一往返 + AttachManualPRGroup 三态与 commit 数拉取。
package prsync

import (
	"context"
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

func seedLib(t *testing.T, st *store.Store, ctx context.Context, name, repoURL string) *store.Library {
	t.Helper()
	lib, err := st.CreateLibrary(ctx, store.LibraryInput{
		Name:            &name,
		PrivateRepoURL:  &repoURL,
		UpstreamRepoURL: &repoURL,
	}, "test")
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	return lib
}

func mkPR(url, title, state string, number int) pullRequest {
	var pr pullRequest
	pr.HTMLURL = url
	pr.Title = title
	pr.State = state
	pr.Number = number
	return pr
}

// resolvePRGroup 归一往返：/pulls/ 建组后，同 PR 的 /merge_requests/ 形态必须命中同组而非新建。
// 同时验证 listPRCommits 按需调用口径（2026-10-23）：组已存在时不再拉 commits。
func TestResolvePRGroupURLRoundTrip(t *testing.T) {
	st, ctx := newTestStore(t)
	lib := seedLib(t, st, ctx, "widgets", "https://gitcode.com/acme/widgets")

	old := listPRCommitsFn
	defer func() { listPRCommitsFn = old }()
	fetchCount := 0
	listPRCommitsFn = func(_ context.Context, _ *Client, _, _ string, _ int) ([]string, error) {
		fetchCount++
		return nil, nil
	}

	gid1, created, err := resolvePRGroup(ctx, st, New(""), *lib, nil,
		mkPR("https://gitcode.com/acme/widgets/pulls/7", "修复按钮点击闪退", "open", 7), "master", "acme", "widgets")
	if err != nil || !created || gid1 == "" {
		t.Fatalf("首次建组: gid=%q created=%v err=%v", gid1, created, err)
	}
	if fetchCount != 1 {
		t.Errorf("首次建组应拉 1 次 commits（sha 去重需要）, got %d", fetchCount)
	}

	// 同一 PR 的另一 URL 形态：必须命中同组（写入侧归一后 FindGroupByPRURL 才能命中）
	gid2, created2, err := resolvePRGroup(ctx, st, New(""), *lib, nil,
		mkPR("https://gitcode.com/acme/widgets/merge_requests/7", "修复按钮点击闪退", "merged", 7), "master", "acme", "widgets")
	if err != nil {
		t.Fatalf("二次解析: %v", err)
	}
	if gid2 != gid1 || created2 {
		t.Errorf("同一 PR 两种 URL 形态应命中同组: gid1=%s gid2=%s created2=%v", gid1, gid2, created2)
	}
	if fetchCount != 1 {
		t.Errorf("组已存在不应再拉 commits（pr_commit_count 滞后到并组/重排补齐）, got %d", fetchCount)
	}
	groups, err := st.ListFixGroups(ctx, lib.ID, "", store.LibScope{})
	if err != nil {
		t.Fatalf("ListFixGroups: %v", err)
	}
	if len(groups) != 1 {
		t.Errorf("组数=%d, want 1（同 PR 不得新建第二组）", len(groups))
	}
	// merged 状态联动：组推为修复完成；代表 pr_url 为归一形态
	g, err := st.GetFixGroup(ctx, gid1)
	if err != nil || g == nil {
		t.Fatalf("GetFixGroup: %v", err)
	}
	if g.Status != "修复完成" {
		t.Errorf("merged 后组状态=%q, want 修复完成", g.Status)
	}
	if g.PRURL != "https://gitcode.com/acme/widgets/merge_requests/7" {
		t.Errorf("组 pr_url=%q, want 归一形态", g.PRURL)
	}
	if g.PRNumber != 7 {
		t.Errorf("pr_number=%d, want 7", g.PRNumber)
	}

	// 不同 PR（不同编号）不受归一影响，照常新建
	gid3, created3, err := resolvePRGroup(ctx, st, New(""), *lib, nil,
		mkPR("https://gitcode.com/acme/widgets/pulls/8", "修复别的", "open", 8), "master", "acme", "widgets")
	if err != nil || !created3 || gid3 == gid1 {
		t.Errorf("不同 PR 应新建组: gid3=%q created3=%v", gid3, created3)
	}
}

func TestAttachManualPRGroup(t *testing.T) {
	setup := func(t *testing.T) (*store.Store, context.Context, *store.Library) {
		st, ctx := newTestStore(t)
		return st, ctx, seedLib(t, st, ctx, "widgets", "https://gitcode.com/acme/widgets")
	}

	t.Run("同URL复用", func(t *testing.T) {
		st, ctx, lib := setup(t)
		gid0, err := st.CreatePRGroup(ctx, lib.ID, "修复闪退",
			"https://gitcode.com/acme/widgets/merge_requests/9", 9, "master", 0)
		if err != nil {
			t.Fatalf("CreatePRGroup: %v", err)
		}
		gid, err := AttachManualPRGroup(ctx, st, nil, lib.ID,
			"https://gitcode.com/acme/widgets/pulls/9", "修复闪退", "master")
		if err != nil || gid != gid0 {
			t.Errorf("同 URL（另一形态）应复用: gid=%q want %q err=%v", gid, gid0, err)
		}
		groups, _ := st.ListFixGroups(ctx, lib.ID, "", store.LibScope{})
		if len(groups) != 1 {
			t.Errorf("组数=%d, want 1", len(groups))
		}
	})

	t.Run("同标题并入", func(t *testing.T) {
		st, ctx, lib := setup(t)
		gid0, err := st.CreatePRGroup(ctx, lib.ID, "修复列表滑动卡顿（RN 0.72）",
			"https://gitcode.com/acme/widgets/merge_requests/10", 10, "br_rnoh0.72", 0)
		if err != nil {
			t.Fatalf("CreatePRGroup: %v", err)
		}
		gid, err := AttachManualPRGroup(ctx, st, nil, lib.ID,
			"https://gitcode.com/acme/widgets/pulls/11", "修复列表滑动卡顿（RN 0.77）", "br_rnoh0.77")
		if err != nil || gid != gid0 {
			t.Errorf("同标题应并入既有组: gid=%q want %q err=%v", gid, gid0, err)
		}
		g, _ := st.GetFixGroup(ctx, gid0)
		if g.PRURL != "https://gitcode.com/acme/widgets/merge_requests/11" {
			t.Errorf("并入后代表 pr_url=%q, want 归一后的新 PR", g.PRURL)
		}
	})

	t.Run("新建并回写PR归属", func(t *testing.T) {
		st, ctx, lib := setup(t)
		u := "https://gitcode.com/acme/widgets/pulls/21"
		title := "修复输入框失焦"
		pr, err := st.CreatePR(ctx, store.PRInput{LibraryID: &lib.ID, PRURL: &u, PRTitle: &title}, "dev1")
		if err != nil {
			t.Fatalf("CreatePR: %v", err)
		}
		gid, err := AttachManualPRGroup(ctx, st, nil, lib.ID, u, title, "master")
		if err != nil || gid == "" {
			t.Fatalf("新建组: gid=%q err=%v", gid, err)
		}
		g, _ := st.GetFixGroup(ctx, gid)
		if g == nil || g.Source != "pr" || g.PRNumber != 21 {
			t.Errorf("新建组信息错误: %+v", g)
		}
		cur, _ := st.GetPR(ctx, pr.ID)
		if cur.FixGroupID != gid {
			t.Errorf("PR 未回写归属组: fix_group_id=%q want %q", cur.FixGroupID, gid)
		}
	})

	t.Run("commit数拉取", func(t *testing.T) {
		st, ctx, lib := setup(t)
		old := listPRCommitsFn
		defer func() { listPRCommitsFn = old }()
		var gotOwner, gotRepo string
		var gotNum int
		listPRCommitsFn = func(_ context.Context, _ *Client, owner, repo string, number int) ([]string, error) {
			gotOwner, gotRepo, gotNum = owner, repo, number
			return []string{"s1", "s2", "s3"}, nil
		}
		// 4 段路径的 /pulls/ 地址：旧实现用 RepoCoords 解析必然失败（commit 数恒 0 的 bug 现场）
		gid, err := AttachManualPRGroup(ctx, st, New(""), lib.ID,
			"https://gitcode.com/acme/widgets/pulls/42", "修复 X", "master")
		if err != nil {
			t.Fatalf("AttachManualPRGroup: %v", err)
		}
		if gotOwner != "acme" || gotRepo != "widgets" || gotNum != 42 {
			t.Errorf("解析坐标=%s/%s#%d, want acme/widgets#42", gotOwner, gotRepo, gotNum)
		}
		g, _ := st.GetFixGroup(ctx, gid)
		if g.PRCommitCount != 3 {
			t.Errorf("pr_commit_count=%d, want 3", g.PRCommitCount)
		}
	})

	t.Run("无Client时commit数为0", func(t *testing.T) {
		st, ctx, lib := setup(t)
		old := listPRCommitsFn
		defer func() { listPRCommitsFn = old }()
		called := false
		listPRCommitsFn = func(_ context.Context, _ *Client, _, _ string, _ int) ([]string, error) {
			called = true
			return nil, nil
		}
		gid, err := AttachManualPRGroup(ctx, st, nil, lib.ID,
			"https://gitcode.com/acme/widgets/pulls/55", "修复 Y", "master")
		if err != nil {
			t.Fatalf("AttachManualPRGroup: %v", err)
		}
		if called {
			t.Error("c=nil 时不应拉取 commit")
		}
		g, _ := st.GetFixGroup(ctx, gid)
		if g.PRCommitCount != 0 {
			t.Errorf("pr_commit_count=%d, want 0", g.PRCommitCount)
		}
	})
}
