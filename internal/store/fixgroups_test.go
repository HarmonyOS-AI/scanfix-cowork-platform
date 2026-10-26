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

// TestAttachPRToGroupGuard 值变化守卫（2026-10-23 评审修复）：
// ① 四字段全同不写 fix_groups（updated_at 不刷——否则 AI 并组判定缓存 pair_state 每轮被击穿）；
// ② 任一字段变化才写（updated_at 由触发器刷新）；
// ③ commitCount=-1（PR commits 拉取失败、计数未知）不覆盖组上已有计数；
// ④ 组未写入时 SetPRGroupID 回写 upstream_prs 仍执行（与 fix_groups 更新解耦）。
func TestAttachPRToGroupGuard(t *testing.T) {
	st, ctx := newTestStore(t)
	lib := seedLib(t, st, ctx, "libGuard", "https://gitcode.com/acme/guard")

	prURL := "https://gitcode.com/acme/guard/pulls/5"
	gid, err := st.CreatePRGroup(ctx, lib.ID, "修复 X", prURL, 5, "master", 3)
	if err != nil {
		t.Fatalf("CreatePRGroup: %v", err)
	}
	// 哨兵：显式改 updated_at（触发器 WHEN NEW.updated_at=OLD.updated_at 不拦显式赋值）
	setUpdatedAt := func(v int64) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, `UPDATE fix_groups SET updated_at=? WHERE id=?`, v, gid); err != nil {
			t.Fatalf("setUpdatedAt: %v", err)
		}
	}
	updatedAt := func() int64 {
		t.Helper()
		var v int64
		if err := st.DB.QueryRowContext(ctx, `SELECT updated_at FROM fix_groups WHERE id=?`, gid).Scan(&v); err != nil {
			t.Fatalf("updatedAt: %v", err)
		}
		return v
	}
	commitCount := func() int {
		t.Helper()
		g, err := st.GetFixGroup(ctx, gid)
		if err != nil || g == nil {
			t.Fatalf("GetFixGroup: %v", err)
		}
		return g.PRCommitCount
	}

	// ① 字段全同：不写，updated_at 不刷
	setUpdatedAt(12345)
	if err := st.AttachPRToGroup(ctx, gid, prURL, 5, "master", 3); err != nil {
		t.Fatalf("AttachPRToGroup 全同: %v", err)
	}
	if got := updatedAt(); got != 12345 {
		t.Errorf("字段全同不应写组: updated_at=%d, want 12345（未刷）", got)
	}

	// ③ commitCount=-1：不覆盖已有计数，其他字段全同时同样不写
	if err := st.AttachPRToGroup(ctx, gid, prURL, 5, "master", -1); err != nil {
		t.Fatalf("AttachPRToGroup -1: %v", err)
	}
	if got := updatedAt(); got != 12345 {
		t.Errorf("-1 且其他字段全同不应写组: updated_at=%d, want 12345", got)
	}
	if got := commitCount(); got != 3 {
		t.Errorf("-1 不应覆盖计数: pr_commit_count=%d, want 3", got)
	}

	// ④ 组无变化时 SetPRGroupID 回写仍执行
	if _, err := st.DB.ExecContext(ctx, `
		INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,status,submitted_by,submitted_at,created_at)
		VALUES(?,?,NULL,?,'评审中','test',300,300)`,
		"pr-guard-1", lib.ID, NormalizePRURL(prURL)); err != nil {
		t.Fatalf("插未挂组 PR: %v", err)
	}
	if err := st.AttachPRToGroup(ctx, gid, prURL, 5, "master", -1); err != nil {
		t.Fatalf("AttachPRToGroup 解耦回写: %v", err)
	}
	var fg string
	if err := st.DB.QueryRowContext(ctx,
		`SELECT COALESCE(fix_group_id,'') FROM upstream_prs WHERE pr_url=?`, NormalizePRURL(prURL)).Scan(&fg); err != nil {
		t.Fatalf("查 PR 归属: %v", err)
	}
	if fg != gid {
		t.Errorf("组未写入时 PR 回写仍应执行: fix_group_id=%q, want %q", fg, gid)
	}
	if got := updatedAt(); got != 12345 {
		t.Errorf("纯回写不应刷 updated_at: %d, want 12345", got)
	}

	// ② base 变化：写，updated_at 刷新；-1 仍不动计数
	if err := st.AttachPRToGroup(ctx, gid, prURL, 5, "br_new", -1); err != nil {
		t.Fatalf("AttachPRToGroup base 变化: %v", err)
	}
	if got := updatedAt(); got == 12345 {
		t.Errorf("base 变化应刷 updated_at, 仍是哨兵 12345")
	}
	if got := commitCount(); got != 3 {
		t.Errorf("base 变化但 -1: pr_commit_count=%d, want 3", got)
	}

	// ② 计数变化：写，updated_at 刷新，计数更新
	setUpdatedAt(12345)
	if err := st.AttachPRToGroup(ctx, gid, prURL, 5, "br_new", 7); err != nil {
		t.Fatalf("AttachPRToGroup 计数变化: %v", err)
	}
	if got := updatedAt(); got == 12345 {
		t.Errorf("计数变化应刷 updated_at, 仍是哨兵 12345")
	}
	if got := commitCount(); got != 7 {
		t.Errorf("计数变化后 pr_commit_count=%d, want 7", got)
	}
}

