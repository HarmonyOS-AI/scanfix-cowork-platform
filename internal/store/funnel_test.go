// StatsFunnel 用例线尾段分档（2026-10-27 用例卡展开）：按关联问题最高综合状态分档计数，
// 一用例只计一次。驱动：组确认修复完成→修复完成档；测试集验证全过→验证通过档；
// 组关联 PR 合入→已合入档；PR 原库测试通过→终态档。
package store_test

import (
	"context"
	"testing"

	"scanfix/internal/store"
)

// strPtr 测试内联字符串指针。
func strPtr(s string) *string { return &s }

func TestFunnelCaseClosureStages(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-F01")

	// 转出问题（verdict 默认「是问题」，source 关联）
	fid, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{Title: "转出问题"}, true, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	fs, err := s.StatsFunnel(ctx, store.LibScope{})
	if err != nil {
		t.Fatal(err)
	}
	if fs.Demo.LinkedIssue != 1 || fs.Demo.FixDone != 0 || fs.Demo.Verified != 0 {
		t.Fatalf("转出后：关联=1 修复完成=0 验证=0, 实际 %+v", fs.Demo)
	}

	// 挂修复组（PR 组，待确认）→ 修复中：分档仍 0
	gid, err := s.CreatePRGroup(ctx, libID, "修复组", "https://gitcode.com/acme/aaa/pulls/9", 9, "master", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddGroupLink(ctx, gid, "whitebox_finding", fid); err != nil {
		t.Fatal(err)
	}
	fs, _ = s.StatsFunnel(ctx, store.LibScope{})
	if fs.Demo.FixDone != 0 || fs.Demo.Verified != 0 {
		t.Fatalf("挂组未完成时：修复完成=0 验证=0, 实际 %+v", fs.Demo)
	}
	// 组确认修复完成 → 问题抬到「修复完成」档
	if _, err := s.ConfirmFixGroup(ctx, gid, "修复完成", nil, "dev1"); err != nil {
		t.Fatal(err)
	}
	fs, _ = s.StatsFunnel(ctx, store.LibScope{})
	if fs.Demo.FixDone != 1 || fs.Demo.Verified != 0 || fs.Demo.Merged != 0 {
		t.Fatalf("组确认后：修复完成=1 验证=0 合入=0, 实际 %+v", fs.Demo)
	}

	// 验证测试集 related 该问题（写 finding_key）+ 测试全通过 → 验证通过
	var fkey string
	if err := s.DB.QueryRow(`SELECT finding_key FROM whitebox_findings WHERE id=?`, fid).Scan(&fkey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha1",
		[]store.TestSuiteCaseIngest{{CaseKey: "FX-1", Title: "验证", Related: `["` + fkey + `"]`}}); err != nil {
		t.Fatal(err)
	}
	var suiteCaseID string
	if err := s.DB.QueryRow(`SELECT c.id FROM test_suite_cases c JOIN test_suites ts ON ts.id=c.suite_id WHERE ts.batch_id=?`, batchID).Scan(&suiteCaseID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifySuiteCase(ctx, suiteCaseID, "test", "通过", "", "test1"); err != nil {
		t.Fatal(err)
	}
	fs, _ = s.StatsFunnel(ctx, store.LibScope{})
	if fs.Demo.FixDone != 1 || fs.Demo.Verified != 1 || fs.Demo.Merged != 0 || fs.Demo.Closed != 1 {
		t.Fatalf("验证通过后：修复完成=1 验证=1 合入=0 闭环(兼容)=1, 实际 %+v", fs.Demo)
	}

	// 组关联 PR 合入 → 已合入档（PR 经 fix_group_id 挂到本组；pr_url 须指向库的扫描仓）
	pr, err := s.CreatePR(ctx, store.PRInput{
		LibraryID:  &libID,
		FixGroupID: &gid,
		PRURL:      strPtr("https://gitcode.test/example-scan/demo-lib/pulls/9"),
		Status:     strPtr("已合入"),
	}, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	fs, _ = s.StatsFunnel(ctx, store.LibScope{})
	if fs.Demo.Merged != 1 || fs.Demo.UpstreamPassed != 0 || fs.Demo.Verified != 1 {
		t.Fatalf("PR 合入后：合入=1 原库通过=0 验证=1, 实际 %+v", fs.Demo)
	}

	// 原库测试通过 → 终态档
	if _, err := s.UpdatePR(ctx, pr.ID, store.PRInput{UpstreamTestResult: strPtr("通过")}, "test1"); err != nil {
		t.Fatal(err)
	}
	fs, _ = s.StatsFunnel(ctx, store.LibScope{})
	if fs.Demo.UpstreamPassed != 1 || fs.Demo.Merged != 1 || fs.Demo.FixDone != 1 {
		t.Fatalf("原库通过后：原库=1 合入=1 修复完成=1, 实际 %+v", fs.Demo)
	}
}

// TestLibraryProgressCaseTriple 工作台用例两行三列口径（2026-10-28 用户定）：
// 测=不通过数·已执行/总数；开=库问题数·已确认/总数。已执行/已确认含不通过。
func TestLibraryProgressCaseTriple(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-TRI")
	// 测试不通过 + 开发确认库问题
	if _, err := s.CaseConfirm(ctx, "demo", caseID, "test", "不通过", "现象", "", "", "", "", "", "", "", "", "", "test1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CaseConfirm(ctx, "demo", caseID, "dev", "不通过", "", "", "", "", "", "", "", "", "", "库问题", "dev1"); err != nil {
		t.Fatal(err)
	}
	p, err := s.LibraryProgress(ctx, libID)
	if err != nil {
		t.Fatal(err)
	}
	if p.DemoTotal != 1 || p.DemoTested != 1 || p.DemoDeved != 1 || p.DemoTestFail != 1 || p.DemoLibIssue != 1 {
		t.Fatalf("两行三列口径异常: total=%d tested=%d deved=%d testFail=%d libIssue=%d",
			p.DemoTotal, p.DemoTested, p.DemoDeved, p.DemoTestFail, p.DemoLibIssue)
	}
	// 工作台批量接口同口径（此前只在单库接口补过字段导致页面 0 的回归）
	all, err := s.AllLibraryProgress(ctx, store.LibScope{})
	if err != nil {
		t.Fatal(err)
	}
	ap := all[libID]
	if ap == nil || ap.DemoTested != 1 || ap.DemoDeved != 1 || ap.DemoTestFail != 1 || ap.DemoLibIssue != 1 {
		t.Fatalf("AllLibraryProgress 口径异常: %+v", ap)
	}
}
