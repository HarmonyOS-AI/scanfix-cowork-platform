// 统计漏斗与库进度聚合（终版单一口径：有效 = dev_verdict='是问题'，白盒仅开发单侧确认）。
package store

import (
	"context"
	"strings"
)

// LineFunnel 用例线（黑盒/灰盒）漏斗。
type LineFunnel struct {
	Total          int `json:"total"`           // 生成用例
	CompileOK      int `json:"compile_ok"`      // Demo 编译成功（灰盒=强制编译通过）
	DevPass        int `json:"dev_pass"`        // 开发执行通过
	TestPass       int `json:"test_pass"`       // 测试执行通过
	LinkedIssue    int `json:"linked_issue"`    // 不通过→关联/转出问题
	Closed         int `json:"closed"`          // 随修复闭环（关联问题已达验证通过及以后；=Verified，保留兼容）
	FixDone        int `json:"fix_done"`        // 关联问题 ≥ 修复完成
	Verified       int `json:"verified"`        // 关联问题 ≥ 验证通过
	Merged         int `json:"merged"`          // 关联问题 ≥ 已合入
	UpstreamPassed int `json:"upstream_passed"` // 关联问题 ≥ 原库测试通过（终态）
}

// WhiteboxFunnel 白盒 10 阶段漏斗。
type WhiteboxFunnel struct {
	Total          int `json:"total"`           // 扫描发现
	DevValid       int `json:"dev_valid"`       // 确认有效（dev_verdict='是问题'，终版单一口径）
	Linked         int `json:"linked"`          // 挂修复组
	FixDone        int `json:"fix_done"`        // 修复完成
	Verified       int `json:"verified"`        // 测试集验证通过
	PRSubmitted    int `json:"pr_submitted"`    // 原库 PR 已提交
	Merged         int `json:"merged"`          // 原库已合入
	UpstreamPassed int `json:"upstream_passed"` // 原库测试通过（终态）
}

// MatrixRow 按库过程矩阵一行。
type MatrixRow struct {
	Library        string `json:"library"`
	BatchLabel     string `json:"batch_label"`
	Found          int    `json:"found"`
	DemoTotal      int    `json:"demo_total"` // 白盒 Demo 用例数
	BbTotal        int    `json:"bb_total"`   // 黑盒用例数
	GbTotal        int    `json:"gb_total"`   // 灰盒用例数
	Valid          int    `json:"valid"`
	FixDone        int    `json:"fix_done"`
	Verified       int    `json:"verified"`
	PRSubmitted    int    `json:"pr_submitted"`
	Merged         int    `json:"merged"`
	UpstreamPassed int    `json:"upstream_passed"`
	CaseDevPass    int    `json:"case_dev_pass"`
	CaseTestPass   int    `json:"case_test_pass"`
	CaseTotal      int    `json:"case_total"`
}

// FunnelStats 统计页全部数据。
type FunnelStats struct {
	Whitebox WhiteboxFunnel `json:"whitebox"`
	Demo     LineFunnel     `json:"demo"`
	Blackbox LineFunnel     `json:"blackbox"`
	Graybox  LineFunnel     `json:"graybox"`
	Matrix   []MatrixRow    `json:"matrix"`
}

// 终态序：用于「随修复闭环」「验证通过及以后」的阶段比较。
var stageOrder = map[string]int{
	"待确认": 0, "非问题关闭": 0, "待修复": 1, "修复中": 2, "修复完成": 3,
	"验证通过": 4, "PR已提交": 5, "已合入": 6, "原库测试通过": 7,
}

