// CaseToIssue 用例转问题/关联问题 的路径测试（internal/store/cases.go）。
package store_test

import (
	"context"
	"strings"
	"testing"

	"scanfix/internal/store"
)

// mustDemoCase 造一条 demo 用例并取回 id。
func mustDemoCase(t *testing.T, s *store.Store, batchID, key string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := s.UpsertDemos(ctx, batchID, []store.DemoIngest{{CaseKey: key, Title: "演示 " + key}}); err != nil {
		t.Fatal(err)
	}
	cs, err := s.ListCases(ctx, batchID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.CaseKey == key {
			return c.ID
		}
	}
	t.Fatalf("用例 %s 未入库", key)
	return ""
}

func TestCaseToIssueTransferDevOK(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-0001")

	// devOK=true 转出：verdict 默认「是问题」，确认归因齐全，dev_* 字段写入
	fid, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{
		Title: "转出问题", ProblemType: "功能异常", Severity: "L1",
		RootCause: "根因", RefLinks: "https://x", FixPlan: "方案", ConfirmType: "库问题",
	}, true, "dev1")
	if err != nil {
		t.Fatalf("转出失败: %v", err)
	}
	d, err := s.GetIssue(ctx, fid)
	if err != nil || d == nil {
		t.Fatalf("转出问题应存在: d=%v err=%v", d, err)
	}
	if d.ProblemType != "case_found" || d.FindingKey != "P-001" {
		t.Fatalf("转出问题类型/编号不符: %+v", d.Finding)
	}
	if d.DevVerdict != "是问题" || d.DevConfirmedBy != "dev1" || d.DevConfirmedAt == 0 {
		t.Fatalf("devOK 转出应默认是问题且归因齐全: verdict=%q by=%q at=%d", d.DevVerdict, d.DevConfirmedBy, d.DevConfirmedAt)
	}
	if d.DevProblemType != "功能异常" || d.DevSeverity != "L1" || d.DevRootCause != "根因" || d.DevFixPlan != "方案" {
		t.Fatalf("dev_* 问题字段应写入: %+v", d.Finding)
	}
	if d.DerivedStatus != "待修复" {
		t.Fatalf("是问题且无修复组应派生待修复: %q", d.DerivedStatus)
	}
	// source link + 来源用例反查
	if d.SourceCaseType != "demo" || d.SourceCaseID != caseID || d.SourceCaseKey != "BUG-DEMO-0001" || d.SourceCaseBy != "dev1" {
		t.Fatalf("来源用例反查不符: %+v", d)
	}
	// 顺带写用例确认类型
	c, err := s.GetCase(ctx, "demo", caseID)
	if err != nil || c == nil {
		t.Fatal(err)
	}
	if c.DevConfirmType != "库问题" {
		t.Fatalf("用例确认类型应写入: %q", c.DevConfirmType)
	}
	if len(c.LinkedIssues) != 1 || c.LinkedIssues[0].Role != "source" || c.LinkedIssues[0].FindingID != fid {
		t.Fatalf("source 关联不符: %+v", c.LinkedIssues)
	}
}

func TestCaseToIssueTransferNotDev(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-0001")

	// devOK=false（测试转出）：强制「待确认」，dev_* 字段不落，即使传了 verdict 也无效
	fid, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{
		Title: "测试转出", Verdict: "是问题", ProblemType: "功能异常", Severity: "L0",
	}, false, "test1")
	if err != nil {
		t.Fatalf("转出失败: %v", err)
	}
	d, err := s.GetIssue(ctx, fid)
	if err != nil || d == nil {
		t.Fatal(err)
	}
	if d.DevVerdict != "待确认" || d.DevConfirmedBy != "" || d.DevConfirmedAt != 0 {
		t.Fatalf("非 dev 转出应待确认且无归因: %+v", d.Finding)
	}
	if d.DevProblemType != "" || d.DevSeverity != "" {
		t.Fatalf("非 dev 转出不写 dev_* 字段: %+v", d.Finding)
	}
	if d.DerivedStatus != "待确认" {
		t.Fatalf("派生状态应待确认: %q", d.DerivedStatus)
	}
}

func TestCaseToIssueTransferPSeqAndRepeat(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-0001")

	// 对称 M:N（迁移 0025）：允许一转多，重复转出不复用旧问题而是新建
	id1, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{Title: "一"}, true, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{Title: "二"}, true, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	if id1 == id2 {
		t.Fatal("重复转出应新建问题（对称 M:N 允许一转多），不应复用")
	}
	d1, _ := s.GetIssue(ctx, id1)
	d2, _ := s.GetIssue(ctx, id2)
	if d1.FindingKey != "P-001" || d2.FindingKey != "P-002" {
		t.Fatalf("P-NNN 编号应递增: %q %q", d1.FindingKey, d2.FindingKey)
	}

	// 编号不复用：软删 P-002（解除关联后删转出问题）再转出 → P-003 而非回收 P-002
	if _, _, err := s.UnlinkCaseIssue(ctx, "demo", caseID, id2); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteCaseFoundIssue(ctx, id2); err != nil || !ok {
		t.Fatalf("删除零关联转出问题失败: ok=%v err=%v", ok, err)
	}
	id3, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{Title: "三"}, true, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	d3, _ := s.GetIssue(ctx, id3)
	if d3.FindingKey != "P-003" {
		t.Fatalf("软删行不占位但也不回收编号（全表 MAX 取号）: got %q, want P-003", d3.FindingKey)
	}
}

