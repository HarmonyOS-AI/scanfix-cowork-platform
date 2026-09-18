// Excel 导出数据查询（二期）：白盒问题 / 黑盒用例导出为 [][]string 行，
// 列契约对齐 VOD-SCAN src/vodscan_web/whitebox/export.py（WHITEBOX 20 列 / BLACKBOX 21 列）。
package store

import (
	"context"
	"database/sql"
	"strconv"
)

// ExportFilter 导出范围：BatchID 限定单批次，LibraryID 限定库，均空=全部。
type ExportFilter struct {
	BatchID   string
	LibraryID string
}

// scopeSQL 批次/库过滤子句（经 scan_batches b + libraries l join）。
func (f ExportFilter) scopeSQL() (string, []any) {
	if f.BatchID != "" {
		return " AND f.batch_id=?", []any{f.BatchID}
	}
	if f.LibraryID != "" {
		return " AND l.id=?", []any{f.LibraryID}
	}
	return "", nil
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

// ExportWhiteboxRows 白盒问题导出行（20 列，表头见 api 层 WHITEBOX_HEADERS）。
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
		       COALESCE(json_extract(f.raw,'$.fix_plan.primary_fix.change'),'')
		FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id
		JOIN libraries l ON l.id=b.library_id
		LEFT JOIN issue_families fam ON fam.id=f.family_id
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
		if err := rows.Scan(&id, &key, &libName, &libURL, &ptype, &checklist,
			&title, &desc, &file, &line, &symbol,
			&devVerdict, &testVerdict, &devOwner, &testOwner, &fix); err != nil {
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
		out = append(out, []string{
			"VOD-SCAN", key, libName, libURL,
			mapProblemType(ptype), checklist, title,
			fileLine(file, line), symbol,
			devVerdict, testVerdict, devOwner, testOwner, fix,
			"否", "", "否", // issue 三列：平台无对应数据
			prSub, prLink, prMerged,
		})
	}
	return out, rows.Err()
}

// ExportBlackboxRows 黑盒用例导出行（21 列，表头见 api 层 BLACKBOX_HEADERS）。
// 关联问题 = COALESCE(related_finding_id, derived_finding_id) 指向的白盒问题。
// TODO(二期后): issue 三列同白盒，固定 否/空/否。
func (s *Store) ExportBlackboxRows(ctx context.Context, filter ExportFilter) ([][]string, error) {
	scope, args := filter.scopeSQL()
	// scope 子句里别名用 f，这里主表是 c，替换一下（保持 scopeSQL 单一实现）
	if filter.BatchID != "" {
		scope = " AND c.batch_id=?"
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.case_key, l.name, l.private_repo_url,
		       COALESCE(l.test_owner,''), COALESCE(l.dev_owner,''),
		       COALESCE(c.test_result,''), COALESCE(c.dev_result,''), c.title,
		       COALESCE(c.related_finding_id, c.derived_finding_id),
		       COALESCE(lf.problem_type,''), COALESCE(lf.title,''),
		       COALESCE(lf.file,''), COALESCE(lf.line,0), COALESCE(lf.symbol,''),
		       COALESCE(json_extract(lf.raw,'$.fix_plan.primary_fix.change'),''),
		       CASE WHEN c.related_finding_id IS NOT NULL THEN 1 ELSE 0 END,
		       CASE WHEN c.related_finding_id IS NULL AND c.derived_finding_id IS NOT NULL THEN 1 ELSE 0 END
		FROM blackbox_cases c
		JOIN scan_batches b ON b.id=c.batch_id AND b.deleted_at IS NULL
		JOIN libraries l ON l.id=b.library_id AND l.deleted_at IS NULL
		LEFT JOIN whitebox_findings lf ON lf.id=COALESCE(c.related_finding_id, c.derived_finding_id) AND lf.deleted_at IS NULL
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
		var ptype, linkedTitle, file, symbol, fix string
		var line int
		var hasRelated, hasDerived int
		if err := rows.Scan(&key, &libName, &libURL, &testOwner, &devOwner,
			&testResult, &devResult, &title, &linkedID,
			&ptype, &linkedTitle, &file, &line, &symbol, &fix,
			&hasRelated, &hasDerived); err != nil {
			return nil, err
		}
		// 问题类型：测试不通过且有关联/转出问题时取关联问题类型
		problemType := ""
		if testResult == "不通过" {
			problemType = mapProblemType(ptype)
		}
		// 测试判定是否命中历史问题
		hit := "否"
		if hasRelated == 1 {
			hit = "是"
		} else if hasDerived == 1 {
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
		out = append(out, []string{
			"VOD-SCAN", key, libName, libURL, testOwner,
			problemType, key, linkedTitle, hit,
			fileLine(file, line), symbol, title,
			aiVerdict, devOwner, fix,
			"否", "", "否", // issue 三列：平台无对应数据
			prSub, prLink, prMerged,
		})
	}
	return out, rows.Err()
}