// StatsFunnel 全量漏斗统计（遍历全部未删问题做链式派生；规模 < 万级可接受；sc 可见库集合过滤，权限 G4）。
func (s *Store) StatsFunnel(ctx context.Context, sc LibScope) (*FunnelStats, error) {
	fs := &FunnelStats{Matrix: []MatrixRow{}}
	if sc.Scoped && len(sc.IDs) == 0 {
		return fs, nil // 空交集直接零统计，避免 loadChainsBatch 把空切片当全量加载
	}

	// 可见集内全部未删问题（带批次/库归属）
	fArgs := []any{}
	fCond := sc.SQL("b.library_id", &fArgs)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id,f.finding_key,f.batch_id,b.library_id,
		       COALESCE(f.dev_verdict,'待确认')
		FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.deleted_at IS NULL`+fCond, fArgs...)
	if err != nil {
		return nil, err
	}
	type frow struct{ id, key, batchID, libID, dev string }
	all := []frow{}
	for rows.Next() {
		var f frow
		if err := rows.Scan(&f.id, &f.key, &f.batchID, &f.libID, &f.dev); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, f)
	}
	rows.Close()

	// 批量链式加载（消灭逐条 N+1；scoped 时只加载可见集内问题的链，不碰他方库数据）
	chainIDs := []string(nil)
	if sc.Scoped {
		chainIDs = make([]string, len(all))
		for i := range all {
			chainIDs[i] = all[i].id
		}
	}
	chains, err := s.loadChainsBatch(ctx, chainIDs)
	if err != nil {
		return nil, err
	}
	// 每条问题派生综合状态，累计漏斗 + 矩阵
	type matAgg struct {
		found, valid, fixDone, verified, prSub, merged, upPassed int
	}
	mat := map[string]*matAgg{} // key batchID
	statusByFinding := map[string]string{}
	for _, f := range all {
		chain := chains[f.id]
		if chain == nil {
			chain = &findingChain{}
		}
		st := deriveFindingStatus(f.dev, chain.GroupStatuses, chain.VerifyTotal, chain.VerifyPass, chain.LatestPRStatus, chain.LatestUpstreamRes, chain.LatestRound)
		statusByFinding[f.id] = st
		fs.Whitebox.Total++
		if f.dev == "是问题" {
			fs.Whitebox.DevValid++
		}
		m := mat[f.batchID]
		if m == nil {
			m = &matAgg{}
			mat[f.batchID] = m
		}
		m.found++
		if stageOrder[st] >= 1 && st != "非问题关闭" {
			m.valid++
		}
		if stageOrder[st] >= 2 {
			fs.Whitebox.Linked++
		}
		if stageOrder[st] >= 3 {
			fs.Whitebox.FixDone++
			m.fixDone++
		}
		if stageOrder[st] >= 4 {
			fs.Whitebox.Verified++
			m.verified++
		}
		if stageOrder[st] >= 5 {
			fs.Whitebox.PRSubmitted++
			m.prSub++
		}
		if stageOrder[st] >= 6 {
			fs.Whitebox.Merged++
			m.merged++
		}
		if stageOrder[st] >= 7 {
			fs.Whitebox.UpstreamPassed++
			m.upPassed++
		}
	}

	// 用例线漏斗（白盒 demo/黑盒/灰盒 三线同口径；矩阵用例总数也含 demo）
	// 可见集过滤：用例经批次挂库（权限 G4）
	batchScope := func(args *[]any) string {
		return ` AND batch_id IN (SELECT id FROM scan_batches WHERE deleted_at IS NULL` + sc.SQL("library_id", args) + `)`
	}
	caseStats := func(table, caseType string, lf *LineFunnel) error {
		tArgs := []any{}
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE deleted_at IS NULL`+batchScope(&tArgs), tArgs...).Scan(&lf.Total); err != nil {
			return err
		}
		// 「已关联问题」= case_issue_links 存在记录（EXISTS 天然防一用例多 link 重复计数，修正点 10）
		linkedSQL := `EXISTS(SELECT 1 FROM case_issue_links cl WHERE cl.case_type='` + caseType + `' AND cl.case_id=` + table + `.id)`
		compileCol := map[string]string{"whitebox_demos": "compile_status", "blackbox_cases": "demo_compile_status", "graybox_cases": "''"}[table] // 灰盒强制编译，产物存在即通过
		qArgs := []any{}
		q := `SELECT
			COALESCE(SUM(CASE WHEN ` + compileCol + `='success' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN dev_result='通过' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN test_result='通过' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN ` + linkedSQL + ` THEN 1 ELSE 0 END),0)
			FROM ` + table + ` WHERE deleted_at IS NULL` + batchScope(&qArgs)
		if table == "graybox_cases" {
			lf.CompileOK = lf.Total
			gArgs := []any{}
			return s.DB.QueryRowContext(ctx, `SELECT
				COALESCE(SUM(CASE WHEN dev_result='通过' THEN 1 ELSE 0 END),0),
				COALESCE(SUM(CASE WHEN test_result='通过' THEN 1 ELSE 0 END),0),
				COALESCE(SUM(CASE WHEN `+linkedSQL+` THEN 1 ELSE 0 END),0)
				FROM graybox_cases WHERE deleted_at IS NULL`+batchScope(&gArgs), gArgs...).Scan(&lf.DevPass, &lf.TestPass, &lf.LinkedIssue)
		}
		return s.DB.QueryRowContext(ctx, q, qArgs...).Scan(&lf.CompileOK, &lf.DevPass, &lf.TestPass, &lf.LinkedIssue)
	}
	if err := caseStats("whitebox_demos", "demo", &fs.Demo); err != nil {
		return nil, err
	}
	if err := caseStats("blackbox_cases", "blackbox", &fs.Blackbox); err != nil {
		return nil, err
	}
	if err := caseStats("graybox_cases", "graybox", &fs.Graybox); err != nil {
		return nil, err
	}
	// 用例随修复闭环四级（2026-10-27 用例卡尾段展开，与白盒问题漏斗对齐）：按关联问题的最高综合状态
	// 分档计数——≥修复完成/≥验证通过/≥已合入/≥原库测试通过（一用例只计一次，取各链接问题里的最高阶段）
	closedCounts := func(table, caseType string) ([4]int, error) {
		var out [4]int
		cArgs := []any{caseType}
		cCond := ` AND t.batch_id IN (SELECT id FROM scan_batches WHERE deleted_at IS NULL` + sc.SQL("library_id", &cArgs) + `)`
		rows, err := s.DB.QueryContext(ctx, `
			SELECT cl.case_id, cl.finding_id FROM case_issue_links cl
			JOIN `+table+` t ON t.id=cl.case_id AND t.deleted_at IS NULL
			WHERE cl.case_type=?`+cCond, cArgs...)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		maxStage := map[string]int{}
		for rows.Next() {
			var cid, fid string
			if err := rows.Scan(&cid, &fid); err != nil {
				return out, err
			}
			if st := stageOrder[statusByFinding[fid]]; st > maxStage[cid] {
				maxStage[cid] = st
			}
		}
		for _, st := range maxStage {
			if st >= 3 {
				out[0]++
			}
			if st >= 4 {
				out[1]++
			}
			if st >= 6 {
				out[2]++
			}
			if st >= 7 {
				out[3]++
			}
		}
		return out, rows.Err()
	}
	for _, tt := range []struct {
		table, caseType string
		lf              *LineFunnel
	}{
		{"whitebox_demos", "demo", &fs.Demo},
		{"blackbox_cases", "blackbox", &fs.Blackbox},
		{"graybox_cases", "graybox", &fs.Graybox},
	} {
		cc, err := closedCounts(tt.table, tt.caseType)
		if err != nil {
			return nil, err
		}
		tt.lf.FixDone, tt.lf.Verified, tt.lf.Merged, tt.lf.UpstreamPassed = cc[0], cc[1], cc[2], cc[3]
		tt.lf.Closed = cc[1] // 兼容字段：原「随修复闭环」= 验证通过及以后
	}

	// 按库过程矩阵（批次粒度行；可见集过滤）
	mArgs := []any{}
	mCond := sc.SQL("b.library_id", &mArgs)
	mrows, err := s.DB.QueryContext(ctx, `
		SELECT b.id, COALESCE(lib.name,''), b.branch_name,
		       (SELECT COUNT(*) FROM whitebox_demos d WHERE d.batch_id=b.id AND d.deleted_at IS NULL),
		       (SELECT COUNT(*) FROM blackbox_cases c WHERE c.batch_id=b.id AND c.deleted_at IS NULL),
		       (SELECT COUNT(*) FROM graybox_cases g WHERE g.batch_id=b.id AND g.deleted_at IS NULL),
		       (SELECT COUNT(*) FROM whitebox_demos d WHERE d.batch_id=b.id AND d.deleted_at IS NULL) +
		       (SELECT COUNT(*) FROM blackbox_cases c WHERE c.batch_id=b.id AND c.deleted_at IS NULL) +
		       (SELECT COUNT(*) FROM graybox_cases g WHERE g.batch_id=b.id AND g.deleted_at IS NULL),
		       (SELECT COALESCE(SUM(x.n),0) FROM (
		          SELECT CASE WHEN dev_result='通过' THEN 1 ELSE 0 END n FROM whitebox_demos WHERE batch_id=b.id AND deleted_at IS NULL
		          UNION ALL SELECT CASE WHEN dev_result='通过' THEN 1 ELSE 0 END FROM blackbox_cases WHERE batch_id=b.id AND deleted_at IS NULL
		          UNION ALL SELECT CASE WHEN dev_result='通过' THEN 1 ELSE 0 END FROM graybox_cases WHERE batch_id=b.id AND deleted_at IS NULL) x),
		       (SELECT COALESCE(SUM(x.n),0) FROM (
		          SELECT CASE WHEN test_result='通过' THEN 1 ELSE 0 END n FROM whitebox_demos WHERE batch_id=b.id AND deleted_at IS NULL
		          UNION ALL SELECT CASE WHEN test_result='通过' THEN 1 ELSE 0 END FROM blackbox_cases WHERE batch_id=b.id AND deleted_at IS NULL
		          UNION ALL SELECT CASE WHEN test_result='通过' THEN 1 ELSE 0 END FROM graybox_cases WHERE batch_id=b.id AND deleted_at IS NULL) x)
		FROM scan_batches b LEFT JOIN libraries lib ON lib.id=b.library_id
		WHERE b.deleted_at IS NULL`+mCond+` ORDER BY lib.name, b.created_at`, mArgs...)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var r MatrixRow
		var batchID string
		if err := mrows.Scan(&batchID, &r.Library, &r.BatchLabel, &r.DemoTotal, &r.BbTotal, &r.GbTotal, &r.CaseTotal, &r.CaseDevPass, &r.CaseTestPass); err != nil {
			return nil, err
		}
		if m := mat[batchID]; m != nil {
			r.Found, r.Valid, r.FixDone, r.Verified = m.found, m.valid, m.fixDone, m.verified
			r.PRSubmitted, r.Merged, r.UpstreamPassed = m.prSub, m.merged, m.upPassed
		}
		fs.Matrix = append(fs.Matrix, r)
	}
	return fs, mrows.Err()
}

