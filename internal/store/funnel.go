// 统计漏斗与库进度聚合（口径见设计 6.2：有效=任一方是问题；测试确认有效单列并存）。
package store

import (
	"context"
	"strings"
)

// LineFunnel 用例线（黑盒/灰盒）漏斗。
type LineFunnel struct {
	Total       int `json:"total"`        // 生成用例
	CompileOK   int `json:"compile_ok"`   // Demo 编译成功（灰盒=强制编译通过）
	DevPass     int `json:"dev_pass"`     // 开发执行通过
	TestPass    int `json:"test_pass"`    // 测试执行通过
	LinkedIssue int `json:"linked_issue"` // 不通过→关联/转出问题
	Closed      int `json:"closed"`       // 随修复闭环（关联问题已达验证通过及以后）
}

// WhiteboxFunnel 白盒 10 阶段漏斗。
type WhiteboxFunnel struct {
	Total          int `json:"total"`           // 扫描发现
	DevValid       int `json:"dev_valid"`       // 开发确认有效
	TestValid      int `json:"test_valid"`      // 测试确认有效（口径二）
	AnyValid       int `json:"any_valid"`       // 任一方有效（口径一）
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

// StatsFunnel 全量漏斗统计（遍历全部未删问题做链式派生；规模 < 万级可接受）。
func (s *Store) StatsFunnel(ctx context.Context) (*FunnelStats, error) {
	fs := &FunnelStats{Matrix: []MatrixRow{}}

	// 全部未删问题（带批次/库归属）
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id,f.finding_key,f.batch_id,b.library_id,
		       COALESCE(f.dev_verdict,'待确认'),COALESCE(f.test_verdict,'待确认')
		FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	type frow struct{ id, key, batchID, libID, dev, test string }
	all := []frow{}
	for rows.Next() {
		var f frow
		if err := rows.Scan(&f.id, &f.key, &f.batchID, &f.libID, &f.dev, &f.test); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, f)
	}
	rows.Close()

	// 批量链式加载（消灭逐条 N+1；funnel 在慢盘上 1.1s → 目标 <100ms）
	chains, err := s.loadChainsBatch(ctx, nil)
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
		st := deriveFindingStatus(f.dev, f.test, chain.GroupStatuses, chain.VerifyTotal, chain.VerifyPass, chain.LatestPRStatus, chain.LatestUpstreamRes)
		statusByFinding[f.id] = st
		fs.Whitebox.Total++
		if f.dev == "是问题" {
			fs.Whitebox.DevValid++
		}
		if f.test == "是问题" {
			fs.Whitebox.TestValid++
		}
		if f.dev == "是问题" || f.test == "是问题" {
			fs.Whitebox.AnyValid++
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
	caseStats := func(table string, lf *LineFunnel) error {
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE deleted_at IS NULL`).Scan(&lf.Total); err != nil {
			return err
		}
		compileCol := map[string]string{"whitebox_demos": "compile_status", "blackbox_cases": "demo_compile_status", "graybox_cases": "''"}[table] // 灰盒强制编译，产物存在即通过
		q := `SELECT
			COALESCE(SUM(CASE WHEN ` + compileCol + `='success' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN dev_result='通过' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN test_result='通过' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN related_finding_id IS NOT NULL OR derived_finding_id IS NOT NULL THEN 1 ELSE 0 END),0)
			FROM ` + table + ` WHERE deleted_at IS NULL`
		if table == "graybox_cases" {
			lf.CompileOK = lf.Total
			return s.DB.QueryRowContext(ctx, `SELECT
				COALESCE(SUM(CASE WHEN dev_result='通过' THEN 1 ELSE 0 END),0),
				COALESCE(SUM(CASE WHEN test_result='通过' THEN 1 ELSE 0 END),0),
				COALESCE(SUM(CASE WHEN related_finding_id IS NOT NULL OR derived_finding_id IS NOT NULL THEN 1 ELSE 0 END),0)
				FROM graybox_cases WHERE deleted_at IS NULL`).Scan(&lf.DevPass, &lf.TestPass, &lf.LinkedIssue)
		}
		return s.DB.QueryRowContext(ctx, q).Scan(&lf.CompileOK, &lf.DevPass, &lf.TestPass, &lf.LinkedIssue)
	}
	if err := caseStats("whitebox_demos", &fs.Demo); err != nil {
		return nil, err
	}
	if err := caseStats("blackbox_cases", &fs.Blackbox); err != nil {
		return nil, err
	}
	if err := caseStats("graybox_cases", &fs.Graybox); err != nil {
		return nil, err
	}
	// 随修复闭环：关联问题的综合状态 ≥ 验证通过
	closedCount := func(table string) (int, error) {
		rows, err := s.DB.QueryContext(ctx, `
			SELECT COALESCE(related_finding_id, derived_finding_id) FROM `+table+`
			WHERE deleted_at IS NULL AND (related_finding_id IS NOT NULL OR derived_finding_id IS NOT NULL)`)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			var fid string
			if err := rows.Scan(&fid); err != nil {
				return 0, err
			}
			if stageOrder[statusByFinding[fid]] >= 4 {
				n++
			}
		}
		return n, rows.Err()
	}
	var err2 error
	if fs.Demo.Closed, err2 = closedCount("whitebox_demos"); err2 != nil {
		return nil, err2
	}
	if fs.Blackbox.Closed, err2 = closedCount("blackbox_cases"); err2 != nil {
		return nil, err2
	}
	if fs.Graybox.Closed, err2 = closedCount("graybox_cases"); err2 != nil {
		return nil, err2
	}

	// 按库过程矩阵（批次粒度行）
	mrows, err := s.DB.QueryContext(ctx, `
		SELECT b.id, COALESCE(lib.name,''), b.branch_name,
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
		WHERE b.deleted_at IS NULL ORDER BY lib.name, b.created_at`)
	if err != nil {
		return nil, err
	}
	defer mrows.Close()
	for mrows.Next() {
		var r MatrixRow
		var batchID string
		if err := mrows.Scan(&batchID, &r.Library, &r.BatchLabel, &r.CaseTotal, &r.CaseDevPass, &r.CaseTestPass); err != nil {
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
	FindingsTotal     int      `json:"findings_total"`
	FindingsConfirmed int      `json:"findings_confirmed"` // 任一方已确认
	CaseTotal         int      `json:"case_total"`         // 三类用例合计（兼容旧前端）
	CaseDevPass       int      `json:"case_dev_pass"`
	CaseTestPass      int      `json:"case_test_pass"`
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
	PendingGroups     int      `json:"pending_groups"`
	LatestPRStatus    string   `json:"latest_pr_status"`
	PROpen            int      `json:"pr_open"`   // 评审中 PR 数
	PRMerged          int      `json:"pr_merged"` // 已合入 PR 数
	PRClosed          int      `json:"pr_closed"` // 已关闭 PR 数
	BatchLabels       []string `json:"batch_labels"`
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
	if err := q(`SELECT COUNT(*) FROM whitebox_findings WHERE deleted_at IS NULL AND (dev_confirmed_at IS NOT NULL OR test_confirmed_at IS NOT NULL) AND batch_id IN (`+inBatches+`)`, &p.FindingsConfirmed); err != nil {
		return nil, err
	}
	for _, tt := range []struct {
		table string
		set   func(total, dev, test int)
	}{
		{"whitebox_demos", func(t, d, e int) { p.DemoTotal, p.DemoDev, p.DemoTest = t, d, e }},
		{"blackbox_cases", func(t, d, e int) { p.BbTotal, p.BbDev, p.BbTest = t, d, e }},
		{"graybox_cases", func(t, d, e int) { p.GbTotal, p.GbDev, p.GbTest = t, d, e }},
	} {
		var total, dev, test int
		if err := q(`SELECT COUNT(*) FROM `+tt.table+` WHERE deleted_at IS NULL AND batch_id IN (`+inBatches+`)`, &total); err != nil {
			return nil, err
		}
		if err := q(`SELECT COUNT(*) FROM `+tt.table+` WHERE deleted_at IS NULL AND dev_result='通过' AND batch_id IN (`+inBatches+`)`, &dev); err != nil {
			return nil, err
		}
		if err := q(`SELECT COUNT(*) FROM `+tt.table+` WHERE deleted_at IS NULL AND test_result='通过' AND batch_id IN (`+inBatches+`)`, &test); err != nil {
			return nil, err
		}
		tt.set(total, dev, test)
		p.CaseTotal += total
		p.CaseDevPass += dev
		p.CaseTestPass += test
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

// AllLibraryProgress 全库进度一次算齐（工作台用，消灭每库一个请求的 N+1）。
func (s *Store) AllLibraryProgress(ctx context.Context) (map[string]*LibraryProgress, error) {
	out := map[string]*LibraryProgress{}
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM libraries WHERE deleted_at IS NULL`)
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
	// 白盒问题：总数 + 任一方已确认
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
		WHERE f.deleted_at IS NULL AND (f.dev_confirmed_at IS NOT NULL OR f.test_confirmed_at IS NOT NULL)
		GROUP BY b.library_id`, func(id string, n int) { out[id].FindingsConfirmed = n }); err != nil {
		return nil, err
	}
	// 用例三表：总数 / 开发通过 / 测试通过（按表分派到四类条目字段 + 合计）
	for _, tt := range []struct {
		table string
		set   func(p *LibraryProgress, kind string, n int)
	}{
		{"whitebox_demos", func(p *LibraryProgress, k string, n int) {
			if k == "total" { p.DemoTotal = n } else if k == "dev" { p.DemoDev = n } else { p.DemoTest = n }
		}},
		{"blackbox_cases", func(p *LibraryProgress, k string, n int) {
			if k == "total" { p.BbTotal = n } else if k == "dev" { p.BbDev = n } else { p.BbTest = n }
		}},
		{"graybox_cases", func(p *LibraryProgress, k string, n int) {
			if k == "total" { p.GbTotal = n } else if k == "dev" { p.GbDev = n } else { p.GbTest = n }
		}},
	} {
		for _, qq := range []struct{ cond, kind string }{
			{"", "total"}, {" AND x.dev_result='通过'", "dev"}, {" AND x.test_result='通过'", "test"},
		} {
			if err := q(`SELECT b.library_id, COUNT(*) FROM `+tt.table+` x
				JOIN scan_batches b ON b.id=x.batch_id AND b.deleted_at IS NULL
				WHERE x.deleted_at IS NULL`+qq.cond+` GROUP BY b.library_id`,
				func(id string, n int) {
					tt.set(out[id], qq.kind, n)
					switch qq.kind {
					case "total": out[id].CaseTotal += n
					case "dev": out[id].CaseDevPass += n
					default: out[id].CaseTestPass += n
					}
				}); err != nil {
				return nil, err
			}
		}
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
func (s *Store) StatsMembers(ctx context.Context, from, to int64) (map[string]*MemberStats, error) {
	out := map[string]*MemberStats{}
	get := func(u string) *MemberStats {
		if _, ok := out[u]; !ok {
			out[u] = &MemberStats{Username: u}
		}
		return out[u]
	}
	// 统一：按「列名@时间列」逐表聚合
	type q struct {
		sql, userCol, timeCol string
		apply                 func(*MemberStats, int)
	}
	qs := []q{
		{"whitebox_findings", "dev_confirmed_by", "dev_confirmed_at", func(m *MemberStats, n int) { m.FindingsDev = n }},
		{"whitebox_findings", "test_confirmed_by", "test_confirmed_at", func(m *MemberStats, n int) { m.FindingsTest = n }},
		{"fix_groups", "dev_confirmed_by", "dev_confirmed_at", func(m *MemberStats, n int) { m.GroupsConfirmed = n }},
		{"upstream_prs", "submitted_by", "submitted_at", func(m *MemberStats, n int) { m.PRsSubmitted = n }},
		{"upstream_prs", "pr_author", "submitted_at", func(m *MemberStats, n int) { m.PRsAuthored = n }},
	}
	qs = append(qs,
		q{"whitebox_demos", "dev_by", "dev_at", func(m *MemberStats, n int) { m.DemoDev = n }},
		q{"whitebox_demos", "test_by", "test_at", func(m *MemberStats, n int) { m.DemoTest = n }},
		q{"blackbox_cases", "dev_by", "dev_at", func(m *MemberStats, n int) { m.BbDev = n }},
		q{"blackbox_cases", "test_by", "test_at", func(m *MemberStats, n int) { m.BbTest = n }},
		q{"graybox_cases", "dev_by", "dev_at", func(m *MemberStats, n int) { m.GbDev = n }},
		q{"graybox_cases", "test_by", "test_at", func(m *MemberStats, n int) { m.GbTest = n }})
	qs = append(qs,
		q{"test_suite_cases", "dev_by", "dev_at", func(m *MemberStats, n int) { m.SuiteDev = n }},
		q{"test_suite_cases", "test_by", "test_at", func(m *MemberStats, n int) { m.SuiteTest = n }})
	for _, qq := range qs {
		sqlq := `SELECT ` + qq.userCol + `, COUNT(*) FROM ` + qq.sql + `
			WHERE deleted_at IS NULL AND ` + qq.userCol + ` IS NOT NULL AND ` + qq.userCol + `<>''`
		var args []any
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
