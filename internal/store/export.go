// Excel 导出数据查询（二期）：白盒问题 / 黑盒用例导出为 [][]string 行，
// 列契约对齐 VOD-SCAN src/vodscan_web/whitebox/export.py（WHITEBOX 20 列 / BLACKBOX 21 列）。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ExportFilter 导出范围：BatchID 限定单批次，LibraryID 限定库，均空=全部；Scope 可见库集合（权限 G4）。
type ExportFilter struct {
	BatchID   string
	LibraryID string
	Vendor    string // 归属方：''=全部 / '_ours'=平台方 / 供应商 ID
	Scope     LibScope
}

// scopeSQL 批次/库过滤子句（经 scan_batches b + libraries l join；口径=可见集 ∩ 请求参数）。
func (f ExportFilter) scopeSQL() (string, []any) {
	args := []any{}
	cond := f.Scope.SQL("l.id", &args)
	if f.Vendor == "_ours" {
		cond += ` AND l.vendor_id IS NULL`
	} else if f.Vendor != "" {
		cond += ` AND l.vendor_id=?`
		args = append(args, f.Vendor)
	}
	if f.BatchID != "" {
		return cond + " AND f.batch_id=?", append(args, f.BatchID)
	}
	if f.LibraryID != "" {
		return cond + " AND l.id=?", append(args, f.LibraryID)
	}
	return cond, args
}

// mapProblemType 问题类型映射：crash→崩溃、malfunction→功能异常、case_found→用例发现。
func mapProblemType(t string) string {
	switch t {
	case "crash":
		return "崩溃"
	case "malfunction":
		return "功能异常"
	case "case_found":
		return "用例发现"
	}
	return ""
}

// fileLine 文件/行号列：file:line（line 为 0 只给文件）。
func fileLine(file string, line int) string {
	if file == "" {
		return ""
	}
	if line > 0 {
		return file + ":" + strconv.Itoa(line)
	}
	return file
}

// latestPRForFinding 问题经 fix_links→fix_groups→upstream_prs 的最新一条关联 PR。
// 口径与 loadFindingChain/loadChainsBatch 一致：组级 + commit 级关联、只认 source='dev'
//（AI 预审预选不推进状态机，不计入导出；设计 8.2）。无关联返回 ok=false。
func (s *Store) latestPRForFinding(ctx context.Context, findingID string) (url, status string, ok bool, err error) {
	err = s.DB.QueryRowContext(ctx, `
		SELECT p.pr_url, COALESCE(p.status,'')
		FROM upstream_prs p WHERE p.deleted_at IS NULL AND p.fix_group_id IN (
			SELECT l.owner_id FROM fix_links l WHERE l.owner_type='group' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev'
			UNION
			SELECT c.fix_group_id FROM fix_links l JOIN fix_commits c ON c.id=l.owner_id
			WHERE l.owner_type='commit' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev' AND c.deleted_at IS NULL
		) ORDER BY p.created_at DESC LIMIT 1`, findingID, findingID).Scan(&url, &status)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return url, status, true, nil
}

// prColumns PR 三列：是否已提交PR、PR链接、PR是否已合入（无 PR 时 否/空/空）。
func prColumns(url, status string, ok bool) (submitted, link, merged string) {
	if !ok {
		return "否", "", ""
	}
	merged = "否"
	if status == "已合入" {
		merged = "是"
	}
	return "是", url, merged
}