// ---------- 工作台库进度聚合 ----------

// LibraryProgress 库列表行的进度概览。
type LibraryProgress struct {
	FindingsTotal     int `json:"findings_total"`
	FindingsConfirmed int `json:"findings_confirmed"` // 开发已确认（终版单一口径）
	CaseTotal         int `json:"case_total"`         // 三类用例合计（兼容旧前端）
	CaseDevPass       int `json:"case_dev_pass"`
	CaseTestPass      int `json:"case_test_pass"`
	// 四类条目分列（工作台）
	DemoTotal int `json:"demo_total"`
	DemoDev   int `json:"demo_dev_pass"`
	DemoTest  int `json:"demo_test_pass"`
	BbTotal   int `json:"bb_total"`
	BbDev     int `json:"bb_dev_pass"`
	BbTest    int `json:"bb_test_pass"`
	GbTotal   int `json:"gb_total"`
	GbDev     int `json:"gb_dev_pass"`
	GbTest    int `json:"gb_test_pass"`
	// 用例两行三列口径（2026-10-28 用户定）：测=不通过数·已执行/总数；开=库问题数·已确认/总数。
	// tested/deved 含不通过（字面量「待测试」=未做）；lib_issue=开发确认类型「库问题」的用例数
	DemoTested     int      `json:"demo_tested"`
	DemoDeved      int      `json:"demo_deved"`
	DemoTestFail   int      `json:"demo_test_fail"`
	DemoLibIssue   int      `json:"demo_lib_issue"`
	BbTested       int      `json:"bb_tested"`
	BbDeved        int      `json:"bb_deved"`
	BbTestFail     int      `json:"bb_test_fail"`
	BbLibIssue     int      `json:"bb_lib_issue"`
	GbTested       int      `json:"gb_tested"`
	GbDeved        int      `json:"gb_deved"`
	GbTestFail     int      `json:"gb_test_fail"`
	GbLibIssue     int      `json:"gb_lib_issue"`
	PendingGroups  int      `json:"pending_groups"`
	LatestPRStatus string   `json:"latest_pr_status"`
	PROpen         int      `json:"pr_open"`   // 评审中 PR 数
	PRMerged       int      `json:"pr_merged"` // 已合入 PR 数
	PRClosed       int      `json:"pr_closed"` // 已关闭 PR 数
	BatchLabels    []string `json:"batch_labels"`
	// 工作台统计卡随筛选聚合用（前端对筛选后的库行求和）：待测试（test_result 未填/待测试）+ 确认问题数
	DemoPending   int `json:"demo_pending"`
	BbPending     int `json:"bb_pending"`
	GbPending     int `json:"gb_pending"`
	FindingsValid int `json:"findings_valid"` // 开发判「是问题」
}

