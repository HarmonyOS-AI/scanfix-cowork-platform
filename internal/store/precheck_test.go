// AI 预审关联落库（ReplaceAILinks）测试：已确认组在事务内复查、整体丢弃迟到的 AI 结果。
package store

import (
	"testing"
)

// TestReplaceAILinksConfirmed 已确认复查移进事务内（2026-10-23 评审修复 TOCTOU）：
// 未确认组正常写入；确认后 ReplaceAILinks 既不插新行也不清旧行（整体丢弃）。
func TestReplaceAILinksConfirmed(t *testing.T) {
	st, ctx := newTestStore(t)
	lib := seedLib(t, st, ctx, "libAI", "https://gitcode.com/acme/ai")
	gid, err := st.CreatePRGroup(ctx, lib.ID, "修复 Y", "https://gitcode.com/acme/ai/pulls/8", 8, "master", 1)
	if err != nil {
		t.Fatalf("CreatePRGroup: %v", err)
	}
	idOf := func(_, key string) (string, bool) {
		switch key {
		case "F-1":
			return "tid-1", true
		case "F-2":
			return "tid-2", true
		}
		return "", false
	}
	countAI := func() int {
		t.Helper()
		var n int
		if err := st.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM fix_links WHERE owner_type='group' AND owner_id=? AND source='ai'`, gid).Scan(&n); err != nil {
			t.Fatalf("countAI: %v", err)
		}
		return n
	}

	// 未确认：正常写入
	unmatched, err := st.ReplaceAILinks(ctx, gid, []AILink{
		{TargetType: "whitebox_finding", TargetKey: "F-1", Confidence: 0.9},
		{TargetType: "whitebox_finding", TargetKey: "NOPE", Confidence: 0.1},
	}, idOf)
	if err != nil {
		t.Fatalf("ReplaceAILinks: %v", err)
	}
	if len(unmatched) != 1 || unmatched[0] != "whitebox_finding:NOPE" {
		t.Errorf("unmatched=%v, want [whitebox_finding:NOPE]", unmatched)
	}
	if n := countAI(); n != 1 {
		t.Fatalf("未确认组 AI 行数=%d, want 1", n)
	}

	// 开发确认（直接置 dev_confirmed_at）
	if _, err := st.DB.ExecContext(ctx, `UPDATE fix_groups SET dev_confirmed_at=1 WHERE id=?`, gid); err != nil {
		t.Fatalf("置确认: %v", err)
	}

	// 确认后：迟到的 AI 结果整体丢弃——新行不插、旧行不清
	if _, err := st.ReplaceAILinks(ctx, gid, []AILink{
		{TargetType: "whitebox_finding", TargetKey: "F-2", Confidence: 0.8},
	}, idOf); err != nil {
		t.Fatalf("确认后 ReplaceAILinks: %v", err)
	}
	if n := countAI(); n != 1 {
		t.Errorf("已确认组不应写入: AI 行数=%d, want 1（原有行原样保留）", n)
	}
	var tid string
	if err := st.DB.QueryRowContext(ctx,
		`SELECT target_id FROM fix_links WHERE owner_type='group' AND owner_id=? AND source='ai'`, gid).Scan(&tid); err != nil {
		t.Fatalf("查 AI 行: %v", err)
	}
	if tid != "tid-1" {
		t.Errorf("已确认组 AI 行被改动: target_id=%q, want tid-1", tid)
	}
}