// ExportWhiteboxRows 白盒问题导出行（30 列 = 20 列契约 + 8 开发确认字段 + 说明 + 操作人时间，
// 表头见 api 层 whiteboxFullHeaders；独立导出与批次全量导出「白盒问题」sheet 共用同一列集）。
// 筛选与问题总表同口径（findingCond，含多值枚举/负责人/时间段；排序固定按库+批次+编号）。
// TODO(二期后): 是否已提交issue/issue链接/issue是否已关闭 三列平台无对应数据，固定 否/空/否。
func (s *Store) ExportWhiteboxRows(ctx context.Context, filter FindingFilter) ([][]string, error) {
	cond, args := findingCond(filter)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id, f.finding_key, l.name, l.private_repo_url,
		       COALESCE(f.problem_type,''), COALESCE(f.checklist_category,''),
		       f.title, COALESCE(f.description,''),
		       COALESCE(f.file,''), COALESCE(f.line,0), COALESCE(f.symbol,''),
		       COALESCE(f.dev_verdict,'待确认'), COALESCE(f.test_verdict,'待确认'),
		       COALESCE(l.dev_owner,''), COALESCE(l.test_owner,''),
		       COALESCE(json_extract(f.raw,'$.fix_plan.primary_fix.change'),''),
		       COALESCE(f.dev_problem_type,''), COALESCE(f.dev_severity,''),
		       COALESCE(f.dev_root_cause,''), COALESCE(f.dev_ref_links,''),
		       COALESCE(f.dev_ptype_analysis,''), COALESCE(f.dev_impact_analysis,''),
		       COALESCE(f.dev_priority_analysis,''), COALESCE(f.dev_fix_plan,''), COALESCE(f.dev_note,''),
		       COALESCE(f.dev_confirmed_by,''), COALESCE(f.dev_confirmed_at,0),
		       COALESCE(f.test_confirmed_by,''), COALESCE(f.test_confirmed_at,0)
		FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id
		JOIN libraries l ON l.id=b.library_id
		WHERE `+cond+`
		ORDER BY l.name, b.created_at, f.finding_key`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{}
	for rows.Next() {
		var id, key, libName, libURL, ptype, checklist, title, desc, file, symbol string
		var line int
		var devVerdict, testVerdict, devOwner, testOwner, fix string
		var devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP, devNote string
		var devBy, testBy string
		var devAt, testAt int64
		if err := rows.Scan(&id, &key, &libName, &libURL, &ptype, &checklist,
			&title, &desc, &file, &line, &symbol,
			&devVerdict, &testVerdict, &devOwner, &testOwner, &fix,
			&devPtype, &devSev, &devRC, &devRL, &devPA, &devIA, &devPRA, &devFP, &devNote,
			&devBy, &devAt, &testBy, &testAt); err != nil {
			return nil, err
		}
		if desc != "" {
			title = title + "\n" + desc
		}
		prURL, prStatus, prOK, err := s.latestPRForFinding(ctx, id)
		if err != nil {
			return nil, err
		}
		prSub, prLink, prMerged := prColumns(prURL, prStatus, prOK)
		op := strings.TrimSpace(strings.Join([]string{
			fmtOpTime("开发", devBy, devAt), fmtOpTime("测试", testBy, testAt)}, "\n"))
		out = append(out, []string{
			"VOD-SCAN", key, libName, libURL,
			mapProblemType(ptype), checklist, title,
			fileLine(file, line), symbol,
			devVerdict, testVerdict, devOwner, testOwner, fix,
			"否", "", "否", // issue 三列：平台无对应数据
			prSub, prLink, prMerged,
			devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP, devNote, op,
		})
	}
	return out, rows.Err()
}

// ExportBlackboxRows 黑盒用例导出行（38 列 = 21 列契约 + 等级/测试步骤/预期结果
// + 测试执行结果/测试备注/开发确认结果/确认类型/开发备注/操作人时间 + 8 开发确认字段，
// 表头见 api 层 blackboxFullHeaders；独立导出与批次全量导出「黑盒用例」sheet 共用同一列集）。
// 关联问题 = case_issue_links 指向的白盒问题（一用例多 link 时与原 COALESCE 口径一致取 related 优先、其次最早 source）。
// TODO(二期后): issue 三列同白盒，固定 否/空/否。
func (s *Store) ExportBlackboxRows(ctx context.Context, filter ExportFilter) ([][]string, error) {
	scope, args := filter.scopeSQL()
	// scope 子句里批次列别名用 f，这里主表是 c，替换一下（保持 scopeSQL 单一实现）
	if filter.BatchID != "" {
		scope = strings.Replace(scope, "f.batch_id", "c.batch_id", 1)
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.case_key, l.name, l.private_repo_url,
		       COALESCE(l.test_owner,''), COALESCE(l.dev_owner,''),
		       COALESCE(c.test_result,''), COALESCE(c.dev_result,''), c.title,
		       cl.finding_id, COALESCE(cl.role,''),
		       COALESCE(lf.problem_type,''), COALESCE(lf.title,''),
		       COALESCE(lf.file,''), COALESCE(lf.line,0), COALESCE(lf.symbol,''),
		       COALESCE(json_extract(lf.raw,'$.fix_plan.primary_fix.change'),''),
		       COALESCE(c.level,''), COALESCE(c.test_steps,''), COALESCE(c.expected_result,''),
		       COALESCE(c.test_note,''), COALESCE(c.dev_note,''), COALESCE(c.dev_confirm_type,''),
		       COALESCE(c.test_by,''), COALESCE(c.test_at,0), COALESCE(c.dev_by,''), COALESCE(c.dev_at,0),
		       COALESCE(c.dev_ptype,''), COALESCE(c.dev_severity,''), COALESCE(c.dev_root_cause,''), COALESCE(c.dev_ref_links,''),
		       COALESCE(c.dev_ptype_analysis,''), COALESCE(c.dev_impact_analysis,''), COALESCE(c.dev_priority_analysis,''), COALESCE(c.dev_fix_plan,'')
		FROM blackbox_cases c
		JOIN scan_batches b ON b.id=c.batch_id AND b.deleted_at IS NULL
		JOIN libraries l ON l.id=b.library_id AND l.deleted_at IS NULL
		LEFT JOIN case_issue_links cl ON cl.id = (
			SELECT cl2.id FROM case_issue_links cl2
			WHERE cl2.case_type='blackbox' AND cl2.case_id=c.id
			ORDER BY CASE cl2.role WHEN 'related' THEN 0 ELSE 1 END, cl2.created_at LIMIT 1)
		LEFT JOIN whitebox_findings lf ON lf.id=cl.finding_id AND lf.deleted_at IS NULL
		WHERE c.deleted_at IS NULL`+scope+`
		ORDER BY l.name, b.created_at, c.case_key`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]string{}
	for rows.Next() {
		var key, libName, libURL, testOwner, devOwner string
		var testResult, devResult, title string
		var linkedID sql.NullString
		var role, ptype, linkedTitle, file, symbol, fix string
		var line int
		var level, steps, expected string
		var testNote, devNote, confirmType, testBy, devBy string
		var testAt, devAt int64
		var devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP string
		if err := rows.Scan(&key, &libName, &libURL, &testOwner, &devOwner,
			&testResult, &devResult, &title, &linkedID, &role,
			&ptype, &linkedTitle, &file, &line, &symbol, &fix,
			&level, &steps, &expected,
			&testNote, &devNote, &confirmType, &testBy, &testAt, &devBy, &devAt,
			&devPtype, &devSev, &devRC, &devRL, &devPA, &devIA, &devPRA, &devFP); err != nil {
			return nil, err
		}
		// 问题类型：测试不通过且有关联/转出问题时取关联问题类型
		problemType := ""
		if testResult == "不通过" {
			problemType = mapProblemType(ptype)
		}
		// 测试判定是否命中历史问题（按关联 role 区分 关联/转出）
		hit := "否"
		if role == "related" {
			hit = "是"
		} else if role == "source" {
			hit = "是（转出）"
		}
		// AI判定是否是问题 = dev_result：通过→否、不通过→是、待测试留空
		aiVerdict := ""
		switch devResult {
		case "通过":
			aiVerdict = "否"
		case "不通过":
			aiVerdict = "是"
		}
		prSub, prLink, prMerged := "否", "", ""
		if linkedID.Valid && linkedID.String != "" {
			prURL, prStatus, prOK, err := s.latestPRForFinding(ctx, linkedID.String)
			if err != nil {
				return nil, err
			}
			prSub, prLink, prMerged = prColumns(prURL, prStatus, prOK)
		}
		op := strings.TrimSpace(strings.Join([]string{
			fmtOpTime("测试", testBy, testAt), fmtOpTime("开发", devBy, devAt)}, "\n"))
		out = append(out, []string{
			"VOD-SCAN", key, libName, libURL, testOwner,
			problemType, key, linkedTitle, hit,
			fileLine(file, line), symbol, title,
			aiVerdict, devOwner, fix,
			"否", "", "否", // issue 三列：平台无对应数据
			prSub, prLink, prMerged,
			level, formatTestSteps(steps), expected,
			testResult, testNote, devResult, confirmType, devNote, op,
			devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP,
		})
	}
	return out, rows.Err()
}

