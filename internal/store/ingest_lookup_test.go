// 产物入库性能根因与边界测试：软删复活查询必须命中非部分索引（不全表扫描）、
// 大键集收敛不受变量上限约束、未变化不重复写、删批后不复活子行。
package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"scanfix/internal/store"
)

func TestUpsertLookupQueriesUseNonPartialIndex(t *testing.T) {
	s := newTestStore(t)
	// 与 ingest.go 中生产 SELECT 语句保持一致（完整列清单 + 相同的 WHERE/ORDER BY）。
	queries := []struct{ name, q string }{
		{"whitebox_findings", `SELECT id,COALESCE(title,''),COALESCE(problem_type,''),COALESCE(checklist_category,''),COALESCE(file,''),COALESCE(line,0),COALESCE(symbol,''),COALESCE(description,''),COALESCE(raw,''),deleted_at FROM whitebox_findings WHERE batch_id=? AND finding_key=? ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`},
		{"whitebox_demos", `SELECT id,COALESCE(finding_id,''),COALESCE(title,''),COALESCE(compile_status,''),COALESCE(hap_path,''),COALESCE(raw,''),deleted_at FROM whitebox_demos WHERE batch_id=? AND case_key=? ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`},
		{"blackbox_cases", `SELECT id,COALESCE(module_code,''),COALESCE(module_name,''),COALESCE(title,''),COALESCE(level,''),COALESCE(assertion_strength,''),COALESCE(test_steps,''),COALESCE(expected_result,''),COALESCE(demo_compile_status,''),COALESCE(raw,''),deleted_at FROM blackbox_cases WHERE batch_id=? AND case_key=? ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`},
		{"graybox_cases", `SELECT id,COALESCE(class_code,''),COALESCE(title,''),COALESCE(raw,''),deleted_at FROM graybox_cases WHERE batch_id=? AND case_key=? ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`},
		{"test_suite_cases", `SELECT id,COALESCE(title,''),COALESCE(related,''),COALESCE(raw,''),deleted_at FROM test_suite_cases WHERE suite_id=? AND case_key=? ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`},
	}
	for _, tc := range queries {
		rows, err := s.DB.Query(`EXPLAIN QUERY PLAN `+tc.q, "b1", "k1")
		if err != nil {
			t.Fatalf("%s EXPLAIN 失败: %v", tc.name, err)
		}
		planText := ""
		for rows.Next() {
			var a, b, c int
			var detail string
			if err := rows.Scan(&a, &b, &c, &detail); err != nil {
				t.Fatal(err)
			}
			planText += detail + "; "
		}
		rows.Close()
		// 必须是 SEARCH 索引查找（拒绝任何形式 SCAN：全表扫描或全索引扫描），且走 idx_*_lookup。
		if strings.Contains(planText, "SCAN ") || !strings.Contains(planText, "SEARCH ") || !strings.Contains(planText, "USING INDEX idx_") {
			t.Fatalf("%s 复活查询未走非部分索引范围查找（存在每行全表/全索引扫描风险）: %s", tc.name, planText)
		}
	}
}

func TestUpsertLargeKeySetPruneAndIndexPerformance(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()

	// 先在别的批次堆 2 万行干扰数据（含后续软删历史更真实的规模），再向目标批次 upsert 500 行。
	otherID := createExtraBatch(t, s, "other-branch")
	seed := make([]store.GrayboxIngest, 20000)
	for i := range seed {
		seed[i] = store.GrayboxIngest{CaseKey: fmt.Sprintf("GB-other-%d", i), Title: "t"}
	}
	if _, err := s.UpsertGrayboxCases(ctx, otherID, seed); err != nil {
		t.Fatalf("预置干扰数据失败: %v", err)
	}
	items := make([]store.GrayboxIngest, 500)
	for i := range items {
		items[i] = store.GrayboxIngest{CaseKey: fmt.Sprintf("GB-C01-%05d", i), Title: "灰盒", Raw: `{"a":1}`}
	}
	start := time.Now()
	n, err := s.UpsertGrayboxCases(ctx, batchID, items)
	if err != nil || n != 500 {
		t.Fatalf("500 条首次 upsert 失败: n=%d err=%v", n, err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("2 万存量下 500 条 upsert 耗时 %v 异常（疑似索引未生效退化为全表扫描）", elapsed)
	}

	// 重复同集合同内容 upsert：n=0（全跳过 UPDATE）。
	n, err = s.UpsertGrayboxCases(ctx, batchID, items)
	if err != nil || n != 0 {
		t.Fatalf("重复同内容 upsert 应 n=0 跳过更新: n=%d err=%v", n, err)
	}
	// 缩到 10 条：收敛软删 490 条正确执行。
	n, err = s.UpsertGrayboxCases(ctx, batchID, items[:10])
	if err != nil || n != 0 {
		t.Fatalf("缩容收敛 upsert 失败: n=%d err=%v", n, err)
	}
	var alive, dead int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM graybox_cases WHERE batch_id=? AND deleted_at IS NULL`, batchID).Scan(&alive); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM graybox_cases WHERE batch_id=? AND deleted_at IS NOT NULL`, batchID).Scan(&dead); err != nil {
		t.Fatal(err)
	}
	if alive != 10 || dead != 490 {
		t.Fatalf("收敛结果错误: alive=%d dead=%d, want 10 / 490", alive, dead)
	}
}