// TestDirectPushRoundtrip direct_push 写入/读出 roundtrip + 组级 DirectPushCount 聚合计数。
func TestDirectPushRoundtrip(t *testing.T) {
	st, ctx := newTestStore(t)
	lib := seedLib(t, st, ctx, "libDP", "https://gitcode.com/acme/dp")
	branch := "br_0.72_0101"
	b, err := st.CreateBatch(ctx, lib.ID, BatchInput{BranchName: &branch}, "test")
	if err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	// 同组两条：一条直推打标、一条正常（同标题并入同组）
	mk := func(sha string) FixCommitInput {
		return FixCommitInput{SHA: sha, AuthorName: "dev1", Message: "fix: 同标题修复",
			CommittedAt: 1700000000, Files: []string{"src/a.ts"}}
	}
	in1 := mk("sha-direct")
	in1.DirectPush = true
	if _, err := st.AddFixCommit(ctx, lib.ID, b.ID, "", in1); err != nil {
		t.Fatalf("AddFixCommit direct: %v", err)
	}
	gid0, err := st.GroupIDOfCommit(ctx, b.ID, "sha-direct")
	if err != nil {
		t.Fatalf("GroupIDOfCommit: %v", err)
	}
	if _, err := st.AddFixCommit(ctx, lib.ID, b.ID, gid0, mk("sha-normal")); err != nil {
		t.Fatalf("AddFixCommit normal: %v", err)
	}
	// 自然键幂等：同 sha 重插不写（direct_push 保持首次插入值）
	if created, err := st.AddFixCommit(ctx, lib.ID, b.ID, "", in1); err != nil || created {
		t.Fatalf("重复插入应幂等跳过, created=%v err=%v", created, err)
	}
	g, err := st.GetFixGroup(ctx, gid0)
	if err != nil || g == nil {
		t.Fatalf("GetFixGroup: %v", err)
	}
	if len(g.Commits) != 2 {
		t.Fatalf("组内 commit 数 = %d, want 2", len(g.Commits))
	}
	var direct, normal int
	for _, cm := range g.Commits {
		if cm.SHA == "sha-direct" {
			direct++
			if !cm.DirectPush {
				t.Error("sha-direct 读出 DirectPush 应为 true")
			}
		} else {
			normal++
			if cm.DirectPush {
				t.Errorf("%s 读出 DirectPush 应为 false", cm.SHA)
			}
		}
	}
	if direct != 1 || normal != 1 {
		t.Errorf("直推/普通各 1 条，实际 %d/%d", direct, normal)
	}
	// 组级聚合计数（列表下发字段）
	groups, err := st.ListFixGroups(ctx, lib.ID, "", LibScope{})
	if err != nil {
		t.Fatalf("ListFixGroups: %v", err)
	}
	if len(groups) != 1 || groups[0].DirectPushCount != 1 {
		t.Errorf("DirectPushCount = %v（组数 %d）, want 1", func() any {
			if len(groups) > 0 {
				return groups[0].DirectPushCount
			}
			return nil
		}(), len(groups))
	}
}
