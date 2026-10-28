// Excel 导出数据查询：四类发现条目 + 确认问题 + 工作台库列表导出为 [][]string 行。
// 列序统一（2026-10-14 用户定）：已知信息（产物/上下文）→ 测试填写 → 开发填写 → 修复轮次 → PR/综合状态。
// 产物列带血缘前缀（扫描类型/AI 修复建议/用例等级），与人工确认字段区分；恒空的 issue 三列已删除。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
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

// latestPRBatch 批量取多条问题各自经 fix_links→fix_groups→upstream_prs 的最新一条关联 PR。
// 口径与 loadFindingChain/loadChainsBatch 一致：组级 + commit 级关联、只认 source='dev'
//（AI 预审预选不推进状态机，不计入导出；设计 8.2）；最新 = 关联组内 created_at 最大的 PR。
// 返回 finding_id → [pr_url, status]；无关联的问题不出现在 map 里。
// 导出去 N+1（2026-10-23）：先批量取 finding→组 id 集，再按组集一次拉 PR 按 created_at DESC 分组取首条。
func (s *Store) latestPRBatch(ctx context.Context, findingIDs []string) (map[string][2]string, error) {
	out := map[string][2]string{}
	if len(findingIDs) == 0 {
		return out, nil
	}
	idsJSON := toJSON(findingIDs)
	// 1) finding → 关联组 id 集（组级 + commit 级 dev 关联；UNION 两段各一份占位符）
	lrows, err := s.DB.QueryContext(ctx, `
		SELECT l.target_id, l.owner_id FROM fix_links l
		WHERE l.owner_type='group' AND l.target_type='whitebox_finding' AND l.source='dev'
		  AND l.target_id IN (SELECT value FROM json_each(?))
		UNION ALL
		SELECT l.target_id, c.fix_group_id FROM fix_links l
		JOIN fix_commits c ON c.id=l.owner_id AND c.deleted_at IS NULL
		WHERE l.owner_type='commit' AND l.target_type='whitebox_finding' AND l.source='dev'
		  AND l.target_id IN (SELECT value FROM json_each(?))`, idsJSON, idsJSON)
	if err != nil {
		return nil, err
	}
	groupsByFinding := map[string]map[string]bool{}
	for lrows.Next() {
		var fid, gid string
		if err := lrows.Scan(&fid, &gid); err != nil {
			lrows.Close()
			return nil, err
		}
		if groupsByFinding[fid] == nil {
			groupsByFinding[fid] = map[string]bool{}
		}
		groupsByFinding[fid][gid] = true
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}
	if len(groupsByFinding) == 0 {
		return out, nil
	}
	// 2) 相关组的 PR 一次拉取按 created_at DESC：每组首条即最新（含 created_at 供跨组比新）
	gidSet := map[string]bool{}
	gids := []string{}
	for _, gs := range groupsByFinding {
		for gid := range gs {
			if !gidSet[gid] {
				gidSet[gid] = true
				gids = append(gids, gid)
			}
		}
	}
	prows, err := s.DB.QueryContext(ctx, `
		SELECT p.fix_group_id, p.pr_url, COALESCE(p.status,''), p.created_at
		FROM upstream_prs p
		WHERE p.deleted_at IS NULL AND p.fix_group_id IN (SELECT value FROM json_each(?))
		ORDER BY p.created_at DESC`, toJSON(gids))
	if err != nil {
		return nil, err
	}
	type prInfo struct {
		url, status string
		at          int64
	}
	latestByGroup := map[string]prInfo{}
	for prows.Next() {
		var gid, url, st string
		var at int64
		if err := prows.Scan(&gid, &url, &st, &at); err != nil {
			prows.Close()
			return nil, err
		}
		if _, ok := latestByGroup[gid]; !ok { // DESC 首条即最新
			latestByGroup[gid] = prInfo{url, st, at}
		}
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return nil, err
	}
	// 3) 组装：finding 在其关联组集中取 created_at 最大者（等价原 ORDER BY created_at DESC LIMIT 1）
	atByFinding := map[string]int64{}
	for fid, gs := range groupsByFinding {
		for gid := range gs {
			pi, ok := latestByGroup[gid]
			if !ok {
				continue
			}
			if cur, has := atByFinding[fid]; !has || pi.at > cur {
				atByFinding[fid] = pi.at
				out[fid] = [2]string{pi.url, pi.status}
			}
		}
	}
	return out, nil
}

