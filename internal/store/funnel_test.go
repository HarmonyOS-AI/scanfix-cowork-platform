// StatsFunnel 用例线尾段分档（2026-10-27 用例卡展开）：按关联问题最高综合状态分档计数，
// 一用例只计一次。驱动：组确认修复完成→修复完成档；测试集验证全过→验证通过档；
// 组关联 PR 合入→已合入档；PR 原库测试通过→终态档。
package store_test

import (
	"context"
	"reflect"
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
	if !reflect.DeepEqual(p, ap) {
		t.Fatalf("AllLibraryProgress 与单库全字段口径不一致:\nsingle=%+v\nall=%+v", p, ap)
	}

	// 覆盖索引批量聚合改造的多批次/多库/软删批次回归：逐批 += 归并不得漏批、串库或纳入软删批
	batch2 := mustBatch(t, s, libID, "br_0.77_0825")
	libID2 := mustLib(t, s, "other-lib")
	batch3 := mustBatch(t, s, libID2, "br_other")
	mustBatch(t, s, libID, "br_soft_deleted")
	for i, sqlq := range []string{
		`INSERT INTO whitebox_findings(id,batch_id,finding_key,title,dev_confirmed_at,dev_verdict) VALUES('f-b2','` + batch2 + `','K2','t2',100,'是问题'),('f-b3','` + batch3 + `','K3','t3',NULL,'是问题')`,
		`INSERT INTO blackbox_cases(id,batch_id,case_key,title,test_result,dev_confirm_type,dev_at) VALUES('c-b2','` + batch2 + `','BB2','bt2','不通过','库问题',100),('c-b3','` + batch3 + `','BB3','bt3','通过',NULL,NULL)`,
	} {
		if _, err := s.DB.Exec(sqlq); err != nil {
			t.Fatalf("造多批测试数据 %d 失败: %v", i, err)
		}
	}
	// 第四个批次造数据后软删，整批应不计入任何进度/统计
	var softBatch string
	if err := s.DB.QueryRow(`SELECT id FROM scan_batches WHERE branch_name='br_soft_deleted'`).Scan(&softBatch); err != nil {
		t.Fatal(err)
	}
	mustDemoCase(t, s, softBatch, "BUG-DEMO-DEL")
	if _, err := s.DB.Exec(`UPDATE scan_batches SET deleted_at=strftime('%s','now') WHERE id=?`, softBatch); err != nil {
		t.Fatal(err)
	}

	pMulti, err := s.LibraryProgress(ctx, libID)
	if err != nil {
		t.Fatal(err)
	}
	allScoped, err := s.AllLibraryProgress(ctx, store.LibScope{Scoped: true, IDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if len(allScoped) != 1 || !reflect.DeepEqual(pMulti, allScoped[libID]) {
		t.Fatalf("多批次/软删批次后 scoped AllLibraryProgress 与单库不一致:\nsingle=%+v\nall=%+v", pMulti, allScoped[libID])
	}
	allOther, _ := s.AllLibraryProgress(ctx, store.LibScope{Scoped: true, IDs: []string{libID2}})
	pOther, _ := s.LibraryProgress(ctx, libID2)
	if !reflect.DeepEqual(pOther, allOther[libID2]) {
		t.Fatalf("他库进度不得混入本库（跨批累加隔离）:\nsingle=%+v\nall=%+v", pOther, allOther[libID2])
	}

	// Stats 合并单遍条件聚合 vs 原始分项 COUNT 口径核对（含软删批次排除、NULL test_result 归为待测试）
	st, err := s.Stats(ctx, store.LibScope{})
	if err != nil {
		t.Fatal(err)
	}
	fScope := ` AND batch_id IN (SELECT id FROM scan_batches WHERE deleted_at IS NULL)`
	var fTot, fDev, fValid int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM whitebox_findings WHERE deleted_at IS NULL` + fScope).Scan(&fTot); err != nil {
		t.Fatal(err)
	}
	s.DB.QueryRow(`SELECT COUNT(*) FROM whitebox_findings WHERE deleted_at IS NULL AND dev_confirmed_at IS NOT NULL` + fScope).Scan(&fDev)
	s.DB.QueryRow(`SELECT COUNT(*) FROM whitebox_findings WHERE deleted_at IS NULL AND dev_verdict='是问题'` + fScope).Scan(&fValid)
	if st.Findings != fTot || st.FindingsDevDone != fDev || st.FindingsValid != fValid {
		t.Fatalf("Stats 白盒口径不符: got=(%d,%d,%d) want=(%d,%d,%d)", st.Findings, st.FindingsDevDone, st.FindingsValid, fTot, fDev, fValid)
	}
	for _, tc := range []struct {
		tbl       string
		tot, pend int
	}{
		{"whitebox_demos", st.DemosTotal, st.DemosPending},
		{"blackbox_cases", st.BlackboxTotal, st.BlackboxPending},
		{"graybox_cases", st.GrayboxTotal, st.GrayboxPending},
	} {
		var wt, wp int
		s.DB.QueryRow(`SELECT COUNT(*) FROM ` + tc.tbl + ` WHERE deleted_at IS NULL` + fScope).Scan(&wt)
		s.DB.QueryRow(`SELECT COUNT(*) FROM ` + tc.tbl + ` WHERE deleted_at IS NULL AND COALESCE(test_result,'待测试')='待测试'` + fScope).Scan(&wp)
		if tc.tot != wt || tc.pend != wp {
			t.Fatalf("Stats %s 口径不符: got=(%d,%d) want=(%d,%d)", tc.tbl, tc.tot, tc.pend, wt, wp)
		}
	}

	// ListAcceptance 批次 Items/Confirmed/Complete 与原 12 相关子查询公式逐批核对
	accRows, err := s.ListAcceptance(ctx, store.LibScope{})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, lr := range accRows {
		for _, ab := range lr.Batches {
			var oi, oc, ocomp int
			err := s.DB.QueryRow(`
				SELECT (SELECT COUNT(*) FROM whitebox_findings WHERE batch_id=? AND deleted_at IS NULL)
					 + (SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=? AND deleted_at IS NULL)
					 + (SELECT COUNT(*) FROM blackbox_cases WHERE batch_id=? AND deleted_at IS NULL)
					 + (SELECT COUNT(*) FROM graybox_cases WHERE batch_id=? AND deleted_at IS NULL),
					 (SELECT COUNT(*) FROM whitebox_findings WHERE batch_id=? AND deleted_at IS NULL AND (dev_confirmed_at IS NOT NULL OR test_confirmed_at IS NOT NULL))
					 + (SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=? AND deleted_at IS NULL AND (dev_at IS NOT NULL OR test_at IS NOT NULL))
					 + (SELECT COUNT(*) FROM blackbox_cases WHERE batch_id=? AND deleted_at IS NULL AND (dev_at IS NOT NULL OR test_at IS NOT NULL))
					 + (SELECT COUNT(*) FROM graybox_cases WHERE batch_id=? AND deleted_at IS NULL AND (dev_at IS NOT NULL OR test_at IS NOT NULL)),
					 (SELECT COUNT(*) FROM whitebox_findings WHERE batch_id=? AND deleted_at IS NULL)>0
				 AND (SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=? AND deleted_at IS NULL)>0
				 AND (SELECT COUNT(*) FROM blackbox_cases WHERE batch_id=? AND deleted_at IS NULL)>0
				 AND (SELECT COUNT(*) FROM graybox_cases WHERE batch_id=? AND deleted_at IS NULL)>0`,
				ab.ID, ab.ID, ab.ID, ab.ID,
				ab.ID, ab.ID, ab.ID, ab.ID,
				ab.ID, ab.ID, ab.ID, ab.ID).Scan(&oi, &oc, &ocomp)
			if err != nil {
				t.Fatal(err)
			}
			if ab.Items != oi || ab.Confirmed != oc || ab.Complete != (ocomp != 0) {
				t.Fatalf("批次 %s 摘要口径不符: got=(%d,%d,%v) want=(%d,%d,%v)", ab.ID, ab.Items, ab.Confirmed, ab.Complete, oi, oc, ocomp != 0)
			}
			checked++
		}
	}
	if checked < 3 { // 3 个活批（第 4 个软删批被排除）
		t.Fatalf("批次摘要核对样本不足: %d", checked)
	}

	// StatsFunnel 用例线/矩阵 与旧 SQL（逐行 EXISTS + 每批 7 子查询）公式对照
	fsAll, err := s.StatsFunnel(ctx, store.LibScope{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tbl, ctype, comp string
		got              store.LineFunnel
	}{
		{"whitebox_demos", "demo", "compile_status", fsAll.Demo},
		{"blackbox_cases", "blackbox", "demo_compile_status", fsAll.Blackbox},
		{"graybox_cases", "graybox", "", fsAll.Graybox},
	} {
		cexp := "0"
		if tc.comp != "" {
			cexp = `COALESCE(SUM(CASE WHEN ` + tc.comp + `='success' THEN 1 ELSE 0 END),0)`
		}
		var wT, wC, wD, wP, wL int
		q := `SELECT COUNT(*), ` + cexp + `, COALESCE(SUM(dev_result='通过'),0), COALESCE(SUM(test_result='通过'),0),
			COALESCE(SUM(CASE WHEN EXISTS(SELECT 1 FROM case_issue_links cl WHERE cl.case_type='` + tc.ctype + `' AND cl.case_id=` + tc.tbl + `.id) THEN 1 ELSE 0 END),0)
			FROM ` + tc.tbl + ` WHERE deleted_at IS NULL AND batch_id IN (SELECT id FROM scan_batches WHERE deleted_at IS NULL)`
		if err := s.DB.QueryRow(q).Scan(&wT, &wC, &wD, &wP, &wL); err != nil {
			t.Fatal(err)
		}
		if tc.comp == "" {
			wC = wT
		}
		if tc.got.Total != wT || tc.got.CompileOK != wC || tc.got.DevPass != wD || tc.got.TestPass != wP || tc.got.LinkedIssue != wL {
			t.Fatalf("漏斗 %s 口径不符: got=%+v want=(%d,%d,%d,%d,%d)", tc.tbl, tc.got, wT, wC, wD, wP, wL)
		}
	}
	type refMat struct {
		lib, label             string
		dT, bT, gT, cT, cD, cP int
	}
	var refMats []refMat
	mrefRows, err := s.DB.Query(`SELECT COALESCE(lib.name,''), b.branch_name,
		(SELECT COUNT(*) FROM whitebox_demos d WHERE d.batch_id=b.id AND d.deleted_at IS NULL),
		(SELECT COUNT(*) FROM blackbox_cases c WHERE c.batch_id=b.id AND c.deleted_at IS NULL),
		(SELECT COUNT(*) FROM graybox_cases g WHERE g.batch_id=b.id AND g.deleted_at IS NULL),
		(SELECT COUNT(*) FROM whitebox_demos d WHERE d.batch_id=b.id AND d.deleted_at IS NULL)
		  + (SELECT COUNT(*) FROM blackbox_cases c WHERE c.batch_id=b.id AND c.deleted_at IS NULL)
		  + (SELECT COUNT(*) FROM graybox_cases g WHERE g.batch_id=b.id AND g.deleted_at IS NULL),
		(SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=b.id AND deleted_at IS NULL AND dev_result='通过')
		  + (SELECT COUNT(*) FROM blackbox_cases WHERE batch_id=b.id AND deleted_at IS NULL AND dev_result='通过')
		  + (SELECT COUNT(*) FROM graybox_cases WHERE batch_id=b.id AND deleted_at IS NULL AND dev_result='通过'),
		(SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=b.id AND deleted_at IS NULL AND test_result='通过')
		  + (SELECT COUNT(*) FROM blackbox_cases WHERE batch_id=b.id AND deleted_at IS NULL AND test_result='通过')
		  + (SELECT COUNT(*) FROM graybox_cases WHERE batch_id=b.id AND deleted_at IS NULL AND test_result='通过')
		FROM scan_batches b LEFT JOIN libraries lib ON lib.id=b.library_id WHERE b.deleted_at IS NULL ORDER BY lib.name, b.created_at`)
	if err != nil {
		t.Fatal(err)
	}
	for mrefRows.Next() {
		var rm refMat
		if err := mrefRows.Scan(&rm.lib, &rm.label, &rm.dT, &rm.bT, &rm.gT, &rm.cT, &rm.cD, &rm.cP); err != nil {
			t.Fatal(err)
		}
		refMats = append(refMats, rm)
	}
	mrefRows.Close()
	if len(fsAll.Matrix) != len(refMats) {
		t.Fatalf("漏斗矩阵行数不符: got=%d want=%d", len(fsAll.Matrix), len(refMats))
	}
	for i, mr := range fsAll.Matrix {
		rm := refMats[i]
		if mr.Library != rm.lib || mr.BatchLabel != rm.label || mr.DemoTotal != rm.dT || mr.BbTotal != rm.bT || mr.GbTotal != rm.gT || mr.CaseTotal != rm.cT || mr.CaseDevPass != rm.cD || mr.CaseTestPass != rm.cP {
			t.Fatalf("漏斗矩阵第 %d 行用例口径不符: got=%+v want=%+v", i, mr, rm)
		}
	}
	// scoped 漏斗核对（仅 libID）：白盒总数与矩阵行数应等于该库活批数据
	var wfLib int
	s.DB.QueryRow(`SELECT COUNT(*) FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL WHERE f.deleted_at IS NULL AND b.library_id=?`, libID).Scan(&wfLib)
	fsScoped, err := s.StatsFunnel(ctx, store.LibScope{Scoped: true, IDs: []string{libID}})
	if err != nil || fsScoped.Whitebox.Total != wfLib {
		t.Fatalf("scoped StatsFunnel 白盒总数不符: got=%d want=%d err=%v", fsScoped.Whitebox.Total, wfLib, err)
	}
	var bCntLib int
	s.DB.QueryRow(`SELECT COUNT(*) FROM scan_batches WHERE library_id=? AND deleted_at IS NULL`, libID).Scan(&bCntLib)
	if len(fsScoped.Matrix) != bCntLib {
		t.Fatalf("scoped StatsFunnel 矩阵批数不符: got=%d want=%d", len(fsScoped.Matrix), bCntLib)
	}

	// ListAllFindings 两段式 rowid 分页 vs 单步直查（不同排序与分页边界）
	for _, tc := range []struct {
		f        store.FindingFilter
		orderSQL string
	}{
		{store.FindingFilter{Page: 1, PageSize: 2}, `f.updated_at DESC, f.finding_key`},
		{store.FindingFilter{Page: 2, PageSize: 2}, `f.updated_at DESC, f.finding_key`},
		{store.FindingFilter{Page: 1, PageSize: 3, Sort: "title", Desc: false}, `f.title ASC, f.finding_key`},
	} {
		gotPage, err := s.ListAllFindings(ctx, tc.f)
		if err != nil {
			t.Fatal(err)
		}
		rowsRef, err := s.DB.Query(`SELECT f.id FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id JOIN libraries l ON l.id=b.library_id WHERE f.deleted_at IS NULL AND b.deleted_at IS NULL AND l.deleted_at IS NULL ORDER BY `+tc.orderSQL+` LIMIT ? OFFSET ?`, tc.f.PageSize, (tc.f.Page-1)*tc.f.PageSize)
		if err != nil {
			t.Fatal(err)
		}
		var refIDs []string
		for rowsRef.Next() {
			var id string
			rowsRef.Scan(&id)
			refIDs = append(refIDs, id)
		}
		rowsRef.Close()
		var gotIDs []string
		for _, it := range gotPage.Items {
			gotIDs = append(gotIDs, it.ID)
		}
		if !reflect.DeepEqual(gotIDs, refIDs) {
			t.Fatalf("两段式分页 IDs 不符 (page=%d sort=%s): got=%v want=%v", tc.f.Page, tc.f.Sort, gotIDs, refIDs)
		}
	}

	// Derived 综合状态慢路径：全量结果与分页切片自洽、返回行 DerivedStatus 已填充且匹配筛选条件
	allD, err := s.ListAllFindings(ctx, store.FindingFilter{Derived: []string{"待确认", "需复核"}, Page: 1, PageSize: 1000})
	if err != nil || allD.Total != len(allD.Items) {
		t.Fatalf("Derived 全量结果不符: total=%d n=%d err=%v", allD.Total, len(allD.Items), err)
	}
	pD1, err := s.ListAllFindings(ctx, store.FindingFilter{Derived: []string{"待确认", "需复核"}, Page: 1, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if pD1.Total != allD.Total || len(pD1.Items) > 2 {
		t.Fatalf("Derived 分页 total 不一致: p1.total=%d all.total=%d", pD1.Total, allD.Total)
	}
	for i, it := range pD1.Items {
		if it.DerivedStatus != allD.Items[i].DerivedStatus || it.ID != allD.Items[i].ID {
			t.Fatalf("Derived 分页顺序与全量不一致 idx=%d", i)
		}
	}
}