// LibraryProgress 单库进度。
func (s *Store) LibraryProgress(ctx context.Context, libraryID string) (*LibraryProgress, error) {
	p := &LibraryProgress{BatchLabels: []string{}}
	q := func(sqlq string, dst *int) error {
		return s.DB.QueryRowContext(ctx, sqlq, libraryID).Scan(dst)
	}
	inBatches := `SELECT id FROM scan_batches WHERE library_id=? AND deleted_at IS NULL`
	if err := q(`SELECT COUNT(*) FROM whitebox_findings WHERE deleted_at IS NULL AND batch_id IN (`+inBatches+`)`, &p.FindingsTotal); err != nil {
		return nil, err
	}
	if err := q(`SELECT COUNT(*) FROM whitebox_findings WHERE deleted_at IS NULL AND dev_confirmed_at IS NOT NULL AND batch_id IN (`+inBatches+`)`, &p.FindingsConfirmed); err != nil {
		return nil, err
	}
	if err := q(`SELECT COUNT(*) FROM whitebox_findings WHERE deleted_at IS NULL AND dev_verdict='是问题' AND batch_id IN (`+inBatches+`)`, &p.FindingsValid); err != nil {
		return nil, err
	}
	for _, tt := range []struct {
		table string
		set   func(total, dev, test, pend int)
		set2  func(tested, deved, testFail, libIssue int)
	}{
		{"whitebox_demos", func(t, d, e, pd int) { p.DemoTotal, p.DemoDev, p.DemoTest, p.DemoPending = t, d, e, pd },
			func(td, dd, tf, li int) { p.DemoTested, p.DemoDeved, p.DemoTestFail, p.DemoLibIssue = td, dd, tf, li }},
		{"blackbox_cases", func(t, d, e, pd int) { p.BbTotal, p.BbDev, p.BbTest, p.BbPending = t, d, e, pd },
			func(td, dd, tf, li int) { p.BbTested, p.BbDeved, p.BbTestFail, p.BbLibIssue = td, dd, tf, li }},
		{"graybox_cases", func(t, d, e, pd int) { p.GbTotal, p.GbDev, p.GbTest, p.GbPending = t, d, e, pd },
			func(td, dd, tf, li int) { p.GbTested, p.GbDeved, p.GbTestFail, p.GbLibIssue = td, dd, tf, li }},
	} {
		var total, dev, test, pend int
		if err := q(`SELECT COUNT(*) FROM `+tt.table+` WHERE deleted_at IS NULL AND batch_id IN (`+inBatches+`)`, &total); err != nil {
			return nil, err
		}
		if err := q(`SELECT COUNT(*) FROM `+tt.table+` WHERE deleted_at IS NULL AND dev_result='通过' AND batch_id IN (`+inBatches+`)`, &dev); err != nil {
			return nil, err
		}
		if err := q(`SELECT COUNT(*) FROM `+tt.table+` WHERE deleted_at IS NULL AND test_result='通过' AND batch_id IN (`+inBatches+`)`, &test); err != nil {
			return nil, err
		}
		if err := q(`SELECT COUNT(*) FROM `+tt.table+` WHERE deleted_at IS NULL AND COALESCE(test_result,'待测试')='待测试' AND batch_id IN (`+inBatches+`)`, &pend); err != nil {
			return nil, err
		}
		tt.set(total, dev, test, pend)
		p.CaseTotal += total
		p.CaseDevPass += dev
		p.CaseTestPass += test
		// 已测/已确认/不通过/库问题（两行三列口径）
		var tested, deved, testFail, libIssue int
		if err := s.DB.QueryRowContext(ctx, `SELECT
			COALESCE(SUM(CASE WHEN COALESCE(test_result,'待测试')!='待测试' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN COALESCE(dev_result,'待测试')!='待测试' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN test_result='不通过' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN dev_confirm_type='库问题' THEN 1 ELSE 0 END),0)
			FROM `+tt.table+` WHERE deleted_at IS NULL AND batch_id IN (`+inBatches+`)`, libraryID).Scan(&tested, &deved, &testFail, &libIssue); err != nil {
			return nil, err
		}
		tt.set2(tested, deved, testFail, libIssue)
	}
	if err := q(`SELECT COUNT(*) FROM fix_groups WHERE deleted_at IS NULL AND status='待确认' AND library_id=?`, &p.PendingGroups); err != nil {
		return nil, err
	}
	_ = s.DB.QueryRowContext(ctx, `
		SELECT COALESCE(status,'') FROM upstream_prs WHERE library_id=? AND deleted_at IS NULL
		ORDER BY created_at DESC LIMIT 1`, libraryID).Scan(&p.LatestPRStatus)
	prRows, err := s.DB.QueryContext(ctx, `
		SELECT COALESCE(status,''), COUNT(*) FROM upstream_prs WHERE library_id=? AND deleted_at IS NULL GROUP BY status`, libraryID)
	if err != nil {
		return nil, err
	}
	for prRows.Next() {
		var st string
		var n int
		if err := prRows.Scan(&st, &n); err != nil {
			prRows.Close()
			return nil, err
		}
		switch st {
		case "评审中":
			p.PROpen = n
		case "已合入":
			p.PRMerged = n
		case "已关闭":
			p.PRClosed = n
		}
	}
	prRows.Close()
	rows, err := s.DB.QueryContext(ctx, `
		SELECT branch_name
		FROM scan_batches WHERE library_id=? AND deleted_at IS NULL ORDER BY created_at`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		if l != "" {
			p.BatchLabels = append(p.BatchLabels, l)
		}
	}
	return p, rows.Err()
}