// caseLinkCountsBatch 批量取多条问题的关联用例数（case_issue_links 计数，转出+关联都算）。
func (s *Store) caseLinkCountsBatch(ctx context.Context, findingIDs []string) (map[string]int, error) {
	out := map[string]int{}
	if len(findingIDs) == 0 {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT finding_id, COUNT(*) FROM case_issue_links
		WHERE finding_id IN (SELECT value FROM json_each(?)) GROUP BY finding_id`, toJSON(findingIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var fid string
		var cnt int
		if err := rows.Scan(&fid, &cnt); err != nil {
			return nil, err
		}
		out[fid] = cnt
	}
	return out, rows.Err()
}

// groupsOfFindingsBatch 批量取多条问题的关联修复组（标题+状态；组级 + commit 级 dev 关联，
// 口径同 exportConfirmedRows 原内嵌查询：按 (title,status) 去重、按标题排序）。
func (s *Store) groupsOfFindingsBatch(ctx context.Context, findingIDs []string) (map[string][][2]string, error) {
	out := map[string][][2]string{}
	if len(findingIDs) == 0 {
		return out, nil
	}
	idsJSON := toJSON(findingIDs)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT l.target_id, g.title, g.status FROM fix_links l
		JOIN fix_groups g ON g.id=l.owner_id AND g.deleted_at IS NULL
		WHERE l.owner_type='group' AND l.target_type='whitebox_finding' AND l.source='dev'
		  AND l.target_id IN (SELECT value FROM json_each(?))
		UNION ALL
		SELECT l.target_id, g.title, g.status FROM fix_links l
		JOIN fix_commits c ON c.id=l.owner_id AND c.deleted_at IS NULL
		JOIN fix_groups g ON g.id=c.fix_group_id AND g.deleted_at IS NULL
		WHERE l.owner_type='commit' AND l.target_type='whitebox_finding' AND l.source='dev'
		  AND l.target_id IN (SELECT value FROM json_each(?))`, idsJSON, idsJSON)
	if err != nil {
		return nil, err
	}
	seen := map[string]map[[2]string]bool{}
	for rows.Next() {
		var fid, title, status string
		if err := rows.Scan(&fid, &title, &status); err != nil {
			rows.Close()
			return nil, err
		}
		if seen[fid] == nil {
			seen[fid] = map[[2]string]bool{}
		}
		pair := [2]string{title, status}
		if !seen[fid][pair] { // DISTINCT (title,status) 口径
			seen[fid][pair] = true
			out[fid] = append(out[fid], pair)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for fid := range out { // ORDER BY g.title 口径（SQLite BINARY 排序 = Go 字节序）
		sort.Slice(out[fid], func(i, j int) bool { return out[fid][i][0] < out[fid][j][0] })
	}
	return out, nil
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

// ExportWhiteboxRows 白盒问题导出行（34 列，列序：已知信息 → 开发填写 → 修复轮次 → PR/综合状态；
// 表头见 api 层 whiteboxFullHeaders；独立导出与批次全量导出「白盒问题」sheet 共用同一列集）。
// 白盒问题仅开发单侧确认（终版单一口径，2026-09-28 定）——无测试确认列（test_* 为历史残留，不再写入）。
// 筛选与问题总表同口径（findingCond，含多值枚举/负责人/时间段；排序固定按库+批次+编号）。
func (s *Store) ExportWhiteboxRows(ctx context.Context, filter FindingFilter) ([][]string, error) {
	cond, args := findingCond(filter)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id, f.finding_key, l.name, l.private_repo_url,
		       COALESCE(f.problem_type,''), COALESCE(f.checklist_category,''),
		       f.title, COALESCE(f.description,''),
		       COALESCE(f.file,''), COALESCE(f.line,0), COALESCE(f.symbol,''),
		       COALESCE(f.dev_verdict,'待确认'),
		       COALESCE(l.dev_owner,''), COALESCE(l.test_owner,''),
		       COALESCE(CASE WHEN json_valid(f.raw) THEN json_extract(f.raw,'$.fix_plan.primary_fix.change') END,''),
		       COALESCE(f.dev_problem_type,''), COALESCE(f.dev_severity,''),
		       COALESCE(f.dev_root_cause,''), COALESCE(f.dev_ref_links,''),
		       COALESCE(f.dev_ptype_analysis,''), COALESCE(f.dev_impact_analysis,''),
		       COALESCE(f.dev_priority_analysis,''), COALESCE(f.dev_fix_plan,''), COALESCE(f.dev_note,''),
		       COALESCE(f.dev_confirmed_by,''), COALESCE(f.dev_confirmed_at,0), COALESCE(f.needs_review,0),
		       COALESCE(b.branch_name,''), COALESCE(vn.name,'平台方'),
		       f.updated_at
		FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id
		JOIN libraries l ON l.id=b.library_id
		LEFT JOIN vendors vn ON vn.id=l.vendor_id
		WHERE `+cond+`
		ORDER BY l.name, b.created_at, f.finding_key`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type wbRow struct {
		id, verdict string
		needsReview bool
		updatedAt   int64
		base        []string // 第 1~26 列（修复轮次列之前）
	}
	list := []wbRow{}
	for rows.Next() {
		var id, key, libName, libURL, ptype, checklist, title, desc, file, symbol string
		var line int
		var devVerdict, devOwner, testOwner, fix string
		var devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP, devNote string
		var devBy, branch, vendor string
		var devAt, updatedAt int64
		var needsReview bool
		if err := rows.Scan(&id, &key, &libName, &libURL, &ptype, &checklist,
			&title, &desc, &file, &line, &symbol,
			&devVerdict, &devOwner, &testOwner, &fix,
			&devPtype, &devSev, &devRC, &devRL, &devPA, &devIA, &devPRA, &devFP, &devNote,
			&devBy, &devAt, &needsReview,
			&branch, &vendor, &updatedAt); err != nil {
			return nil, err
		}
		if desc != "" {
			title = title + "\n" + desc
		}
		list = append(list, wbRow{
			id: id, verdict: devVerdict, needsReview: needsReview, updatedAt: updatedAt,
			base: []string{
				// 已知信息：来源/编号/库/分支/归属方/责任人/产物字段
				"VOD-SCAN", key, libName, libURL, branch, vendor, devOwner, testOwner,
				mapProblemType(ptype), checklist, title, fileLine(file, line), symbol, fix,
				// 开发填写（白盒问题仅开发单侧确认）
				devVerdict, devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP, devNote,
				devBy, fmtT(devAt),
			},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // 先放行主查询游标再做批量预取（防 rows 未关占连接）
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].id
	}
	// 综合状态（批量链式派生，与列表页同一状态机，含修复轮次反哺）+ 修复轮次摘要 + 最新关联 PR
	chains, err := s.loadChainsBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	rounds, err := s.roundsTextBatch(ctx, "whitebox_finding", ids)
	if err != nil {
		return nil, err
	}
	links, err := s.roundsLinksBatch(ctx, "whitebox_finding", ids)
	if err != nil {
		return nil, err
	}
	prs, err := s.latestPRBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := [][]string{}
	// 综合状态筛选（与列表 ListAllFindings 同一口径；「需复核」为虚拟状态匹配 needs_review 标记）。
	// 此前导出静默忽略该筛选，列表与导出结果不一致（2026-10-19 补齐）。
	derivedSet := map[string]bool{}
	for _, v := range filter.Derived {
		derivedSet[v] = true
	}
	for _, r := range list {
		chain := chains[r.id]
		if chain == nil {
			chain = &findingChain{}
		}
		derived := deriveFindingStatus(r.verdict, chain.GroupStatuses, chain.VerifyTotal, chain.VerifyPass,
			chain.LatestPRStatus, chain.LatestUpstreamRes, chain.LatestRound)
		if len(derivedSet) > 0 && !derivedSet[derived] && !(derivedSet["需复核"] && r.needsReview) {
			continue
		}
		lk := links[r.id]
		pr, prOK := prs[r.id]
		prSub, prLink, prMerged := prColumns(pr[0], pr[1], prOK)
		row := append(append(append(append([]string{}, r.base...), rounds[r.id]), lk[0], lk[1]), prSub, prLink, prMerged)
		out = append(out, append(row, derived, fmtT(r.updatedAt)))
	}
	return out, nil
}

// ExportBlackboxRows 黑盒用例导出行（42 列，列序：已知信息（含关联问题产物字段）→ 测试填写 → 开发填写 → 修复轮次 → PR；
// 表头见 api 层 blackboxFullHeaders；独立导出与批次全量导出「黑盒用例」sheet 共用同一列集）。
// 关联问题 = case_issue_links 指向的白盒问题（一用例多 link 时与原 COALESCE 口径一致取 related 优先、其次最早 source）。
// 注：老契约的「用例编号」（与编号重复）、「AI判定是否是问题」（与开发确认结果重复）、
// issue 三列（平台无对应数据恒空）已删除。
func (s *Store) ExportBlackboxRows(ctx context.Context, filter ExportFilter) ([][]string, RowImages, error) {
	scope, args := filter.scopeSQL()
	// scope 子句里批次列别名用 f，这里主表是 c，替换一下（保持 scopeSQL 单一实现）
	if filter.BatchID != "" {
		scope = strings.Replace(scope, "f.batch_id", "c.batch_id", 1)
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.id, c.case_key, l.name, l.private_repo_url,
		       COALESCE(l.test_owner,''), COALESCE(l.dev_owner,''),
		       COALESCE(c.test_result,''), COALESCE(c.dev_result,''), c.title,
		       cl.finding_id, COALESCE(cl.role,''),
		       COALESCE(lf.problem_type,''), COALESCE(lf.title,''),
		       COALESCE(lf.file,''), COALESCE(lf.line,0), COALESCE(lf.symbol,''),
		       COALESCE(CASE WHEN json_valid(lf.raw) THEN json_extract(lf.raw,'$.fix_plan.primary_fix.change') END,''),
		       COALESCE(c.level,''), COALESCE(c.test_steps,''), COALESCE(c.expected_result,''),
		       COALESCE(c.test_note,''), COALESCE(c.dev_note,''), COALESCE(c.dev_confirm_type,''),
		       COALESCE(c.test_by,''), COALESCE(c.test_at,0), COALESCE(c.dev_by,''), COALESCE(c.dev_at,0),
		       COALESCE(c.dev_ptype,''), COALESCE(c.dev_severity,''), COALESCE(c.dev_root_cause,''), COALESCE(c.dev_ref_links,''),
		       COALESCE(c.dev_ptype_analysis,''), COALESCE(c.dev_impact_analysis,''), COALESCE(c.dev_priority_analysis,''), COALESCE(c.dev_fix_plan,''),
		       COALESCE(c.module_code,''), COALESCE(c.module_name,''), COALESCE(c.demo_compile_status,'')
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
		return nil, nil, err
	}
	defer rows.Close()
	type bbRow struct {
		id        string
		linkedFID string // 关联/转出的问题 id（PR 列批量预取用；空=无关联）
		base      []string // 第 1~36 列（修复轮次列之前）
	}
	list := []bbRow{}
	for rows.Next() {
		var id, key, libName, libURL, testOwner, devOwner string
		var testResult, devResult, title string
		var linkedID sql.NullString
		var role, ptype, linkedTitle, file, symbol, fix string
		var line int
		var level, steps, expected string
		var testNote, devNote, confirmType, testBy, devBy string
		var testAt, devAt int64
		var devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP string
		var moduleCode, moduleName, demoCompile string
		if err := rows.Scan(&id, &key, &libName, &libURL, &testOwner, &devOwner,
			&testResult, &devResult, &title, &linkedID, &role,
			&ptype, &linkedTitle, &file, &line, &symbol, &fix,
			&level, &steps, &expected,
			&testNote, &devNote, &confirmType, &testBy, &testAt, &devBy, &devAt,
			&devPtype, &devSev, &devRC, &devRL, &devPA, &devIA, &devPRA, &devFP,
			&moduleCode, &moduleName, &demoCompile); err != nil {
			return nil, nil, err
		}
		// 问题类型：测试不通过且有关联/转出问题时取关联问题类型
		problemType := ""
		if testResult == "不通过" {
			problemType = mapProblemType(ptype)
		}
		// 命中历史问题：系统按 case_issue_links 关联关系推导（关联/转出；非测试手工判定）
		hit := "否"
		if role == "related" {
			hit = "是（关联）"
		} else if role == "source" {
			hit = "是（转出）"
		}
		linkedFID := ""
		if linkedID.Valid {
			linkedFID = linkedID.String
		}
		module := strings.TrimSpace(moduleCode + " " + moduleName)
		list = append(list, bbRow{
			id:        id,
			linkedFID: linkedFID,
			base: []string{
				// 已知信息：来源/编号/库/责任人/用例产物字段
				"VOD-SCAN", key, libName, libURL, testOwner, devOwner,
				title, module, level, demoCompile, formatTestSteps(steps), expected,
				// 测试填写（测试图片计数在下方第二轮回填，base 下标 14）
				testResult, testNote, "", testBy, fmtT(testAt),
				// 关联问题（命中方式 + 产物字段）
				linkedTitle, hit, problemType, fileLine(file, line), symbol, fix,
				// 开发填写
				devResult, confirmType,
				devPtype, devSev, devRC, devRL, devPA, devIA, devPRA, devFP,
				devNote, devBy, fmtT(devAt),
			},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close() // 先放行主查询游标再做批量预取（防 rows 未关占连接）
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].id
	}
	// 关联问题的最新 PR 批量预取（按关联问题 id 去重，避免同问题被多用例关联时重复查）
	linkedSet := map[string]bool{}
	linkedIDs := []string{}
	for i := range list {
		if fid := list[i].linkedFID; fid != "" && !linkedSet[fid] {
			linkedSet[fid] = true
			linkedIDs = append(linkedIDs, fid)
		}
	}
	prs, err := s.latestPRBatch(ctx, linkedIDs)
	if err != nil {
		return nil, nil, err
	}
	rounds, err := s.roundsTextBatch(ctx, "blackbox_case", ids)
	if err != nil {
		return nil, nil, err
	}
	links, err := s.roundsLinksBatch(ctx, "blackbox_case", ids)
	if err != nil {
		return nil, nil, err
	}
	atts, err := s.attachmentsByOwners(ctx, "blackbox_case", ids)
	if err != nil {
		return nil, nil, err
	}
	out := [][]string{}
	for _, r := range list {
		r.base[14] = attCountText(atts[r.id]) // 测试图片计数
		lk := links[r.id]
		pr, prOK := prs[r.linkedFID]
		prSub, prLink, prMerged := prColumns(pr[0], pr[1], prOK)
		row := append(append(append(append([]string{}, r.base...), rounds[r.id]), lk[0], lk[1]), prSub, prLink, prMerged)
		out = append(out, row)
	}
	return out, rowImagesFrom(atts, ids), nil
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

// fmtT Unix 秒 → 本地 "2006-01-02 15:04"（0 → ""）。导出的独立时间列用。
func fmtT(at int64) string {
	if at <= 0 {
		return ""
	}
	return time.Unix(at, 0).Format("2006-01-02 15:04")
}

// demoExportRow 白盒 Demo 导出行（26 列：已知信息 → 测试填写（含测试图片计数）→ 开发填写 → 修复轮次 → 关联链接；
// 批次全量 sheet 与独立导出共用；rounds=修复轮次摘要，attText=测试图片计数，links=[关联issue, 关联PR]）。
func demoExportRow(c Case, rounds, attText string, links [2]string) []string {
	return []string{
		// 已知信息
		c.CaseKey, c.Title, linkedIssueText(c), c.CompileStatus, c.HapPath,
		// 测试填写
		c.TestResult, c.TestNote, attText, c.TestBy, fmtT(c.TestAt),
		// 开发填写
		c.DevResult, c.DevConfirmType,
		c.DevPtype, c.DevSeverity, c.DevRootCause, c.DevRefLinks,
		c.DevPtypeAnalysis, c.DevImpactAnalysis, c.DevPriorityAnalysis, c.DevFixPlan,
		c.DevNote, c.DevBy, fmtT(c.DevAt),
		// 修复轮次 → 关联链接
		rounds, links[0], links[1],
	}
}

// grayboxExportRow 灰盒用例导出行（25 列，列序同 demo；归属类带 raw 里的 class_name：名称（编码））。
func grayboxExportRow(c Case, rounds, attText string, links [2]string) []string {
	className := c.ClassCode
	if c.ClassName != "" && c.ClassName != c.ClassCode {
		className = c.ClassName + "（" + c.ClassCode + "）"
	}
	return []string{
		// 已知信息
		c.CaseKey, className, c.Title, linkedIssueText(c),
		// 测试填写
		c.TestResult, c.TestNote, attText, c.TestBy, fmtT(c.TestAt),
		// 开发填写
		c.DevResult, c.DevConfirmType,
		c.DevPtype, c.DevSeverity, c.DevRootCause, c.DevRefLinks,
		c.DevPtypeAnalysis, c.DevImpactAnalysis, c.DevPriorityAnalysis, c.DevFixPlan,
		c.DevNote, c.DevBy, fmtT(c.DevAt),
		// 修复轮次 → 关联链接
		rounds, links[0], links[1],
	}
}

// caseIDs 提取用例 id 集（轮次摘要批量加载用）。
func caseIDs(cases []Case) []string {
	ids := make([]string, len(cases))
	for i, c := range cases {
		ids[i] = c.ID
	}
	return ids
}

// RowImages 导出行 → 测试图片文件路径（行 0 基，与导出行一一对应；api 层 xlsx 嵌图用，每行最多 4 张）。
// 按用例 id 匹配（case_key 跨库可重复，按 key 会错挂）。
type RowImages map[int][]string

// rowImagesFrom 按导出行序（ids 与行一一对应）生成嵌图路径表。
func rowImagesFrom(atts map[string][]Attachment, ids []string) RowImages {
	out := RowImages{}
	for i, id := range ids {
		for j, a := range atts[id] {
			if j >= 4 {
				break
			}
			out[i] = append(out[i], AttachmentPath(a.Filename))
		}
	}
	return out
}

// attCountText 附件数 → 「N 张」（0 → ""）。
func attCountText(atts []Attachment) string {
	if len(atts) == 0 {
		return ""
	}
	return fmt.Sprintf("%d 张", len(atts))
}

// ExportBatchData 批次全量导出的 5 个 sheet 行数据（表头在 api 层；todo/20260924.md M10）。
// 全部 sheet 与各自独立导出共用同一列集，列序统一：已知信息 → 测试填写 → 开发填写 → 修复轮次 → PR/状态。
type ExportBatchData struct {
	Whitebox  [][]string // 白盒问题（34 列；仅开发单侧确认）
	Demos     [][]string // 白盒 Demo（26 列）
	Blackbox  [][]string // 黑盒用例（42 列）
	Graybox   [][]string // 灰盒用例（25 列）
	Confirmed [][]string // 确认问题（dev_verdict='是问题'，15 列）
	// 三类用例 sheet 的嵌图（行 0 基 → 测试图片文件路径，与行数据同序）
	DemoImages    RowImages
	BlackboxImages RowImages
	GrayboxImages RowImages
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
	demos, err := s.queryCases(ctx, string(CaseDemo), `t.batch_id=?`, false, false, batchID)
	if err != nil {
		return nil, err
	}
	demoRounds, err := s.roundsTextBatch(ctx, "whitebox_demo", caseIDs(demos))
	if err != nil {
		return nil, err
	}
	demoAtts, err := s.attachmentsByOwners(ctx, "whitebox_demo", caseIDs(demos))
	if err != nil {
		return nil, err
	}
	demoLinks, err := s.roundsLinksBatch(ctx, "whitebox_demo", caseIDs(demos))
	if err != nil {
		return nil, err
	}
	for _, c := range demos {
		d.Demos = append(d.Demos, demoExportRow(c, demoRounds[c.ID], attCountText(demoAtts[c.ID]), demoLinks[c.ID]))
	}
	d.DemoImages = rowImagesFrom(demoAtts, caseIDs(demos))
	// 3) 黑盒用例：21 列契约 + 用例信息/平台确认列（与独立导出同列集）
	if d.Blackbox, d.BlackboxImages, err = s.ExportBlackboxRows(ctx, ExportFilter{BatchID: batchID}); err != nil {
		return nil, err
	}
	// 4) 灰盒用例
	grays, err := s.queryCases(ctx, string(CaseGraybox), `t.batch_id=?`, false, false, batchID)
	if err != nil {
		return nil, err
	}
	grayRounds, err := s.roundsTextBatch(ctx, "graybox_case", caseIDs(grays))
	if err != nil {
		return nil, err
	}
	grayAtts, err := s.attachmentsByOwners(ctx, "graybox_case", caseIDs(grays))
	if err != nil {
		return nil, err
	}
	grayLinks, err := s.roundsLinksBatch(ctx, "graybox_case", caseIDs(grays))
	if err != nil {
		return nil, err
	}
	for _, c := range grays {
		d.Graybox = append(d.Graybox, grayboxExportRow(c, grayRounds[c.ID], attCountText(grayAtts[c.ID]), grayLinks[c.ID]))
	}
	d.GrayboxImages = rowImagesFrom(grayAtts, caseIDs(grays))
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
// 前补「库名 / 扫描批次 / 归属方」三列上下文（独立导出可跨库跨批次跨归属方）。
func (s *Store) ExportCaseRows(ctx context.Context, typ CaseType, filter ExportFilter) ([][]string, RowImages, error) {
	if typ != CaseDemo && typ != CaseGraybox {
		return nil, nil, fmt.Errorf("ExportCaseRows 仅支持 demo/graybox，收到 %q", typ)
	}
	scope, args := filter.caseScopeCond()
	// 批次上下文：batchID → [库名, 分支, 归属方]
	ctxRows, err := s.DB.QueryContext(ctx, `
		SELECT b.id, l.name, b.branch_name, COALESCE(v.name,'平台方') FROM scan_batches b
		JOIN libraries l ON l.id=b.library_id
		LEFT JOIN vendors v ON v.id=l.vendor_id
		WHERE b.deleted_at IS NULL AND l.deleted_at IS NULL`+scope, args...)
	if err != nil {
		return nil, nil, err
	}
	batchCtx := map[string][3]string{}
	for ctxRows.Next() {
		var id, name, branch, vendor string
		if err := ctxRows.Scan(&id, &name, &branch, &vendor); err != nil {
			ctxRows.Close()
			return nil, nil, err
		}
		batchCtx[id] = [3]string{name, branch, vendor}
	}
	ctxRows.Close()
	if err := ctxRows.Err(); err != nil {
		return nil, nil, err
	}
	cases, err := s.queryCases(ctx, string(typ),
		`t.batch_id IN (SELECT b.id FROM scan_batches b JOIN libraries l ON l.id=b.library_id
			WHERE b.deleted_at IS NULL AND l.deleted_at IS NULL`+scope+`)`, false, false, args...)
	if err != nil {
		return nil, nil, err
	}
	ownerType := "whitebox_demo"
	if typ == CaseGraybox {
		ownerType = "graybox_case"
	}
	rounds, err := s.roundsTextBatch(ctx, ownerType, caseIDs(cases))
	if err != nil {
		return nil, nil, err
	}
	atts, err := s.attachmentsByOwners(ctx, ownerType, caseIDs(cases))
	if err != nil {
		return nil, nil, err
	}
	links, err := s.roundsLinksBatch(ctx, ownerType, caseIDs(cases))
	if err != nil {
		return nil, nil, err
	}
	out := [][]string{}
	for _, c := range cases {
		bc := batchCtx[c.BatchID]
		var row []string
		if typ == CaseDemo {
			row = demoExportRow(c, rounds[c.ID], attCountText(atts[c.ID]), links[c.ID])
		} else {
			row = grayboxExportRow(c, rounds[c.ID], attCountText(atts[c.ID]), links[c.ID])
		}
		out = append(out, append([]string{bc[0], bc[1], bc[2]}, row...))
	}
	return out, rowImagesFrom(atts, caseIDs(cases)), nil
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

// exportConfirmedRows 确认问题 sheet 行（15 列）：编号/标题/开发判定问题类型/问题等级/根因分析/修复方案(开发)
// → 开发确认人/开发确认时间 → 关联用例数/修复轮次/修复组/PR 状态/综合状态（与列表页同一状态机派生）。
func (s *Store) exportConfirmedRows(ctx context.Context, batchID string) ([][]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id, f.finding_key, f.title,
		       COALESCE(NULLIF(f.dev_problem_type,''), f.problem_type, ''),
		       COALESCE(f.dev_severity,''), COALESCE(f.dev_root_cause,''), COALESCE(f.dev_fix_plan,''),
		       COALESCE(f.dev_confirmed_by,''), COALESCE(f.dev_confirmed_at,0)
		FROM whitebox_findings f
		WHERE f.batch_id=? AND f.deleted_at IS NULL AND f.dev_verdict='是问题'
		ORDER BY f.finding_key`, batchID)
	if err != nil {
		return nil, err
	}
	type row struct{ id, key, title, ptype, sev, rc, fp, by string; at int64 }
	list := []row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.key, &r.title, &r.ptype, &r.sev, &r.rc, &r.fp, &r.by, &r.at); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].id
	}
	chains, err := s.loadChainsBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	rounds, err := s.roundsTextBatch(ctx, "whitebox_finding", ids)
	if err != nil {
		return nil, err
	}
	links, err := s.roundsLinksBatch(ctx, "whitebox_finding", ids)
	if err != nil {
		return nil, err
	}
	// 关联用例数 / 关联修复组 / 最新关联 PR 全部批量预取（去逐行 3 条 N+1 查询）
	linkCnts, err := s.caseLinkCountsBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	groupPairs, err := s.groupsOfFindingsBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	prs, err := s.latestPRBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := [][]string{}
	for _, r := range list {
		// 关联修复组（标题+状态；组级 + commit 级 dev 关联，口径同 loadFindingChain）
		groups := []string{}
		for _, gp := range groupPairs[r.id] {
			groups = append(groups, gp[0]+"（"+gp[1]+"）")
		}
		// 最新关联 PR 状态（无 PR 留空）
		prStatus := ""
		if pr, ok := prs[r.id]; ok {
			prStatus = pr[1]
		}
		ptype := mapProblemType(r.ptype)
		if ptype == "" {
			ptype = r.ptype // dev_problem_type 自由文本时原样
		}
		chain := chains[r.id]
		if chain == nil {
			chain = &findingChain{}
		}
		derived := deriveFindingStatus("是问题", chain.GroupStatuses, chain.VerifyTotal, chain.VerifyPass,
			chain.LatestPRStatus, chain.LatestUpstreamRes, chain.LatestRound)
		out = append(out, []string{
			r.key, r.title, ptype, r.sev, r.rc, r.fp,
			r.by, fmtT(r.at),
			strconv.Itoa(linkCnts[r.id]), rounds[r.id], links[r.id][0], links[r.id][1], strings.Join(groups, "\n"), prStatus,
			derived,
		})
	}
	return out, nil
}

