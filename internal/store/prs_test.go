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