// AllLibraryProgress 全库进度一次算齐（工作台用，消灭每库一个请求的 N+1；sc 可见库集合过滤，权限 G4）。
func (s *Store) AllLibraryProgress(ctx context.Context, sc LibScope) (map[string]*LibraryProgress, error) {
	out := map[string]*LibraryProgress{}
	lArgs := []any{}
	lCond := sc.SQL("id", &lArgs)
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM libraries WHERE deleted_at IS NULL`+lCond, lArgs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		out[id] = &LibraryProgress{BatchLabels: []string{}}
	}
	rows.Close()
	// 白盒问题：总数 + 开发已确认（终版单一口径）
	q := func(sql string, apply func(libID string, n int)) error {
		r, err := s.DB.QueryContext(ctx, sql)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var id string
			var n int
			if err := r.Scan(&id, &n); err != nil {
				return err
			}
			if _, ok := out[id]; ok {
				apply(id, n)
			}
		}
		return r.Err()
	}
	if err := q(`SELECT b.library_id, COUNT(*) FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.deleted_at IS NULL GROUP BY b.library_id`,
		func(id string, n int) { out[id].FindingsTotal = n }); err != nil {
		return nil, err
	}
	if err := q(`SELECT b.library_id, COUNT(*) FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.deleted_at IS NULL AND f.dev_confirmed_at IS NOT NULL
		GROUP BY b.library_id`, func(id string, n int) { out[id].FindingsConfirmed = n }); err != nil {
		return nil, err
	}
	if err := q(`SELECT b.library_id, COUNT(*) FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.deleted_at IS NULL AND f.dev_verdict='是问题'
		GROUP BY b.library_id`, func(id string, n int) { out[id].FindingsValid = n }); err != nil {
		return nil, err
	}
	// 用例三表：总数 / 开发通过 / 测试通过 / 待测试（按表分派到四类条目字段 + 合计；待测试供统计卡随筛选聚合）
	for _, tt := range []struct {
		table string
		set   func(p *LibraryProgress, kind string, n int)
	}{
		{"whitebox_demos", func(p *LibraryProgress, k string, n int) {
			if k == "total" {
				p.DemoTotal = n
			} else if k == "dev" {
				p.DemoDev = n
			} else if k == "test" {
				p.DemoTest = n
			} else {
				p.DemoPending = n
			}
		}},
		{"blackbox_cases", func(p *LibraryProgress, k string, n int) {
			if k == "total" {
				p.BbTotal = n
			} else if k == "dev" {
				p.BbDev = n
			} else if k == "test" {
				p.BbTest = n
			} else {
				p.BbPending = n
			}
		}},
		{"graybox_cases", func(p *LibraryProgress, k string, n int) {
			if k == "total" {
				p.GbTotal = n
			} else if k == "dev" {
				p.GbDev = n
			} else if k == "test" {
				p.GbTest = n
			} else {
				p.GbPending = n
			}
		}},
	} {
		for _, qq := range []struct{ cond, kind string }{
			{"", "total"}, {" AND x.dev_result='通过'", "dev"}, {" AND x.test_result='通过'", "test"},
			{" AND COALESCE(x.test_result,'待测试')='待测试'", "pending"},
		} {
			if err := q(`SELECT b.library_id, COUNT(*) FROM `+tt.table+` x
				JOIN scan_batches b ON b.id=x.batch_id AND b.deleted_at IS NULL
				WHERE x.deleted_at IS NULL`+qq.cond+` GROUP BY b.library_id`,
				func(id string, n int) {
					tt.set(out[id], qq.kind, n)
					switch qq.kind {
					case "total":
						out[id].CaseTotal += n
					case "dev":
						out[id].CaseDevPass += n
					case "test":
						out[id].CaseTestPass += n
					}
				}); err != nil {
				return nil, err
			}
		}
	}
	// 用例两行三列口径补充：已测/已确认/不通过/库问题（与 LibraryProgress 同口径）
	for _, tt := range []struct {
		table string
		set   func(p *LibraryProgress, tested, deved, testFail, libIssue int)
	}{
		{"whitebox_demos", func(p *LibraryProgress, a, b, c, d int) {
			p.DemoTested, p.DemoDeved, p.DemoTestFail, p.DemoLibIssue = a, b, c, d
		}},
		{"blackbox_cases", func(p *LibraryProgress, a, b, c, d int) {
			p.BbTested, p.BbDeved, p.BbTestFail, p.BbLibIssue = a, b, c, d
		}},
		{"graybox_cases", func(p *LibraryProgress, a, b, c, d int) {
			p.GbTested, p.GbDeved, p.GbTestFail, p.GbLibIssue = a, b, c, d
		}},
	} {
		r2, err := s.DB.QueryContext(ctx, `SELECT b.library_id,
			COALESCE(SUM(CASE WHEN COALESCE(x.test_result,'待测试')!='待测试' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN COALESCE(x.dev_result,'待测试')!='待测试' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN x.test_result='不通过' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN x.dev_confirm_type='库问题' THEN 1 ELSE 0 END),0)
			FROM `+tt.table+` x JOIN scan_batches b ON b.id=x.batch_id AND b.deleted_at IS NULL
			WHERE x.deleted_at IS NULL GROUP BY b.library_id`)
		if err != nil {
			return nil, err
		}
		for r2.Next() {
			var id string
			var a, b, c, d int
			if err := r2.Scan(&id, &a, &b, &c, &d); err != nil {
				r2.Close()
				return nil, err
			}
			if p, ok := out[id]; ok {
				tt.set(p, a, b, c, d)
			}
		}
		r2.Close()
	}
	if err := q(`SELECT library_id, COUNT(*) FROM fix_groups WHERE deleted_at IS NULL AND status='待确认' GROUP BY library_id`,
		func(id string, n int) { out[id].PendingGroups = n }); err != nil {
		return nil, err
	}
	// 每库最新 PR 状态
	prows, err := s.DB.QueryContext(ctx, `
		SELECT library_id, COALESCE(status,'') FROM upstream_prs WHERE deleted_at IS NULL
		ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var id, st string
		if err := prows.Scan(&id, &st); err != nil {
			prows.Close()
			return nil, err
		}
		if p, ok := out[id]; ok {
			if p.LatestPRStatus == "" {
				p.LatestPRStatus = st
			}
			switch st {
			case "评审中":
				p.PROpen++
			case "已合入":
				p.PRMerged++
			case "已关闭":
				p.PRClosed++
			}
		}
	}
	prows.Close()
	// 每库批次分支标签
	brows, err := s.DB.QueryContext(ctx, `
		SELECT library_id, branch_name FROM scan_batches WHERE deleted_at IS NULL ORDER BY library_id, created_at`)
	if err != nil {
		return nil, err
	}
	for brows.Next() {
		var id, br string
		if err := brows.Scan(&id, &br); err != nil {
			brows.Close()
			return nil, err
		}
		if p, ok := out[id]; ok && br != "" {
			p.BatchLabels = append(p.BatchLabels, br)
		}
	}
	brows.Close()
	return out, nil
}