func TestCaseToIssueRelateExisting(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-0001")
	if _, err := s.UpsertFindings(ctx, batchID, []store.FindingIngest{{FindingKey: "C01", Title: "扫描问题"}}); err != nil {
		t.Fatal(err)
	}
	target := findingByKey(t, s, batchID, "C01")

	// 关联既有问题（role=related）
	got, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{FindingID: target.ID}, true, "test1")
	if err != nil {
		t.Fatalf("关联既有问题失败: %v", err)
	}
	if got != target.ID {
		t.Fatalf("关联应返回目标问题 id: got %s, want %s", got, target.ID)
	}
	// 重复关联同问题同角色被拒
	if _, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{FindingID: target.ID}, true, "test1"); err == nil {
		t.Fatal("重复关联同问题应被拒")
	}
	// source+related 共存：关联过的用例仍可转出新问题
	if _, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{Title: "再转出"}, true, "dev1"); err != nil {
		t.Fatalf("source+related 应共存: %v", err)
	}
	c, _ := s.GetCase(ctx, "demo", caseID)
	if len(c.LinkedIssues) != 2 {
		t.Fatalf("应同时存在 related+source 两条关联: %+v", c.LinkedIssues)
	}
}

func TestCaseToIssueRelateGuards(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-0001")
	if _, err := s.UpsertFindings(ctx, batchID, []store.FindingIngest{{FindingKey: "C01", Title: "扫描问题"}}); err != nil {
		t.Fatal(err)
	}
	target := findingByKey(t, s, batchID, "C01")

	// 非问题关闭的既有问题不能再关联
	if ok, err := s.DevConfirm(ctx, target.ID, "非问题", "", "", "", "", "", "", "", "", "", "dev1"); err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{FindingID: target.ID}, true, "dev1"); err == nil ||
		!strings.Contains(err.Error(), "非问题") {
		t.Fatalf("关联非问题关闭的问题应被拒: %v", err)
	}

	// 跨批次问题不能关联
	batch2 := mustBatch(t, s, libID, "br_rnoh0.77_0901")
	if _, err := s.UpsertFindings(ctx, batch2, []store.FindingIngest{{FindingKey: "X01", Title: "别批问题"}}); err != nil {
		t.Fatal(err)
	}
	fs, err := s.ListFindings(ctx, batch2)
	if err != nil || len(fs) != 1 {
		t.Fatal(err)
	}
	if _, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{FindingID: fs[0].ID}, true, "dev1"); err == nil ||
		!strings.Contains(err.Error(), "不存在或不属于本批次") {
		t.Fatalf("跨批次关联应被拒: %v", err)
	}

	// 非法 verdict / confirm_type
	if _, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{Verdict: "也许"}, true, "dev1"); err == nil {
		t.Fatal("非法 verdict 应被拒")
	}
	if _, err := s.CaseToIssue(ctx, "demo", caseID, store.CaseToIssueInput{ConfirmType: "瞎填"}, true, "dev1"); err == nil {
		t.Fatal("非法 confirm_type 应被拒")
	}
	// 用例不存在
	if _, err := s.CaseToIssue(ctx, "demo", "no-such-id", store.CaseToIssueInput{}, true, "dev1"); err == nil {
		t.Fatal("用例不存在应报错")
	}
}

// TestListCasesMalformedRaw 回归：raw 不一定是 JSON（markdown 表格行/TS 源码兜底通道存原文片段），
// 列表查询的 class_name 提取必须 json_valid 守卫，非 JSON raw 不报错、class_name 为空（2026-10-26「malformed JSON」事故）。
func TestListCasesMalformedRaw(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	if _, err := s.UpsertGrayboxCases(ctx, batchID, []store.GrayboxIngest{
		{CaseKey: "GB-C01-001", ClassCode: "C01", Title: "markdown 兜底行", Raw: "| GB-C01-001 | 场景 | APIs | 断言 |"},
		{CaseKey: "GB-C01-002", ClassCode: "C02", Title: "JSON 正常行", Raw: `{"class_name":"Foo.bar"}`},
	}); err != nil {
		t.Fatal(err)
	}
	cs, err := s.ListCases(ctx, batchID, "graybox")
	if err != nil {
		t.Fatalf("非 JSON raw 不应拖垮列表查询: %v", err)
	}
	if len(cs) != 2 {
		t.Fatalf("用例数不对: %d", len(cs))
	}
	for _, c := range cs {
		if c.CaseKey == "GB-C01-001" && c.ClassName != "" {
			t.Fatalf("非 JSON raw 的 class_name 应为空, 实际 %q", c.ClassName)
		}
		if c.CaseKey == "GB-C01-002" && c.ClassName != "Foo.bar" {
			t.Fatalf("JSON raw 的 class_name 提取不对: %q", c.ClassName)
		}
	}
}
