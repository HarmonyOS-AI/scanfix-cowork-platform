// 验证测试集测试（internal/store/testsuites.go + ingest.go 的 UpsertTestSuite）：
// (batch_id,path) 自然键 upsert（重提交=更新、消失用例软删、人工验证列保留）、
// dev/test 双列验证写入、批次用例计数（含可见集过滤）。
package store_test

import (
	"context"
	"testing"

	"scanfix/internal/store"
)

// mustSuiteCase 取批次内某 key 的测试集用例。
func mustSuiteCase(t *testing.T, s *store.Store, batchID, key string) store.TestSuiteCase {
	t.Helper()
	suites, err := s.ListTestSuites(context.Background(), batchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ts := range suites {
		for _, c := range ts.Cases {
			if c.CaseKey == key {
				return c
			}
		}
	}
	t.Fatalf("测试集用例 %s 不存在", key)
	return store.TestSuiteCase{}
}

func TestUpsertTestSuiteResubmitUpdates(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()

	// 首次提交：1 套 2 用例，默认双列「待测试」
	if _, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha-1",
		[]store.TestSuiteCaseIngest{
			{CaseKey: "FX-002", Title: "用例二", Related: `["C01"]`},
			{CaseKey: "FX-001", Title: "用例一"},
			{CaseKey: ""}, // 空 key 跳过
		}); err != nil {
		t.Fatal(err)
	}
	suites, err := s.ListTestSuites(ctx, batchID)
	if err != nil || len(suites) != 1 {
		t.Fatalf("应有一套测试集: err=%v len=%d", err, len(suites))
	}
	ts := suites[0]
	if ts.CommitSHA != "sha-1" || ts.Path != "fix_verify/test-cases.json" || ts.ParsedAt == 0 {
		t.Fatalf("套件元数据不符: %+v", ts)
	}
	// 用例按 case_key 排序
	if len(ts.Cases) != 2 || ts.Cases[0].CaseKey != "FX-001" || ts.Cases[1].CaseKey != "FX-002" {
		t.Fatalf("用例应按 key 排序: %+v", ts.Cases)
	}
	c2 := ts.Cases[1]
	if c2.DevResult != "待测试" || c2.TestResult != "待测试" {
		t.Fatalf("新用例双列应默认待测试: %+v", c2)
	}
	if c2.Related != `["C01"]` {
		t.Fatalf("related 应原样保留: %q", c2.Related)
	}
	suiteID := ts.ID

	// 先验证一条（验证列应在重提交后保留）
	if ok, err := s.VerifySuiteCase(ctx, c2.ID, "test", "通过", "ok", "test1"); err != nil || !ok {
		t.Fatalf("验证失败: ok=%v err=%v", ok, err)
	}

	// 重提交（同 path）：sha 更新、用例集变化（FX-002 消失→软删、新增 FX-003、FX-001 改标题）
	n, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha-2",
		[]store.TestSuiteCaseIngest{
			{CaseKey: "FX-001", Title: "用例一改"},
			{CaseKey: "FX-003", Title: "用例三"},
		})
	if err != nil || n != 2 {
		t.Fatalf("重提交: n=%d err=%v, want n=2", n, err)
	}
	suites, _ = s.ListTestSuites(ctx, batchID)
	if len(suites) != 1 || suites[0].ID != suiteID {
		t.Fatalf("同 path 重提交应复用套件: %+v", suites)
	}
	if suites[0].CommitSHA != "sha-2" {
		t.Fatalf("commit_sha 应更新: %q", suites[0].CommitSHA)
	}
	keys := []string{}
	for _, c := range suites[0].Cases {
		keys = append(keys, c.CaseKey)
	}
	if len(keys) != 2 || keys[0] != "FX-001" || keys[1] != "FX-003" {
		t.Fatalf("重提交后用例集应为 FX-001/FX-003: %v", keys)
	}
	if suites[0].Cases[0].Title != "用例一改" {
		t.Fatalf("标题应更新: %+v", suites[0].Cases[0])
	}

	// 消失的 FX-002 软删但验证列保留：复活回来应带回已验证状态
	if _, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha-3",
		[]store.TestSuiteCaseIngest{
			{CaseKey: "FX-001", Title: "用例一改"},
			{CaseKey: "FX-002", Title: "用例二回"},
			{CaseKey: "FX-003", Title: "用例三"},
		}); err != nil {
		t.Fatal(err)
	}
	back := mustSuiteCase(t, s, batchID, "FX-002")
	if back.TestResult != "通过" || back.TestBy != "test1" {
		t.Fatalf("复活用例人工验证列应保留: %+v", back)
	}
	if back.Title != "用例二回" {
		t.Fatalf("复活后产物列应更新: %+v", back)
	}

	// 不同 path → 独立套件
	if _, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/extra.json", "sha-1",
		[]store.TestSuiteCaseIngest{{CaseKey: "EX-001", Title: "额外"}}); err != nil {
		t.Fatal(err)
	}
	if suites, _ = s.ListTestSuites(ctx, batchID); len(suites) != 2 {
		t.Fatalf("不同 path 应成第二套: len=%d", len(suites))
	}
}

