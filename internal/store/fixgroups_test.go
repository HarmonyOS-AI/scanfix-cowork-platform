// 修复组 PR 归一并组（MergeGroupInto）测试：links 迁移+dev 优先去重、pr_commit_count 不双倍、
// 重复并组幂等返回 false、跨库拒绝。
package store

import (
	"context"
	"strings"
	"testing"

	"scanfix/internal/db"
)

// newTestStore 内存 SQLite + 完整 schema/迁移（与生产 Open 同路径）。
func newTestStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	d, err := db.Open(":memory:", "")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return New(d), context.Background()
}

// seedLib 登记一个库（private/upstream 同 URL，仅供坐标解析）。
func seedLib(t *testing.T, st *Store, ctx context.Context, name, repoURL string) *Library {
	t.Helper()
	lib, err := st.CreateLibrary(ctx, LibraryInput{
		Name:            &name,
		PrivateRepoURL:  &repoURL,
		UpstreamRepoURL: &repoURL,
	}, "test")
	if err != nil {
		t.Fatalf("CreateLibrary: %v", err)
	}
	return lib
}

// insLink 直接插一条组级 fix_links（绕过 AddGroupLink 的目标存在性校验——并组去重不依赖目标行）。
func insLink(t *testing.T, st *Store, ctx context.Context, groupID, targetType, targetID, source string, createdAt int64) {
	t.Helper()
	if _, err := st.DB.ExecContext(ctx, `
		INSERT INTO fix_links(id,owner_type,owner_id,target_type,target_id,source,created_at)
		VALUES(?,?,?,?,?,?,?)`,
		newID(), "group", groupID, targetType, targetID, source, createdAt); err != nil {
		t.Fatalf("insLink: %v", err)
	}
}

// insPR 直接插一条 upstream_prs（created_at 显式指定，控制「最新 PR」口径）。
func insPR(t *testing.T, st *Store, ctx context.Context, libID, groupID, prURL, status string, createdAt int64) {
	t.Helper()
	if _, err := st.DB.ExecContext(ctx, `
		INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,status,submitted_by,submitted_at,created_at)
		VALUES(?,?,?,?,?,'test',?,?)`,
		newID(), libID, groupID, prURL, status, createdAt, createdAt); err != nil {
		t.Fatalf("insPR: %v", err)
	}
}

func linkByTarget(links []FixLink, targetID string) []FixLink {
	out := []FixLink{}
	for _, l := range links {
		if l.TargetID == targetID {
			out = append(out, l)
		}
	}
	return out
}

func TestMergeGroupInto(t *testing.T) {
	st, ctx := newTestStore(t)
	lib := seedLib(t, st, ctx, "libA", "https://gitcode.com/acme/aaa")

	target, err := st.CreatePRGroup(ctx, lib.ID, "目标组", "https://gitcode.com/acme/aaa/pulls/1", 1, "master", 2)
	if err != nil {
		t.Fatalf("CreatePRGroup target: %v", err)
	}
	source, err := st.CreatePRGroup(ctx, lib.ID, "来源组", "https://gitcode.com/acme/aaa/merge_requests/2", 2, "master", 3)
	if err != nil {
		t.Fatalf("CreatePRGroup source: %v", err)
	}
	// 写入侧归一生效：pulls/1 应已存为 merge_requests/1
	g0, err := st.GetFixGroup(ctx, target)
	if err != nil || g0 == nil {
		t.Fatalf("GetFixGroup target: %v", err)
	}
	if g0.PRURL != "https://gitcode.com/acme/aaa/merge_requests/1" {
		t.Errorf("CreatePRGroup 未归一 pr_url: %q", g0.PRURL)
	}

	// links：target 上 AI 关联 t1；source 上人工关联 t1（后建）+ AI 关联 t2
	insLink(t, st, ctx, target, "whitebox_finding", "t1", "ai", 100)
	insLink(t, st, ctx, source, "whitebox_finding", "t1", "dev", 200)
	insLink(t, st, ctx, source, "blackbox_case", "t2", "ai", 200)
	// PR：target 的评审中（旧），source 的已合入（新）→ 并组后组状态应推为修复完成
	insPR(t, st, ctx, lib.ID, target, "https://gitcode.com/acme/aaa/merge_requests/1", "评审中", 100)
	insPR(t, st, ctx, lib.ID, source, "https://gitcode.com/acme/aaa/merge_requests/2", "已合入", 200)

	ok, err := st.MergeGroupInto(ctx, target, source)
	if err != nil || !ok {
		t.Fatalf("MergeGroupInto: ok=%v err=%v", ok, err)
	}

	g, err := st.GetFixGroup(ctx, target)
	if err != nil || g == nil {
		t.Fatalf("GetFixGroup after merge: %v", err)
	}
	if g.PRCommitCount != 5 {
		t.Errorf("pr_commit_count=%d, want 5（2+3 不双倍）", g.PRCommitCount)
	}
	// t1 去重后只剩人工那条
	t1 := linkByTarget(g.Links, "t1")
	if len(t1) != 1 || t1[0].Source != "dev" {
		t.Errorf("t1 去重后应保留 dev 一条, got %+v", t1)
	}
	if len(linkByTarget(g.Links, "t2")) != 1 {
		t.Errorf("t2 应随迁到 target, links=%+v", g.Links)
	}
	if len(g.Links) != 2 {
		t.Errorf("target links 总数=%d, want 2", len(g.Links))
	}
	if g.Status != "修复完成" {
		t.Errorf("组状态=%q, want 修复完成（组内最新 PR 已合入）", g.Status)
	}
	// source 组已软删
	if sg, err := st.GetFixGroup(ctx, source); err != nil || sg != nil {
		t.Errorf("source 组应不可见: %+v err=%v", sg, err)
	}
	// PR 全部改挂 target
	prs, err := st.ListPRs(ctx, lib.ID, LibScope{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	for _, p := range prs {
		if p.FixGroupID != target {
			t.Errorf("PR %s fix_group_id=%s, want target %s", p.PRURL, p.FixGroupID, target)
		}
	}

	// 重复并同一组（并发双跑的后到者同路径）：返回 false 且计数不再加
	ok2, err := st.MergeGroupInto(ctx, target, source)
	if err != nil || ok2 {
		t.Errorf("二次并组: ok=%v err=%v, want ok=false", ok2, err)
	}
	g2, _ := st.GetFixGroup(ctx, target)
	if g2.PRCommitCount != 5 {
		t.Errorf("二次并组后 pr_commit_count=%d, want 5", g2.PRCommitCount)
	}

	// source 不存在 → false 无错误
	if ok3, err := st.MergeGroupInto(ctx, target, "no-such-group"); err != nil || ok3 {
		t.Errorf("不存在 source: ok=%v err=%v, want ok=false err=nil", ok3, err)
	}

	// 跨库并组 → 报错
	libB := seedLib(t, st, ctx, "libB", "https://gitcode.com/acme/bbb")
	gB, err := st.CreatePRGroup(ctx, libB.ID, "B组", "https://gitcode.com/acme/bbb/merge_requests/9", 9, "master", 1)
	if err != nil {
		t.Fatalf("CreatePRGroup gB: %v", err)
	}
	if _, err := st.MergeGroupInto(ctx, target, gB); err == nil || !strings.Contains(err.Error(), "跨库") {
		t.Errorf("跨库并组应报错「跨库」, got %v", err)
	}
}