// vendorDisp 归属方显示：空 = 平台方（与页面 vendorTag 同口径）。
func vendorDisp(name string) string {
	if name == "" {
		return "平台方"
	}
	return name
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
	num3 := func(a, b, c int) string { return fmt.Sprintf("%d/%d/%d", a, b, c) }
	// caseTriple 与工作台一致的两行三段：测=不通过/已测/总；开=库问题/已确认/总
	caseTriple := func(fail, tested, total, libIssue, deved int) string {
		return fmt.Sprintf("测 %d/%d/%d\n开 %d/%d/%d", fail, tested, total, libIssue, deved, total)
	}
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
			l.Name, strings.ToUpper(l.ProjectType), l.PrivateRepoURL,
			vendorDisp(l.VendorName), l.Tags,
			l.DevOwner, l.TestOwner, l.Reviewer,
			strings.Join(branches, "\n"), strings.Join(pushers, "、"),
			num3(p.FindingsValid, p.FindingsConfirmed, p.FindingsTotal),
			caseTriple(p.DemoTestFail, p.DemoTested, p.DemoTotal, p.DemoLibIssue, p.DemoDeved),
			caseTriple(p.BbTestFail, p.BbTested, p.BbTotal, p.BbLibIssue, p.BbDeved),
			caseTriple(p.GbTestFail, p.GbTested, p.GbTotal, p.GbLibIssue, p.GbDeved),
			strconv.Itoa(p.PendingGroups),
			strconv.Itoa(p.PROpen), strconv.Itoa(p.PRMerged), strconv.Itoa(p.PRClosed),
		})
	}
	return out, nil
}