func TestVerifySuiteCase(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	if _, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha",
		[]store.TestSuiteCaseIngest{{CaseKey: "FX-001", Title: "验证一"}}); err != nil {
		t.Fatal(err)
	}
	c := mustSuiteCase(t, s, batchID, "FX-001")

	// role=test 只写测试列（note 统一 trim，与 ReviewRound 同口径）
	if ok, err := s.VerifySuiteCase(ctx, c.ID, "test", "不通过", " 闪退 ", "test1"); err != nil || !ok {
		t.Fatalf("测试验证失败: ok=%v err=%v", ok, err)
	}
	c = mustSuiteCase(t, s, batchID, "FX-001")
	if c.TestResult != "不通过" || c.TestNote != "闪退" || c.TestBy != "test1" || c.TestAt == 0 {
		t.Fatalf("测试列应写入: %+v", c)
	}
	if c.DevResult != "待测试" || c.DevBy != "" {
		t.Fatalf("开发列不应被测试验证触碰: %+v", c)
	}

	// role=dev 只写开发自验列
	if ok, err := s.VerifySuiteCase(ctx, c.ID, "dev", "通过", "自验过", "dev1"); err != nil || !ok {
		t.Fatalf("开发自验失败: ok=%v err=%v", ok, err)
	}
	c = mustSuiteCase(t, s, batchID, "FX-001")
	if c.DevResult != "通过" || c.DevNote != "自验过" || c.DevBy != "dev1" || c.DevAt == 0 {
		t.Fatalf("开发列应写入: %+v", c)
	}
	if c.TestResult != "不通过" {
		t.Fatalf("测试列不应被开发自验触碰: %+v", c)
	}

	// 非法 result / 非法 role / 不存在 id
	if _, err := s.VerifySuiteCase(ctx, c.ID, "test", "也许", "", "test1"); err == nil {
		t.Fatal("非法 result 应报错")
	}
	if _, err := s.VerifySuiteCase(ctx, c.ID, "admin", "通过", "", "admin"); err == nil {
		t.Fatal("非法 role 应报错")
	}
	if ok, err := s.VerifySuiteCase(ctx, "no-such-id", "test", "通过", "", "test1"); err != nil || ok {
		t.Fatalf("不存在 id 应返回 false 且无错误: ok=%v err=%v", ok, err)
	}
}