// formatTestSteps 黑盒测试步骤 JSON（[{action,checkpoint}]）格式化为多行文本；解析失败原样返回。
func formatTestSteps(js string) string {
	if js == "" {
		return ""
	}
	var steps []struct {
		Action     string `json:"action"`
		Checkpoint string `json:"checkpoint"`
	}
	if err := json.Unmarshal([]byte(js), &steps); err != nil || len(steps) == 0 {
		return js
	}
	lines := make([]string, 0, len(steps))
	for i, st := range steps {
		line := strconv.Itoa(i+1) + ". " + st.Action
		if st.Checkpoint != "" {
			line += " → " + st.Checkpoint
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// fmtOpTime 操作人+时间列片段（label=开发/测试；Unix 秒 → 本地时间；无人无时返回空）。
func fmtOpTime(label, by string, at int64) string {
	if by == "" && at == 0 {
		return ""
	}
	if at > 0 {
		return label + " " + by + " " + time.Unix(at, 0).Format("2006-01-02 15:04")
	}
	return label + " " + by
}

// demoExportRow 白盒 Demo 导出行（19 列；批次全量 sheet 与独立导出共用）。
func demoExportRow(c Case) []string {
	op := strings.TrimSpace(strings.Join([]string{
		fmtOpTime("开发", c.DevBy, c.DevAt), fmtOpTime("测试", c.TestBy, c.TestAt)}, "\n"))
	return []string{
		c.CaseKey, c.Title, linkedIssueText(c), c.CompileStatus, c.HapPath,
		c.TestResult, c.TestNote, c.DevResult, c.DevConfirmType, c.DevNote, op,
		c.DevPtype, c.DevSeverity, c.DevRootCause, c.DevRefLinks,
		c.DevPtypeAnalysis, c.DevImpactAnalysis, c.DevPriorityAnalysis, c.DevFixPlan,
	}
}

// grayboxExportRow 灰盒用例导出行（18 列；批次全量 sheet 与独立导出共用）。
func grayboxExportRow(c Case) []string {
	op := strings.TrimSpace(strings.Join([]string{
		fmtOpTime("开发", c.DevBy, c.DevAt), fmtOpTime("测试", c.TestBy, c.TestAt)}, "\n"))
	return []string{
		c.CaseKey, c.ClassCode, c.Title,
		c.TestResult, c.TestNote, c.DevResult, c.DevConfirmType, c.DevNote,
		linkedIssueText(c), op,
		c.DevPtype, c.DevSeverity, c.DevRootCause, c.DevRefLinks,
		c.DevPtypeAnalysis, c.DevImpactAnalysis, c.DevPriorityAnalysis, c.DevFixPlan,
	}
}

// ExportBatchData 批次全量导出的 5 个 sheet 行数据（表头在 api 层；todo/20260924.md M10）。
// 白盒问题/黑盒用例与各自独立导出共用同一全量列集（契约列 + 平台确认列）。
type ExportBatchData struct {
	Whitebox  [][]string // 白盒问题（20 列契约 + 8 开发确认字段 + 说明 + 操作人时间）
	Demos     [][]string // 白盒 Demo（11 基础列 + 8 开发确认字段）
	Blackbox  [][]string // 黑盒用例（21 列契约 + 用例信息 3 列 + 执行/确认 6 列 + 8 开发确认字段）
	Graybox   [][]string // 灰盒用例（9 基础列 + 操作人时间 + 8 开发确认字段）
	Confirmed [][]string // 确认问题（dev_verdict='是问题'）
}

// ExportBatch 批次全量导出（单工作簿 5 sheet 的行数据）。
func (s *Store) ExportBatch(ctx context.Context, batchID string) (*ExportBatchData, error) {
	d := &ExportBatchData{}
	var err error
	// 1) 白盒问题：20 列契约 + 平台确认列（与独立导出同列集）
	if d.Whitebox, err = s.ExportWhiteboxRows(ctx, FindingFilter{BatchID: batchID}); err != nil {
		return nil, err
	}
	// 2) 白盒 Demo：关联问题 = 产物 finding_id 的 key（标注「产物」）+ links（转出/关联）
	demos, err := s.queryCases(ctx, string(CaseDemo), `t.batch_id=?`, batchID)
	if err != nil {
		return nil, err
	}
	for _, c := range demos {
		d.Demos = append(d.Demos, demoExportRow(c))
	}
	// 3) 黑盒用例：21 列契约 + 用例信息/平台确认列（与独立导出同列集）
	if d.Blackbox, err = s.ExportBlackboxRows(ctx, ExportFilter{BatchID: batchID}); err != nil {
		return nil, err
	}
	// 4) 灰盒用例
	grays, err := s.queryCases(ctx, string(CaseGraybox), `t.batch_id=?`, batchID)
	if err != nil {
		return nil, err
	}
	for _, c := range grays {
		d.Graybox = append(d.Graybox, grayboxExportRow(c))
	}
	// 5) 确认问题：终版口径 dev_verdict='是问题'
	if d.Confirmed, err = s.exportConfirmedRows(ctx, batchID); err != nil {
		return nil, err
	}
	return d, nil
}

// caseScopeCond 用例独立导出的批次子查询条件（归属方/库/批次/可见集过滤；别名 b=scan_batches, l=libraries）。
func (f ExportFilter) caseScopeCond() (string, []any) {
	args := []any{}
	cond := f.Scope.SQL("l.id", &args)
	if f.Vendor == "_ours" {
		cond += ` AND l.vendor_id IS NULL`
	} else if f.Vendor != "" {
		cond += ` AND l.vendor_id=?`
		args = append(args, f.Vendor)
	}
	if f.BatchID != "" {
		cond += ` AND b.id=?`
		args = append(args, f.BatchID)
	}
	if f.LibraryID != "" {
		cond += ` AND l.id=?`
		args = append(args, f.LibraryID)
	}
	return cond, args
}

// ExportCaseRows 白盒 Demo / 灰盒用例独立导出行：行内容与批次全量导出对应 sheet 一致，
// 前补「库名 / 扫描批次」两列上下文（独立导出可跨库跨批次）。
func (s *Store) ExportCaseRows(ctx context.Context, typ CaseType, filter ExportFilter) ([][]string, error) {
	if typ != CaseDemo && typ != CaseGraybox {
		return nil, fmt.Errorf("ExportCaseRows 仅支持 demo/graybox，收到 %q", typ)
	}
	scope, args := filter.caseScopeCond()
	// 批次上下文：batchID → [库名, 分支]
	ctxRows, err := s.DB.QueryContext(ctx, `
		SELECT b.id, l.name, b.branch_name FROM scan_batches b
		JOIN libraries l ON l.id=b.library_id
		WHERE b.deleted_at IS NULL AND l.deleted_at IS NULL`+scope, args...)
	if err != nil {
		return nil, err
	}
	batchCtx := map[string][2]string{}
	for ctxRows.Next() {
		var id, name, branch string
		if err := ctxRows.Scan(&id, &name, &branch); err != nil {
			ctxRows.Close()
			return nil, err
		}
		batchCtx[id] = [2]string{name, branch}
	}
	ctxRows.Close()
	if err := ctxRows.Err(); err != nil {
		return nil, err
	}
	cases, err := s.queryCases(ctx, string(typ),
		`t.batch_id IN (SELECT b.id FROM scan_batches b JOIN libraries l ON l.id=b.library_id
			WHERE b.deleted_at IS NULL AND l.deleted_at IS NULL`+scope+`)`, args...)
	if err != nil {
		return nil, err
	}
	out := [][]string{}
	for _, c := range cases {
		bc := batchCtx[c.BatchID]
		var row []string
		if typ == CaseDemo {
			row = demoExportRow(c)
		} else {
			row = grayboxExportRow(c)
		}
		out = append(out, append([]string{bc[0], bc[1]}, row...))
	}
	return out, nil
}

// linkedIssueText 用例的关联问题列文本：产物直关联 finding_key 在前（标注「产物」），
// 其后为 case_issue_links 逐条（转出/关联标注 role）。
func linkedIssueText(c Case) string {
	lines := []string{}
	if c.FindingKey != "" {
		lines = append(lines, c.FindingKey+"（产物）")
	}
	for _, l := range c.LinkedIssues {
		role := "关联"
		if l.Role == "source" {
			role = "转出"
		}
		key := l.FindingKey
		if key == "" {
			key = l.FindingID
		}
		lines = append(lines, key+"（"+role+"）")
	}
	return strings.Join(lines, "\n")
}

// exportConfirmedRows 确认问题 sheet 行：编号/标题/问题类型/等级/根因/修复方案/关联用例数/修复组/PR 状态。
func (s *Store) exportConfirmedRows(ctx context.Context, batchID string) ([][]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id, f.finding_key, f.title,
		       COALESCE(NULLIF(f.dev_problem_type,''), f.problem_type, ''),
		       COALESCE(f.dev_severity,''), COALESCE(f.dev_root_cause,''), COALESCE(f.dev_fix_plan,'')
		FROM whitebox_findings f
		WHERE f.batch_id=? AND f.deleted_at IS NULL AND f.dev_verdict='是问题'
		ORDER BY f.finding_key`, batchID)
	if err != nil {
		return nil, err
	}
	type row struct{ id, key, title, ptype, sev, rc, fp string }
	list := []row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.key, &r.title, &r.ptype, &r.sev, &r.rc, &r.fp); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := [][]string{}
	for _, r := range list {
		// 关联用例数（case_issue_links 计数，转出+关联都算）
		var linkCnt int
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM case_issue_links WHERE finding_id=?`, r.id).Scan(&linkCnt); err != nil {
			return nil, err
		}
		// 关联修复组（标题+状态；组级 + commit 级 dev 关联，口径同 loadFindingChain）
		grows, err := s.DB.QueryContext(ctx, `
			SELECT DISTINCT g.title, g.status FROM fix_groups g WHERE g.deleted_at IS NULL AND g.id IN (
				SELECT l.owner_id FROM fix_links l WHERE l.owner_type='group' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev'
				UNION
				SELECT c.fix_group_id FROM fix_links l JOIN fix_commits c ON c.id=l.owner_id
				WHERE l.owner_type='commit' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev' AND c.deleted_at IS NULL
			) ORDER BY g.title`, r.id, r.id)
		if err != nil {
			return nil, err
		}
		groups := []string{}
		for grows.Next() {
			var t, st string
			if err := grows.Scan(&t, &st); err != nil {
				grows.Close()
				return nil, err
			}
			groups = append(groups, t+"（"+st+"）")
		}
		grows.Close()
		// 最新关联 PR 状态（无 PR 留空）
		_, prStatus, prOK, err := s.latestPRForFinding(ctx, r.id)
		if err != nil {
			return nil, err
		}
		if !prOK {
			prStatus = ""
		}
		ptype := mapProblemType(r.ptype)
		if ptype == "" {
			ptype = r.ptype // dev_problem_type 自由文本时原样
		}
		out = append(out, []string{
			r.key, r.title, ptype, r.sev, r.rc, r.fp,
			strconv.Itoa(linkCnt), strings.Join(groups, "\n"), prStatus,
		})
	}
	return out, nil
}

// LibExportFilter 工作台导出筛选（与前端 dashFilter 同口径：类型/负责人/标签/批次分支/推送人/关键字）。
type LibExportFilter struct {
	Type   string
	Owner  string
	Tags   string // 逗号分隔，任一命中
	Branch string
	Pusher string
	Q      string
}

// matchLib 库级筛选（type/owner/tags/q 在库字段上；branch/pusher 需批次维度，调用方处理）。
func (f LibExportFilter) matchLib(l Library) bool {
	if f.Type != "" && l.ProjectType != f.Type {
		return false
	}
	if f.Owner != "" {
		o := strings.ToLower(f.Owner)
		if !strings.Contains(strings.ToLower(l.DevOwner), o) && !strings.Contains(strings.ToLower(l.TestOwner), o) {
			return false
		}
	}
	if f.Tags != "" {
		hit := false
		for _, t := range strings.Split(f.Tags, ",") {
			if t = strings.TrimSpace(t); t != "" && strings.Contains(l.Tags, t) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if f.Q != "" {
		q := strings.ToLower(f.Q)
		hay := strings.ToLower(l.Name + " " + l.PrivateRepoURL + " " + l.DevOwner + " " + l.TestOwner)
		if !strings.Contains(hay, q) {
			return false
		}
	}
	return true
}

// ExportLibraryRows 工作台库列表导出行（列对齐工作台 DASH_COLUMNS；筛选同口径；sc 可见库集合过滤，权限 G4）。
func (s *Store) ExportLibraryRows(ctx context.Context, filter LibExportFilter, sc LibScope) ([][]string, error) {
	libs, err := s.ListLibraries(ctx, sc)
	if err != nil {
		return nil, err
	}
	prog, err := s.AllLibraryProgress(ctx, sc)
	if err != nil {
		return nil, err
	}
	batches, err := s.ListAllBatches(ctx, sc)
	if err != nil {
		return nil, err
	}
	bsByLib := map[string][]ScanBatchWithLib{}
	for _, b := range batches {
		bsByLib[b.LibraryID] = append(bsByLib[b.LibraryID], b)
	}
	branchOK := func(id string) bool {
		if f := strings.ToLower(filter.Branch); f != "" {
			for _, b := range bsByLib[id] {
				if strings.Contains(strings.ToLower(b.BranchName), f) {
					return true
				}
			}
			return false
		}
		return true
	}
	pusherOK := func(id string) bool {
		if f := strings.ToLower(filter.Pusher); f != "" {
			for _, b := range bsByLib[id] {
				if strings.Contains(strings.ToLower(b.PushedBy), f) {
					return true
				}
			}
			return false
		}
		return true
	}
	numPct := func(done, total int) string { return fmt.Sprintf("%d/%d", done, total) }
	out := [][]string{}
	for _, l := range libs {
		if !filter.matchLib(l) || !branchOK(l.ID) || !pusherOK(l.ID) {
			continue
		}
		p := prog[l.ID]
		if p == nil {
			p = &LibraryProgress{}
		}
		branches, pushers := []string{}, []string{}
		seen := map[string]bool{}
		for _, b := range bsByLib[l.ID] {
			branches = append(branches, b.BranchName)
			if b.PushedBy != "" && !seen[b.PushedBy] {
				seen[b.PushedBy] = true
				pushers = append(pushers, b.PushedBy)
			}
		}
		out = append(out, []string{
			l.Name, strings.ToUpper(l.ProjectType), l.PrivateRepoURL, l.Tags,
			l.DevOwner, l.TestOwner,
			strings.Join(branches, "\n"), strings.Join(pushers, "、"),
			numPct(p.FindingsConfirmed, p.FindingsTotal),
			numPct(p.DemoTest, p.DemoTotal) + " / " + numPct(p.DemoDev, p.DemoTotal),
			numPct(p.BbTest, p.BbTotal) + " / " + numPct(p.BbDev, p.BbTotal),
			numPct(p.GbTest, p.GbTotal) + " / " + numPct(p.GbDev, p.GbTotal),
			strconv.Itoa(p.PendingGroups),
			strconv.Itoa(p.PROpen), strconv.Itoa(p.PRMerged), strconv.Itoa(p.PRClosed),
		})
	}
	return out, nil
}