func createExtraBatch(t *testing.T, s *store.Store, branch string) string {
	t.Helper()
	libs, err := s.ListLibraries(context.Background(), store.LibScope{})
	if err != nil || len(libs) == 0 {
		t.Fatalf("找库失败: %v", err)
	}
	b, err := s.CreateBatch(context.Background(), libs[0].ID, store.BatchInput{BranchName: &branch}, "tester")
	if err != nil {
		t.Fatalf("建额外交批失败: %v", err)
	}
	return b.ID
}

func TestUpsertAllTypesSkipUnchangedAndRespectDeletedBatch(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()

	demos := []store.DemoIngest{{CaseKey: "BUG-DEMO-1", Title: "demo", Raw: "{}"}}
	bb := []store.BlackboxIngest{{CaseKey: "F-01-01", Title: "bb", Raw: "{}"}}
	gb := []store.GrayboxIngest{{CaseKey: "GB-C01-001", Title: "gb", Raw: "{}"}}
	ts := []store.TestSuiteCaseIngest{{CaseKey: "V-1", Title: "ts", Related: "[]", Raw: "{}"}}

	mustUpsert := func(label string, fn func() (int, error), want int) {
		t.Helper()
		got, err := fn()
		if err != nil || got != want {
			t.Fatalf("%s: n=%d err=%v, want n=%d err=nil", label, got, err, want)
		}
	}

	mustUpsert("demo 首插", func() (int, error) { return s.UpsertDemos(ctx, batchID, demos) }, 1)
	mustUpsert("demo 同内容幂等跳过", func() (int, error) { return s.UpsertDemos(ctx, batchID, demos) }, 0)
	mustUpsert("bb 首插", func() (int, error) { return s.UpsertBlackboxCases(ctx, batchID, bb) }, 1)
	mustUpsert("bb 同内容幂等跳过", func() (int, error) { return s.UpsertBlackboxCases(ctx, batchID, bb) }, 0)
	mustUpsert("gb 首插", func() (int, error) { return s.UpsertGrayboxCases(ctx, batchID, gb) }, 1)
	mustUpsert("gb 同内容幂等跳过", func() (int, error) { return s.UpsertGrayboxCases(ctx, batchID, gb) }, 0)
	mustUpsert("ts 首插", func() (int, error) {
		return s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha1", ts)
	}, 1)
	mustUpsert("ts 同内容幂等跳过", func() (int, error) {
		return s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha1", ts)
	}, 0)

	// 内容真变化时仍应更新。
	bb[0].Title = "bb-改"
	mustUpsert("bb 变更更新", func() (int, error) { return s.UpsertBlackboxCases(ctx, batchID, bb) }, 1)

	// 软删批次后：不得新插入或复活任何行。
	if _, err := s.DeleteBatch(ctx, batchID); err != nil {
		t.Fatalf("删批失败: %v", err)
	}
	mustBatchDeleted := func(label string, fn func() (int, error)) {
		t.Helper()
		got, err := fn()
		if got != 0 || err != store.ErrBatchDeleted {
			t.Fatalf("%s: n=%d err=%v, want n=0 err=ErrBatchDeleted", label, got, err)
		}
	}
	mustBatchDeleted("删批后 demo", func() (int, error) {
		return s.UpsertDemos(ctx, batchID, []store.DemoIngest{{CaseKey: "NEW-1", Title: "x"}})
	})
	mustBatchDeleted("删批后 bb", func() (int, error) {
		return s.UpsertBlackboxCases(ctx, batchID, []store.BlackboxIngest{{CaseKey: "NEW-1", Title: "x"}})
	})
	mustBatchDeleted("删批后 gb", func() (int, error) {
		return s.UpsertGrayboxCases(ctx, batchID, []store.GrayboxIngest{{CaseKey: "GB-NEW", Title: "x"}})
	})
	mustBatchDeleted("删批后 findings", func() (int, error) {
		return s.UpsertFindings(ctx, batchID, []store.FindingIngest{{FindingKey: "F-NEW", Title: "x"}})
	})
	mustBatchDeleted("删批后台账", func() (int, error) {
		return s.UpsertReviewLedger(ctx, batchID, []store.LedgerIngest{{FindingRef: "F-NEW", Decision: "retain"}})
	})
	mustBatchDeleted("删批后测试集", func() (int, error) {
		return s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha2", ts)
	})
	if err := s.UpsertReports(ctx, batchID, []store.ReportIngest{{Kind: "graybox", Title: "r", Content: "x"}}); err != store.ErrBatchDeleted {
		t.Fatalf("删批后 UpsertReports 应返回 ErrBatchDeleted，实际 %v", err)
	}
	var ledgerAlive, tsAliveAfter int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM whitebox_review_ledger WHERE batch_id=? AND deleted_at IS NULL`, batchID).Scan(&ledgerAlive); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM test_suite_cases WHERE deleted_at IS NULL AND suite_id IN (SELECT id FROM test_suites WHERE batch_id=?)`, batchID).Scan(&tsAliveAfter); err != nil {
		t.Fatal(err)
	}
	if ledgerAlive != 0 || tsAliveAfter != 0 {
		t.Fatalf("已删批次台账/测试集出现存活孤儿行: ledger=%d ts=%d", ledgerAlive, tsAliveAfter)
	}
	keyCols := map[string]string{"whitebox_findings": "finding_key", "whitebox_demos": "case_key", "blackbox_cases": "case_key", "graybox_cases": "case_key"}
	for tbl, kc := range keyCols {
		var cnt int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM `+tbl+` WHERE batch_id=? AND deleted_at IS NULL AND `+kc+` LIKE '%NEW%'`, batchID).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("已删批次 %s 下不应出现新存活行", tbl)
		}
	}
}

// TestUpsertTestSuiteAlivePreferredOverSoftDeleted 同 suite 预存「1 软删 + 1 存活」同 case_key 时，
// 必须命中活行（活行优先 ORDER BY），只更新活行且绝不触发部分唯一索引冲突。
func TestUpsertTestSuiteAlivePreferredOverSoftDeleted(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	if _, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha1",
		[]store.TestSuiteCaseIngest{{CaseKey: "V-1", Title: "活行", Related: "[]", Raw: "a"}}); err != nil {
		t.Fatal(err)
	}
	// 手工塞一行已软删同 case_key（模拟历史遗留一删一活）。
	var suiteID string
	if err := s.DB.QueryRow(`SELECT id FROM test_suites WHERE batch_id=?`, batchID).Scan(&suiteID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO test_suite_cases(id,suite_id,case_key,title,raw,deleted_at) VALUES('del-dup',?,?,?,?,1)`,
		suiteID, "V-1", "旧软删", "old"); err != nil {
		t.Fatal(err)
	}
	// 临时关掉同 suite 未收敛收敛干扰（保持 V-1 存活）
	n, err := s.UpsertTestSuite(ctx, batchID, "fix_verify/test-cases.json", "sha2",
		[]store.TestSuiteCaseIngest{{CaseKey: "V-1", Title: "更新后", Related: "[]", Raw: "b"}})
	if err != nil {
		t.Fatalf("一删一活下 upsert 不应撞唯一索引: %v", err)
	}
	_ = n
	var aliveTitle, aliveID string
	if err := s.DB.QueryRow(`SELECT id, title FROM test_suite_cases WHERE suite_id=? AND case_key='V-1' AND deleted_at IS NULL`, suiteID).Scan(&aliveID, &aliveTitle); err != nil {
		t.Fatal(err)
	}
	if aliveID == "del-dup" || aliveTitle != "更新后" {
		t.Fatalf("应更新原活行而非软删行: id=%s title=%s", aliveID, aliveTitle)
	}
	var total int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM test_suite_cases WHERE suite_id=? AND deleted_at IS NULL`, suiteID).Scan(&total); err != nil || total != 1 {
		t.Fatalf("活行数应为 1，实际 %d err=%v", total, err)
	}
}
