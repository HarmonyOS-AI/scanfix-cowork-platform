// UpdatePR 的 fix_group_id 同库校验（与 CreatePR 同口径，权限 G3 多对象规则）。
package store

import (
	"strings"
	"testing"
)

func TestUpdatePRFixGroupLibraryCheck(t *testing.T) {
	st, ctx := newTestStore(t)
	libA := seedLib(t, st, ctx, "libA", "https://gitcode.com/acme/aaa")
	libB := seedLib(t, st, ctx, "libB", "https://gitcode.com/acme/bbb")

	prURL := "https://gitcode.com/acme/aaa/pulls/1"
	pr, err := st.CreatePR(ctx, PRInput{LibraryID: &libA.ID, PRURL: &prURL}, "dev1")
	if err != nil {
		t.Fatalf("CreatePR: %v", err)
	}

	// 跨库组 id → 拒绝，PR 原状不动
	gB, err := st.CreatePRGroup(ctx, libB.ID, "B组", "https://gitcode.com/acme/bbb/merge_requests/5", 5, "master", 0)
	if err != nil {
		t.Fatalf("CreatePRGroup gB: %v", err)
	}
	if _, err := st.UpdatePR(ctx, pr.ID, PRInput{FixGroupID: &gB}, "dev1"); err == nil ||
		!strings.Contains(err.Error(), "不一致") {
		t.Fatalf("跨库组应拒绝（不一致）, got %v", err)
	}
	if cur, _ := st.GetPR(ctx, pr.ID); cur.FixGroupID != "" {
		t.Errorf("跨库拒绝后 fix_group_id 应保持空, got %q", cur.FixGroupID)
	}

	// 同库组 → 正常
	gA, err := st.CreatePRGroup(ctx, libA.ID, "A组", "https://gitcode.com/acme/aaa/merge_requests/6", 6, "master", 0)
	if err != nil {
		t.Fatalf("CreatePRGroup gA: %v", err)
	}
	upd, err := st.UpdatePR(ctx, pr.ID, PRInput{FixGroupID: &gA}, "dev1")
	if err != nil {
		t.Fatalf("同库组应成功: %v", err)
	}
	if upd.FixGroupID != gA {
		t.Errorf("fix_group_id=%q, want %q", upd.FixGroupID, gA)
	}

	// 组已软删 → 拒绝（不存在）
	gDel, err := st.CreatePRGroup(ctx, libA.ID, "待删组", "https://gitcode.com/acme/aaa/merge_requests/7", 7, "master", 0)
	if err != nil {
		t.Fatalf("CreatePRGroup gDel: %v", err)
	}
	if ok, err := st.DeleteFixGroup(ctx, gDel); err != nil || !ok {
		t.Fatalf("DeleteFixGroup: ok=%v err=%v", ok, err)
	}
	if _, err := st.UpdatePR(ctx, pr.ID, PRInput{FixGroupID: &gDel}, "dev1"); err == nil ||
		!strings.Contains(err.Error(), "不存在") {
		t.Fatalf("已删组应拒绝（不存在）, got %v", err)
	}

	// 清空关联（空串）→ 允许
	empty := ""
	upd2, err := st.UpdatePR(ctx, pr.ID, PRInput{FixGroupID: &empty}, "dev1")
	if err != nil {
		t.Fatalf("清空关联应成功: %v", err)
	}
	if upd2.FixGroupID != "" {
		t.Errorf("清空后 fix_group_id=%q, want 空", upd2.FixGroupID)
	}
}

// SetPRGroupID 库限定 + FindPRLibraryByURL 粘性查询（2026-10-26 归属漂移事故回归：
// 同 URL 多库各一行时，按 URL 回写组 id 曾把别库行一并污染）。
func TestSetPRGroupIDScopedByLibrary(t *testing.T) {
	st, ctx := newTestStore(t)
	mkLib := func(name, pkg string) *Library {
		t.Helper()
		l, err := st.CreateLibrary(ctx, LibraryInput{Name: strPtr2(name), PrivateRepoURL: strPtr2("https://gitcode.com/acme/mono"), UpstreamRepoURL: strPtr2("https://gitcode.com/acme/mono"), Pkg: strPtr2(pkg)}, "test")
		if err != nil {
			t.Fatalf("CreateLibrary %s: %v", name, err)
		}
		return l
	}
	libA := mkLib("aaa", "pkga")
	libB := mkLib("bbb", "pkgb") // 同仓多库（不同包）
	url := "https://gitcode.com/acme/mono/merge_requests/7"
	if _, _, err := st.UpsertPRAuto(ctx, libA.ID, url, "t", "u", "master", "评审中", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.UpsertPRAuto(ctx, libB.ID, url, "t", "u", "master", "评审中", ""); err != nil {
		t.Fatal(err)
	}
	gB, err := st.CreatePRGroup(ctx, libB.ID, "B组", url, 7, "master", 0)
	if err != nil {
		t.Fatal(err)
	}
	// 归 B 库组：只许改 B 行，A 行不动
	if err := st.SetPRGroupID(ctx, gB, url); err != nil {
		t.Fatal(err)
	}
	var gA, gB2 string
	if err := st.DB.QueryRow(`SELECT COALESCE(fix_group_id,'') FROM upstream_prs WHERE library_id=?`, libA.ID).Scan(&gA); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRow(`SELECT COALESCE(fix_group_id,'') FROM upstream_prs WHERE library_id=?`, libB.ID).Scan(&gB2); err != nil {
		t.Fatal(err)
	}
	if gA != "" {
		t.Errorf("别库行被污染: A.fix_group_id=%q", gA)
	}
	if gB2 != gB {
		t.Errorf("本库行未回写: B.fix_group_id=%q want %q", gB2, gB)
	}

	// 粘性查询：两行都存在 → 返回先入库的库；集合外/无行 → 空
	got, err := st.FindPRLibraryByURL(ctx, []string{libA.ID, libB.ID}, url)
	if err != nil || (got != libA.ID && got != libB.ID) {
		t.Fatalf("FindPRLibraryByURL: got %q err %v", got, err)
	}
	if got, _ := st.FindPRLibraryByURL(ctx, []string{libA.ID}, "https://gitcode.com/acme/mono/merge_requests/999"); got != "" {
		t.Errorf("不存在的 PR 应返回空, got %q", got)
	}
	if got, _ := st.FindPRLibraryByURL(ctx, nil, url); got != "" {
		t.Errorf("空库集合应返回空, got %q", got)
	}
}

// strPtr2 测试内联字符串指针（seedLib 不适用同仓多包场景）。
func strPtr2(s string) *string { return &s }