func TestTestSuiteCounts(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	if _, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha",
		[]store.TestSuiteCaseIngest{{CaseKey: "FX-001"}, {CaseKey: "FX-002"}}); err != nil {
		t.Fatal(err)
	}
	lib2 := mustLib(t, s, "other-lib")
	batch2 := mustBatch(t, s, lib2, "master_0101")
	if _, err := s.UpsertTestSuite(ctx, batch2, "fix_verify/test-cases.json", "sha",
		[]store.TestSuiteCaseIngest{{CaseKey: "FX-101"}}); err != nil {
		t.Fatal(err)
	}

	// 不限可见集：两批次各自计数
	counts, err := s.TestSuiteCounts(ctx, store.LibScope{})
	if err != nil {
		t.Fatal(err)
	}
	if counts[batchID] != 2 || counts[batch2] != 1 {
		t.Fatalf("批次计数不符: %+v", counts)
	}
	// 限定可见集 = 仅 lib2 → 只剩 batch2
	counts, err = s.TestSuiteCounts(ctx, store.LibScope{IDs: []string{lib2}, Scoped: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[batch2] != 1 {
		t.Fatalf("可见集过滤不符: %+v", counts)
	}
	// 供应商空集 = 恒假
	counts, err = s.TestSuiteCounts(ctx, store.LibScope{Scoped: true})
	if err != nil || len(counts) != 0 {
		t.Fatalf("空可见集应恒空: %+v err=%v", counts, err)
	}
}

// TestFindingIDMapAndItemKeySet 覆盖 ingest.go 的辅助查询（demo 关联解析 / 测试集 related 匹配用）。
func TestFindingIDMapAndItemKeySet(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	if _, err := s.UpsertFindings(ctx, batchID, []store.FindingIngest{{FindingKey: "C01", Title: "问题"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertDemos(ctx, batchID, []store.DemoIngest{{CaseKey: "BUG-DEMO-0001", Title: "demo"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertBlackboxCases(ctx, batchID, []store.BlackboxIngest{{CaseKey: "F-01-01", Title: "黑盒"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertGrayboxCases(ctx, batchID, []store.GrayboxIngest{{CaseKey: "GB-C01-001", Title: "灰盒"}}); err != nil {
		t.Fatal(err)
	}

	m, err := s.FindingIDMap(ctx, batchID)
	if err != nil || len(m) != 1 {
		t.Fatalf("FindingIDMap 不符: %+v err=%v", m, err)
	}
	if f := findingByKey(t, s, batchID, "C01"); m["C01"] != f.ID {
		t.Fatalf("FindingIDMap 应映射到问题 id: %+v", m)
	}

	keys, err := s.ItemKeySet(ctx, batchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"C01", "BUG-DEMO-0001", "F-01-01", "GB-C01-001"} {
		if !keys[k] {
			t.Fatalf("ItemKeySet 缺 key %s: %+v", k, keys)
		}
	}
	if len(keys) != 4 {
		t.Fatalf("ItemKeySet 应恰 4 个 key: %+v", keys)
	}

	// 软删条目不参与：收敛解析后 demo 消失，key 集同步缩小
	if _, err := s.UpsertDemos(ctx, batchID, nil); err != nil {
		t.Fatal(err)
	}
	// 空集解析不收敛（pruneGuard），demo 仍在——改用一个不同 key 收敛
	if _, err := s.UpsertDemos(ctx, batchID, []store.DemoIngest{{CaseKey: "BUG-DEMO-0002", Title: "demo2"}}); err != nil {
		t.Fatal(err)
	}
	keys, _ = s.ItemKeySet(ctx, batchID)
	if keys["BUG-DEMO-0001"] || !keys["BUG-DEMO-0002"] {
		t.Fatalf("软删条目不应留在 key 集: %+v", keys)
	}
}

// TestReportsAndLedger 覆盖批次报告（List/Get）与复核台账列表（ingest.go 尾部）。
func TestReportsAndLedger(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()

	// 报告：upsert 两份 + 本批缺失种类软删
	if err := s.UpsertReports(ctx, batchID, []store.ReportIngest{
		{Kind: "graybox", Title: "灰盒报告", Content: "灰盒正文"},
		{Kind: "demo_gen", Title: "demo-gen", Content: "正文"},
	}); err != nil {
		t.Fatal(err)
	}
	metas, err := s.ListReports(ctx, batchID)
	if err != nil || len(metas) != 2 {
		t.Fatalf("列报告失败: err=%v len=%d", err, len(metas))
	}
	// demo_gen 排序在 graybox 前（kind 固定序）
	if metas[0].Kind != "demo_gen" || metas[1].Kind != "graybox" {
		t.Fatalf("报告应按固定 kind 序: %+v", metas)
	}
	if metas[1].Title != "灰盒报告" || metas[1].Size != 12 { // 统一字节数口径（与 GetReport 一致）
		t.Fatalf("报告元数据不符: %+v", metas[1])
	}
	m, content, err := s.GetReport(ctx, batchID, "graybox")
	if err != nil || m == nil || content != "灰盒正文" {
		t.Fatalf("取报告正文失败: m=%v content=%q err=%v", m, content, err)
	}
	if m.Size != len(content) { // 列表与详情同为字节数
		t.Fatalf("GetReport size 应与正文字节数一致: %d vs %d", m.Size, len(content))
	}
	// 重 upsert 只剩 demo_gen：graybox 软删消失
	if err := s.UpsertReports(ctx, batchID, []store.ReportIngest{{Kind: "demo_gen", Title: "demo-gen2", Content: "新正文"}}); err != nil {
		t.Fatal(err)
	}
	if metas, _ = s.ListReports(ctx, batchID); len(metas) != 1 || metas[0].Kind != "demo_gen" || metas[0].Title != "demo-gen2" {
		t.Fatalf("重 upsert 后应只剩 demo_gen 且标题更新: %+v", metas)
	}
	if m, _, err := s.GetReport(ctx, batchID, "graybox"); err != nil || m != nil {
		t.Fatalf("已软删报告应查不到: m=%v err=%v", m, err)
	}

	// 复核台账：upsert + 列表回读 + 同 key 覆盖
	if _, err := s.UpsertReviewLedger(ctx, batchID, []store.LedgerIngest{
		{FindingRef: "C02", Decision: "drop", DecisionReason: "误报"},
		{FindingRef: "C01", Decision: "retain", SourceScanner: "review", CallerImpact: `["a"]`},
	}); err != nil {
		t.Fatal(err)
	}
	ledger, err := s.ListReviewLedger(ctx, batchID)
	if err != nil || len(ledger) != 2 {
		t.Fatalf("列台账失败: err=%v len=%d", err, len(ledger))
	}
	// 按 finding_ref 排序
	if ledger[0].FindingRef != "C01" || ledger[1].FindingRef != "C02" {
		t.Fatalf("台账应按 ref 排序: %+v", ledger)
	}
	if ledger[0].Decision != "retain" || ledger[0].SourceScanner != "review" || ledger[0].CallerImpact != `["a"]` {
		t.Fatalf("台账字段不符: %+v", ledger[0])
	}
	// 同 (batch,ref) 覆盖更新
	if _, err := s.UpsertReviewLedger(ctx, batchID, []store.LedgerIngest{
		{FindingRef: "C01", Decision: "drop", DecisionReason: "复核后判误报"},
	}); err != nil {
		t.Fatal(err)
	}
	ledger, _ = s.ListReviewLedger(ctx, batchID)
	if len(ledger) != 2 || ledger[0].Decision != "drop" || ledger[0].DecisionReason != "复核后判误报" {
		t.Fatalf("台账同 key 应覆盖: %+v", ledger)
	}
}