// MemberStats 一个成员的产出统计。
type MemberStats struct {
	Username        string `json:"username"`
	FindingsDev     int    `json:"findings_dev"`     // 开发确认问题数
	FindingsTest    int    `json:"findings_test"`    // 测试确认问题数
	DemoDev         int    `json:"demo_dev"`         // 白盒用例（demo）开发执行数
	DemoTest        int    `json:"demo_test"`        // 白盒用例（demo）测试执行数
	BbDev           int    `json:"bb_dev"`           // 黑盒用例开发执行数
	BbTest          int    `json:"bb_test"`          // 黑盒用例测试执行数
	GbDev           int    `json:"gb_dev"`           // 灰盒用例开发执行数
	GbTest          int    `json:"gb_test"`          // 灰盒用例测试执行数
	SuiteDev        int    `json:"suite_dev"`        // 测试集开发自验数
	SuiteTest       int    `json:"suite_test"`       // 测试集测试验证数
	GroupsConfirmed int    `json:"groups_confirmed"` // 修复组确认数
	PRsSubmitted    int    `json:"prs_submitted"`    // PR 录入数
	PRsAuthored     int    `json:"prs_authored"`     // PR 作者数（GitCode login 经 user_aliases 映射归并到平台用户名）
}

// StatsMembers 按人产出统计（from/to 为 Unix 秒，0 不限）。
// sc 可见库集合过滤（权限 G4：供应商只统计本方库上的产出）；mergeAlias=false 时不做别名归并
// （供应商视角人名口径=原始 git id/登录名，不套映射，权限设计 §10）。
func (s *Store) StatsMembers(ctx context.Context, from, to int64, sc LibScope, mergeAlias bool) (map[string]*MemberStats, error) {
	out := map[string]*MemberStats{}
	if sc.Scoped && len(sc.IDs) == 0 {
		return out, nil // 恒假：供应商 0 库账号直接空集
	}
	// 可见集子句：库直挂表用 library_id，批次挂库表用批次子查询，测试集用例再多跳一层
	var libFrag, batchFrag, suiteFrag string
	var scopeArgs []any
	if sc.Scoped {
		j := toJSON(sc.IDs)
		in := ` IN (SELECT value FROM json_each(?))`
		libFrag = ` AND library_id` + in
		batchFrag = ` AND batch_id IN (SELECT id FROM scan_batches WHERE library_id` + in + `)`
		suiteFrag = ` AND suite_id IN (SELECT id FROM test_suites WHERE batch_id IN (SELECT id FROM scan_batches WHERE library_id` + in + `))`
		scopeArgs = []any{j}
	}
	get := func(u string) *MemberStats {
		if _, ok := out[u]; !ok {
			out[u] = &MemberStats{Username: u}
		}
		return out[u]
	}
	// 统一：按「列名@时间列」逐表聚合；scopeFrag 为该表的可见集子句
	type q struct {
		sql, userCol, timeCol, scopeFrag string
		apply                            func(*MemberStats, int)
	}
	qs := []q{
		{"whitebox_findings", "dev_confirmed_by", "dev_confirmed_at", batchFrag, func(m *MemberStats, n int) { m.FindingsDev = n }},
		{"whitebox_findings", "test_confirmed_by", "test_confirmed_at", batchFrag, func(m *MemberStats, n int) { m.FindingsTest = n }},
		{"fix_groups", "dev_confirmed_by", "dev_confirmed_at", libFrag, func(m *MemberStats, n int) { m.GroupsConfirmed = n }},
		{"upstream_prs", `CASE WHEN submitted_by='auto' THEN pr_author ELSE submitted_by END`, "submitted_at", libFrag, func(m *MemberStats, n int) { m.PRsSubmitted = n }}, // 录入口径：auto（自动拉取）归入 PR 作者（修复成果归作者，2026-10-27 用户定）
		{"upstream_prs", "pr_author", "submitted_at", libFrag, func(m *MemberStats, n int) { m.PRsAuthored = n }},
	}
	qs = append(qs,
		q{"whitebox_demos", "dev_by", "dev_at", batchFrag, func(m *MemberStats, n int) { m.DemoDev = n }},
		q{"whitebox_demos", "test_by", "test_at", batchFrag, func(m *MemberStats, n int) { m.DemoTest = n }},
		q{"blackbox_cases", "dev_by", "dev_at", batchFrag, func(m *MemberStats, n int) { m.BbDev = n }},
		q{"blackbox_cases", "test_by", "test_at", batchFrag, func(m *MemberStats, n int) { m.BbTest = n }},
		q{"graybox_cases", "dev_by", "dev_at", batchFrag, func(m *MemberStats, n int) { m.GbDev = n }},
		q{"graybox_cases", "test_by", "test_at", batchFrag, func(m *MemberStats, n int) { m.GbTest = n }})
	qs = append(qs,
		q{"test_suite_cases", "dev_by", "dev_at", suiteFrag, func(m *MemberStats, n int) { m.SuiteDev = n }},
		q{"test_suite_cases", "test_by", "test_at", suiteFrag, func(m *MemberStats, n int) { m.SuiteTest = n }})
	for _, qq := range qs {
		sqlq := `SELECT ` + qq.userCol + `, COUNT(*) FROM ` + qq.sql + `
			WHERE deleted_at IS NULL AND ` + qq.userCol + ` IS NOT NULL AND ` + qq.userCol + `<>''` + qq.scopeFrag
		args := append([]any{}, scopeArgs...)
		if from > 0 {
			sqlq += ` AND ` + qq.timeCol + ` >= ?`
			args = append(args, from)
		}
		if to > 0 {
			sqlq += ` AND ` + qq.timeCol + ` <= ?`
			args = append(args, to)
		}
		sqlq += ` GROUP BY ` + qq.userCol
		rows, err := s.DB.QueryContext(ctx, sqlq, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var u string
			var n int
			if err := rows.Scan(&u, &n); err != nil {
				rows.Close()
				return nil, err
			}
			qq.apply(get(u), n)
		}
		rows.Close()
	}
	// 人员别名归并（todo/20260909.md）：login/git author 键 → 平台用户名，同名合并计数。
	// 供应商视角不做归并（mergeAlias=false）：人名口径=原始 git id/登录名（权限设计 §10）。
	if !mergeAlias {
		return out, nil
	}
	byLogin, byGit, err := s.AliasMaps(ctx)
	if err != nil {
		return nil, err
	}
	if len(byLogin) > 0 || len(byGit) > 0 {
		merged := map[string]*MemberStats{}
		for u, m := range out {
			name := u
			if hit := byLogin[strings.ToLower(u)]; hit != "" {
				name = hit
			} else if hit := byGit[strings.ToLower(u)]; hit != "" {
				name = hit
			}
			if _, ok := merged[name]; !ok {
				merged[name] = &MemberStats{Username: name}
			}
			t := merged[name]
			t.FindingsDev += m.FindingsDev
			t.FindingsTest += m.FindingsTest
			t.DemoDev += m.DemoDev
			t.DemoTest += m.DemoTest
			t.BbDev += m.BbDev
			t.BbTest += m.BbTest
			t.GbDev += m.GbDev
			t.GbTest += m.GbTest
			t.SuiteDev += m.SuiteDev
			t.SuiteTest += m.SuiteTest
			t.GroupsConfirmed += m.GroupsConfirmed
			t.PRsSubmitted += m.PRsSubmitted
			t.PRsAuthored += m.PRsAuthored
		}
		out = merged
	}
	return out, nil
}
