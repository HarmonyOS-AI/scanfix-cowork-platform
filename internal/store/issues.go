// 问题详情聚合 + 综合状态派生（设计 6.2：判定按序短路，查询期计算不落列）。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
)

// 综合状态派生（事件表优先序：回退 > 原库通过 > 已合入 > PR提交 > 验证通过 > 修复完成 > 修复中）。
//
// 终版单一口径（2026-09-24 拍板）：有效 = dev_verdict=='是问题'，非问题关闭 = dev=='非问题'。
// 白盒问题仅开发单侧确认；用例转出问题经转出表单写 dev 判定（开发转出默认「是问题」直接流入）。
// 输入：开发判定 + 关联修复组状态集 + 验证集统计 + 最新关联 PR + 最新修复轮次状态。
// 修复轮次反哺（2026-10-13 拍板）：最新轮 修复成功→待修复/修复中 抬为「修复完成」；
// 修复失败→待修复/修复完成/验证通过 压回「修复中」（PR 及以后阶段不动）。
func deriveFindingStatus(devVerdict string, groupStatuses []string,
	verifyTotal, verifyPass int, latestPRStatus, latestUpstream, latestRound string) string {
	if devVerdict != "是问题" {
		if devVerdict == "非问题" {
			return "非问题关闭"
		}
		return "待确认"
	}
	st := ""
	if len(groupStatuses) == 0 {
		st = "待修复"
	} else if latestUpstream == "不通过" {
		// 回退：原库测试不通过 → 修复中（PR 侧不再设「被拒」状态；真被拒由开发在修复组手动「重开」）
		st = "修复中"
	} else if latestUpstream == "通过" && latestPRStatus == "已合入" {
		st = "原库测试通过"
	} else if latestPRStatus == "已合入" {
		st = "已合入"
	} else if latestPRStatus != "" {
		st = "PR已提交"
	} else if verifyTotal > 0 && verifyPass == verifyTotal {
		st = "验证通过"
	} else {
		allDone := true
		for _, s := range groupStatuses {
			if s != "修复完成" {
				allDone = false
				break
			}
		}
		if allDone {
			st = "修复完成"
		} else {
			st = "修复中"
		}
	}
	switch latestRound {
	case "修复成功":
		if st == "待修复" || st == "修复中" {
			st = "修复完成"
		}
	case "修复失败":
		if st == "待修复" || st == "修复完成" || st == "验证通过" {
			st = "修复中"
		}
	}
	return st
}

// findingChain 一个问题的修复链路数据（派生状态 + 详情页共用）。
type findingChain struct {
	GroupStatuses     []string
	VerifyTotal       int
	VerifyPass        int
	LatestPRStatus    string
	LatestUpstreamRes string
	LatestRound       string // 最新修复轮次状态（""=无轮次）
}

func (s *Store) loadFindingChain(ctx context.Context, findingID, findingKey string) (*findingChain, error) {
	c := &findingChain{GroupStatuses: []string{}}
	// 关联修复组状态（组级 link + commit 级 link 经 commit 归属组）
	// 只认 source='dev' 的关联：AI 预审预选（source='ai'）仅是下拉预选值，不推进状态机（设计 8.2）
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT g.status FROM fix_groups g WHERE g.deleted_at IS NULL AND g.id IN (
			SELECT l.owner_id FROM fix_links l WHERE l.owner_type='group' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev'
			UNION
			SELECT c.fix_group_id FROM fix_links l JOIN fix_commits c ON c.id=l.owner_id
			WHERE l.owner_type='commit' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev' AND c.deleted_at IS NULL
		)`, findingID, findingID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var st string
		if err := rows.Scan(&st); err != nil {
			rows.Close()
			return nil, err
		}
		c.GroupStatuses = append(c.GroupStatuses, st)
	}
	rows.Close()
	// 验证测试集：related 含本问题 key 的条目（同库范围），≥1 且全通过 → 验证通过
	if findingKey != "" {
		// related 是 JSON 数组，用 json_each 精确匹配（LIKE 子串会误中 id 前缀，如 P01-01 中 P01-011）
		if err := s.DB.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(CASE WHEN tc.test_result='通过' THEN 1 ELSE 0 END),0)
			FROM test_suite_cases tc
			JOIN test_suites ts ON ts.id=tc.suite_id AND ts.deleted_at IS NULL
			JOIN scan_batches b ON b.id=ts.batch_id AND b.deleted_at IS NULL
			JOIN whitebox_findings f ON f.id=?
			JOIN scan_batches fb ON fb.id=f.batch_id AND fb.library_id=b.library_id
			WHERE tc.deleted_at IS NULL AND EXISTS(SELECT 1 FROM json_each(tc.related) je WHERE je.value=?)`,
			findingID, findingKey).Scan(&c.VerifyTotal, &c.VerifyPass); err != nil {
			return nil, err
		}
	}
	// 最新关联 PR（经关联修复组）
	_ = s.DB.QueryRowContext(ctx, `
		SELECT COALESCE(p.status,''), COALESCE(p.upstream_test_result,'')
		FROM upstream_prs p WHERE p.deleted_at IS NULL AND p.fix_group_id IN (
			SELECT l.owner_id FROM fix_links l WHERE l.owner_type='group' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev'
		) ORDER BY p.created_at DESC LIMIT 1`, findingID).
		Scan(&c.LatestPRStatus, &c.LatestUpstreamRes)
	// 最新修复轮次状态（反哺综合状态）
	c.LatestRound, _ = s.LatestRoundStatus(ctx, "whitebox_finding", findingID)
	return c, nil
}

// loadChainsBatch 批量加载多条问题的修复链路（消灭逐条 N+1 小查询）。
// findingIDs 为空时加载全部未删问题（漏斗场景）。
func (s *Store) loadChainsBatch(ctx context.Context, findingIDs []string) (map[string]*findingChain, error) {
	out := map[string]*findingChain{}
	// 1) 组级 + commit 级 dev 关联 → 每组状态
	linkFilter := ""
	args := []any{}
	if len(findingIDs) > 0 {
		linkFilter = ` AND l.target_id IN (SELECT value FROM json_each(?))`
		// UNION 两段各出现一次占位符，参数要补两份
		args = append(args, toJSON(findingIDs), toJSON(findingIDs))
	}
	grows, err := s.DB.QueryContext(ctx, `
		SELECT l.target_id, g.id, g.status FROM fix_links l
		JOIN fix_groups g ON g.id=l.owner_id AND g.deleted_at IS NULL
		WHERE l.target_type='whitebox_finding' AND l.source='dev'`+linkFilter+`
		UNION ALL
		SELECT l.target_id, c.fix_group_id, g.status FROM fix_links l
		JOIN fix_commits c ON c.id=l.owner_id AND c.deleted_at IS NULL
		JOIN fix_groups g ON g.id=c.fix_group_id AND g.deleted_at IS NULL
		WHERE l.owner_type='commit' AND l.target_type='whitebox_finding' AND l.source='dev'`+linkFilter, args...)
	if err != nil {
		return nil, err
	}
	groupsByFinding := map[string][]string{}
	groupStatus := map[string]string{}
	for grows.Next() {
		var fid, gid, st string
		if err := grows.Scan(&fid, &gid, &st); err != nil {
			grows.Close()
			return nil, err
		}
		if _, ok := groupsByFinding[fid]; !ok {
			groupsByFinding[fid] = []string{}
		}
		// 去重
		dup := false
		for _, e := range groupsByFinding[fid] {
			if e == gid {
				dup = true
				break
			}
		}
		if !dup {
			groupsByFinding[fid] = append(groupsByFinding[fid], gid)
		}
		groupStatus[gid] = st
	}
	grows.Close()
	// 2) 验证测试集：只从极小的 test_suite_cases 侧展开 json_each(related)，再按 (库, finding_key) 在 Go 映射到问题。
	// 旧写法从全量 findings JOIN 同库所有批次再连 json_each，产生「问题数×批次数」中间集（全量实测 500ms+）。
	browsV, err := s.DB.QueryContext(ctx, `SELECT id, library_id FROM scan_batches WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	bLibV := map[string]string{}
	for browsV.Next() {
		var bid, lid string
		if err := browsV.Scan(&bid, &lid); err != nil {
			browsV.Close()
			return nil, err
		}
		bLibV[bid] = lid
	}
	browsV.Close()

	fidSQL := `SELECT f.id, f.batch_id, f.finding_key FROM whitebox_findings f`
	fidArgs := []any{}
	if len(findingIDs) > 0 {
		fidSQL += ` WHERE f.deleted_at IS NULL AND f.id IN (SELECT value FROM json_each(?))`
		fidArgs = append(fidArgs, toJSON(findingIDs))
	} else {
		fidSQL += ` INDEXED BY idx_wf_stats_cov WHERE f.deleted_at IS NULL`
	}
	fidRows, err := s.DB.QueryContext(ctx, fidSQL, fidArgs...)
	if err != nil {
		return nil, err
	}
	byLibKey := map[string][]string{}
	for fidRows.Next() {
		var fid, bid, fkey string
		if err := fidRows.Scan(&fid, &bid, &fkey); err != nil {
			fidRows.Close()
			return nil, err
		}
		if lid, ok := bLibV[bid]; ok {
			byLibKey[lid+"\x00"+fkey] = append(byLibKey[lid+"\x00"+fkey], fid)
		}
	}
	fidRows.Close()

	vrows, err := s.DB.QueryContext(ctx, `
		SELECT b.library_id, je.value, COALESCE(tc.test_result,'')
		FROM test_suite_cases tc
		JOIN test_suites ts ON ts.id=tc.suite_id AND ts.deleted_at IS NULL
		JOIN scan_batches b ON b.id=ts.batch_id AND b.deleted_at IS NULL
		JOIN json_each(tc.related) je
		WHERE tc.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	verifyByFinding := map[string][2]int{}
	for vrows.Next() {
		var lid, key, tr string
		if err := vrows.Scan(&lid, &key, &tr); err != nil {
			vrows.Close()
			return nil, err
		}
		for _, fid := range byLibKey[lid+"\x00"+key] {
			v := verifyByFinding[fid]
			v[0]++
			if tr == "通过" {
				v[1]++
			}
			verifyByFinding[fid] = v
		}
	}
	vrows.Close()
	// 3) 最新 PR（经 dev 组关联）：拉 PR 全表小数据在 Go 里算
	prrows, err := s.DB.QueryContext(ctx, `
		SELECT p.fix_group_id, p.status, COALESCE(p.upstream_test_result,''), p.created_at
		FROM upstream_prs p WHERE p.deleted_at IS NULL AND p.fix_group_id IS NOT NULL
		ORDER BY p.created_at DESC`)
	if err != nil {
		return nil, err
	}
	// 预建「组 → 最新 PR」索引（SQL 已按 created_at DESC 排序，每组只记首个出现的行），
	// 避免后续按问题逐个遍历全部 PR 的 O(问题数 × PR数) 嵌套循环（生产 1.6万×3千 曾单次吃 1.5s CPU）。
	type prRow struct {
		st, up string
		pos    int // 在原 PR 列表中的顺序位次（位次最小即最新），用于多组问题精确对齐原「首个命中」语义
	}
	prByGroup := map[string]prRow{}
	pos := 0
	for prrows.Next() {
		var gid, st, up string
		var cat int64
		if err := prrows.Scan(&gid, &st, &up, &cat); err != nil {
			prrows.Close()
			return nil, err
		}
		if _, ok := prByGroup[gid]; !ok {
			prByGroup[gid] = prRow{st: st, up: up, pos: pos}
		}
		pos++
	}
	prrows.Close()
	// 组装
	allIDs := findingIDs
	if len(allIDs) == 0 {
		// 漏斗场景：全部未删问题
		rows, err := s.DB.QueryContext(ctx, `SELECT id FROM whitebox_findings WHERE deleted_at IS NULL`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			allIDs = append(allIDs, id)
		}
		rows.Close()
	}
	// 4) 最新修复轮次状态（反哺综合状态）
	rounds, err := s.latestRoundStatusBatch(ctx, findingIDs) // nil=不过滤，避免漏斗全量场景把上万 ID 拼进 json_each
	if err != nil {
		return nil, err
	}
	for _, fid := range allIDs {
		c := &findingChain{GroupStatuses: []string{}}
		bestPos := -1
		var bestPR prRow
		for _, gid := range groupsByFinding[fid] {
			c.GroupStatuses = append(c.GroupStatuses, groupStatus[gid])
			if pr, ok := prByGroup[gid]; ok && (bestPos < 0 || pr.pos < bestPos) {
				bestPos = pr.pos
				bestPR = pr
			}
		}
		if v, ok := verifyByFinding[fid]; ok {
			c.VerifyTotal, c.VerifyPass = v[0], v[1]
		}
		if bestPos >= 0 {
			c.LatestPRStatus, c.LatestUpstreamRes = bestPR.st, bestPR.up
		}
		c.LatestRound = rounds[fid]
		out[fid] = c
	}
	return out, nil
}

// IssueDetail 问题详情页聚合（四 tab 数据一次给齐）。
type IssueDetail struct {
	Finding
	Raw         string `json:"raw"`
	NeedsReview bool   `json:"needs_review"`
	// 修复与验证链
	FixGroups  []FixGroup      `json:"fix_groups"`
	Demos      []Case          `json:"demos"`
	Cases      []Case          `json:"cases"`       // 关联的黑盒/灰盒用例
	SuiteCases []TestSuiteCase `json:"suite_cases"` // related 含本问题 key 的验证用例
	PRs        []UpstreamPR    `json:"prs"`
	Timeline   []TimelineEvent `json:"timeline"`
	// case_found 转出问题的来源用例（反查 case_issue_links role=source）
	SourceCaseType string `json:"source_case_type"` // demo/blackbox/graybox
	SourceCaseID   string `json:"source_case_id"`
	SourceCaseKey  string `json:"source_case_key"`
	SourceCaseBy   string `json:"source_case_by"` // 转出操作人（link created_by）
	SourceCaseAt   int64  `json:"source_case_at"`
	// 开发确认补充字段（对齐姊妹工程问题表单）
	DevRootCause string `json:"dev_root_cause"`
	DevRefLinks  string `json:"dev_ref_links"`
	// 开发确认分析字段（2026-09-23 新增）
	DevPtypeAnalysis    string `json:"dev_ptype_analysis"`
	DevImpactAnalysis   string `json:"dev_impact_analysis"`
	DevPriorityAnalysis string `json:"dev_priority_analysis"`
	DevFixPlan          string `json:"dev_fix_plan"`
	// 归属上下文：库类型（库名/分支/框架版本复用内嵌 Finding 的字段）
	ProjectType string `json:"project_type"` // rn/flutter/sdk
}

// TimelineEvent 时间线事件。
type TimelineEvent struct {
	At   int64  `json:"at"`
	Text string `json:"text"`
	Kind string `json:"kind"` // scan|confirm|fix|verify|pr
}

// GetIssue 问题详情（不存在返回 nil, nil）。
func (s *Store) GetIssue(ctx context.Context, id string) (*IssueDetail, error) {
	var d IssueDetail
	err := s.DB.QueryRowContext(ctx, `
		SELECT f.id,f.batch_id,b.library_id,f.finding_key,f.title,COALESCE(f.problem_type,''),COALESCE(f.checklist_category,''),
		       COALESCE(f.file,''),COALESCE(f.line,0),COALESCE(f.symbol,''),
		       COALESCE(f.dev_verdict,'待确认'),COALESCE(f.dev_problem_type,''),COALESCE(f.dev_severity,''),
		       COALESCE(f.dev_note,''),COALESCE(f.dev_confirmed_by,''),COALESCE(f.dev_confirmed_at,0),
		       COALESCE(f.test_verdict,'待确认'),COALESCE(f.test_note,''),COALESCE(f.test_confirmed_by,''),COALESCE(f.test_confirmed_at,0),
		       COALESCE(f.raw,''),COALESCE(f.needs_review,0),
		       COALESCE(f.description,''),COALESCE(f.dev_root_cause,''),COALESCE(f.dev_ref_links,''),
		       COALESCE(f.dev_ptype_analysis,''),COALESCE(f.dev_impact_analysis,''),COALESCE(f.dev_priority_analysis,''),COALESCE(f.dev_fix_plan,''),
		       COALESCE(l.name,''),COALESCE(l.project_type,''),COALESCE(b.branch_name,''),COALESCE(b.framework_version,''),
		       COALESCE(l.vendor_id,'')
		FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id
		JOIN libraries l ON l.id=b.library_id
		WHERE f.id=? AND f.deleted_at IS NULL`, id).
		Scan(&d.ID, &d.BatchID, &d.Finding.LibraryID, &d.FindingKey, &d.Title, &d.ProblemType, &d.ChecklistCategory,
			&d.File, &d.Line, &d.Symbol,
			&d.DevVerdict, &d.DevProblemType, &d.DevSeverity, &d.DevNote, &d.DevConfirmedBy, &d.DevConfirmedAt,
			&d.TestVerdict, &d.TestNote, &d.TestConfirmedBy, &d.TestConfirmedAt,
			&d.Raw, &d.NeedsReview, &d.Description, &d.DevRootCause, &d.DevRefLinks,
			&d.DevPtypeAnalysis, &d.DevImpactAnalysis, &d.DevPriorityAnalysis, &d.DevFixPlan,
			&d.Finding.LibraryName, &d.ProjectType, &d.Finding.BranchName, &d.Finding.FrameworkVersion,
			&d.VendorID)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// case_found 问题反查来源用例（case_issue_links role=source，替代原三表 derived_finding_id 扫描）
	if d.ProblemType == "case_found" {
		var typ, cid, lby string
		var lat int64
		err := s.DB.QueryRowContext(ctx,
			`SELECT case_type, case_id, COALESCE(created_by,''), created_at
			FROM case_issue_links WHERE finding_id=? AND role='source' LIMIT 1`, d.ID).Scan(&typ, &cid, &lby, &lat)
		if err == nil {
			tbl, terr := caseTable(typ)
			if terr != nil {
				return nil, terr
			}
			var ckey string
			if err := s.DB.QueryRowContext(ctx,
				`SELECT case_key FROM `+tbl+` WHERE id=? AND deleted_at IS NULL`, cid).Scan(&ckey); err != nil && err != sql.ErrNoRows {
				return nil, err
			}
			d.SourceCaseType, d.SourceCaseID, d.SourceCaseKey = typ, cid, ckey
			d.SourceCaseBy, d.SourceCaseAt = lby, lat
		} else if err != sql.ErrNoRows {
			return nil, err
		}
	}

	chain, err := s.loadFindingChain(ctx, d.ID, d.FindingKey)
	if err != nil {
		return nil, err
	}
	d.DerivedStatus = deriveFindingStatus(d.DevVerdict,
		chain.GroupStatuses, chain.VerifyTotal, chain.VerifyPass, chain.LatestPRStatus, chain.LatestUpstreamRes, chain.LatestRound)

	// 关联修复组（组级 + commit 级）
	grows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT g.id FROM fix_groups g WHERE g.deleted_at IS NULL AND g.id IN (
			SELECT l.owner_id FROM fix_links l WHERE l.owner_type='group' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev'
			UNION
			SELECT c.fix_group_id FROM fix_links l JOIN fix_commits c ON c.id=l.owner_id
			WHERE l.owner_type='commit' AND l.target_type='whitebox_finding' AND l.target_id=? AND l.source='dev' AND c.deleted_at IS NULL
		)`, d.ID, d.ID)
	if err != nil {
		return nil, err
	}
	groupIDs := []string{}
	for grows.Next() {
		var gid string
		if err := grows.Scan(&gid); err != nil {
			grows.Close()
			return nil, err
		}
		groupIDs = append(groupIDs, gid)
	}
	grows.Close()
	d.FixGroups = []FixGroup{}
	for _, gid := range groupIDs {
		g, err := s.GetFixGroup(ctx, gid)
		if err != nil {
			return nil, err
		}
		if g != nil {
			d.FixGroups = append(d.FixGroups, *g)
		}
	}

	// 验证链：demo（产物 finding_id 或 links）、黑盒/灰盒（links）；含已删条目（标「已下架」，不静默隐藏）
	// withRaw=true：详情页左栏复用用例详情渲染（demoBodyHTML/blackboxBodyHTML/grayboxBodyHTML 都吃 raw）
	d.Demos, err = s.queryCases(ctx, "demo",
		`t.finding_id=? OR t.id IN (SELECT case_id FROM case_issue_links WHERE case_type='demo' AND finding_id=?)`, true, true, d.ID, d.ID)
	if err != nil {
		return nil, err
	}
	d.Cases = []Case{}
	for _, typ := range []string{"blackbox", "graybox"} {
		cs, err := s.queryCases(ctx, typ,
			`t.id IN (SELECT case_id FROM case_issue_links WHERE case_type='`+typ+`' AND finding_id=?)`, true, true, d.ID)
		if err != nil {
			return nil, err
		}
		d.Cases = append(d.Cases, cs...)
	}

	// 验证测试集用例（related 含 key）
	d.SuiteCases = []TestSuiteCase{}
	if d.FindingKey != "" {
		scrows, err := s.DB.QueryContext(ctx, `
			SELECT tc.id,tc.suite_id,tc.case_key,COALESCE(tc.title,''),COALESCE(tc.related,'[]'),'',
			       COALESCE(tc.dev_result,'待测试'),COALESCE(tc.dev_note,''),COALESCE(tc.dev_by,''),COALESCE(tc.dev_at,0),
			       COALESCE(tc.test_result,'待测试'),COALESCE(tc.test_note,''),COALESCE(tc.test_by,''),COALESCE(tc.test_at,0)
			FROM test_suite_cases tc
			JOIN test_suites ts ON ts.id=tc.suite_id AND ts.deleted_at IS NULL
			JOIN scan_batches b ON b.id=ts.batch_id AND b.deleted_at IS NULL
			JOIN scan_batches fb ON fb.id=? AND fb.library_id=b.library_id
			WHERE tc.deleted_at IS NULL AND EXISTS(SELECT 1 FROM json_each(tc.related) je WHERE je.value=?)`, d.BatchID, d.FindingKey)
		if err != nil {
			return nil, err
		}
		for scrows.Next() {
			var c TestSuiteCase
			if err := scrows.Scan(&c.ID, &c.SuiteID, &c.CaseKey, &c.Title, &c.Related, &c.Raw,
				&c.DevResult, &c.DevNote, &c.DevBy, &c.DevAt,
				&c.TestResult, &c.TestNote, &c.TestBy, &c.TestAt); err != nil {
				scrows.Close()
				return nil, err
			}
			d.SuiteCases = append(d.SuiteCases, c)
		}
		scrows.Close()
	}

	// 关联 PR
	d.PRs = []UpstreamPR{}
	if len(groupIDs) > 0 {
		prows, err := s.DB.QueryContext(ctx, `
			SELECT DISTINCT p.id FROM upstream_prs p
			WHERE p.deleted_at IS NULL AND p.fix_group_id IN (SELECT value FROM json_each(?))`, toJSON(groupIDs))
		if err != nil {
			return nil, err
		}
		prIDs := []string{}
		for prows.Next() {
			var pid string
			if err := prows.Scan(&pid); err != nil {
				prows.Close()
				return nil, err
			}
			prIDs = append(prIDs, pid)
		}
		prows.Close()
		for _, pid := range prIDs {
			p, err := s.GetPR(ctx, pid)
			if err != nil {
				return nil, err
			}
			if p != nil {
				d.PRs = append(d.PRs, *p)
			}
		}
	}

	d.Timeline = s.buildTimeline(&d)
	return &d, nil
}

// buildTimeline 汇总全事件竖轴（扫描发现→双列确认→修复 commit→组确认→验证→PR）。
func (s *Store) buildTimeline(d *IssueDetail) []TimelineEvent {
	tl := []TimelineEvent{}
	add := func(at int64, text, kind string) {
		if at > 0 {
			tl = append(tl, TimelineEvent{At: at, Text: text, Kind: kind})
		}
	}
	var created int64
	_ = s.DB.QueryRowContext(context.Background(),
		`SELECT created_at FROM whitebox_findings WHERE id=?`, d.ID).Scan(&created)
	if d.ProblemType == "case_found" {
		src := "用例 " + d.SourceCaseKey + " 测试不通过转出问题"
		if d.SourceCaseBy != "" {
			src += "（" + d.SourceCaseBy + "）"
		}
		add(created, src, "scan")
	} else {
		add(created, "白盒扫描发现（"+mapProblemType(d.ProblemType)+"）", "scan")
	}
	// 关联事件入时间线（对称 M:N 后一条问题可被多条用例关联；source 转出事件已由上面覆盖）
	for _, grp := range [][]Case{d.Demos, d.Cases} {
		for _, c := range grp {
			for _, l := range c.LinkedIssues {
				if l.FindingID != d.ID || l.Role != "related" {
					continue
				}
				txt := "用例 " + c.CaseKey + " 关联本问题"
				if l.CreatedBy != "" {
					txt += "（" + l.CreatedBy + "）"
				}
				add(l.CreatedAt, txt, "confirm")
			}
		}
	}
	if d.DevConfirmedAt > 0 {
		add(d.DevConfirmedAt, "开发确认："+d.DevVerdict+"（"+d.DevConfirmedBy+"）", "confirm")
	}
	if d.TestConfirmedAt > 0 {
		add(d.TestConfirmedAt, "测试确认："+d.TestVerdict+"（"+d.TestConfirmedBy+"）", "confirm")
	}
	for _, g := range d.FixGroups {
		for _, cm := range g.Commits {
			add(cm.CommittedAt, "修复 commit "+shortSHA(cm.SHA)+"（"+cm.BranchName+"）→ "+g.Title, "fix")
		}
		if g.DevConfirmedAt > 0 {
			add(g.DevConfirmedAt, "修复组确认："+g.Status+"（"+g.DevConfirmedBy+"）", "fix")
		}
	}
	for _, c := range d.SuiteCases {
		if c.TestAt > 0 {
			add(c.TestAt, "验证测试集 "+c.CaseKey+" "+c.TestResult+"（"+c.TestBy+"）", "verify")
		}
	}
	for _, p := range d.PRs {
		add(p.SubmittedAt, "原库 PR 提交："+p.PRURL+"（"+p.Status+"）", "pr")
		if p.UpstreamTestAt > 0 {
			add(p.UpstreamTestAt, "原库测试结果："+p.UpstreamTestResult, "pr")
		}
	}
	// 修复轮次是过程数据（2026-10-21 用户定）：提交与复核都入时间线，不等最终态
	if rounds, err := s.ListRounds(context.Background(), "whitebox_finding", d.ID); err == nil {
		for _, r := range rounds {
			txt := "开发提交第 " + strconv.Itoa(r.RoundNo) + " 轮修复"
			if r.FixType != "" {
				txt += "（" + r.FixType + "）"
			}
			links := []string{}
			if r.IssueURL != "" {
				links = append(links, "issue")
			}
			if r.PRURL != "" {
				links = append(links, "PR")
			}
			if len(links) > 0 {
				txt += "，关联 " + strings.Join(links, "+")
			}
			if r.CreatedBy != "" {
				txt += "（" + r.CreatedBy + "）"
			}
			add(r.CreatedAt, txt, "fix")
			if r.ReviewedAt > 0 {
				rv := "测试复核第 " + strconv.Itoa(r.RoundNo) + " 轮：" + r.Status
				if r.ReviewedBy != "" {
					rv += "（" + r.ReviewedBy + "）"
				}
				add(r.ReviewedAt, rv, "verify")
			}
		}
	}
	sort.Slice(tl, func(i, j int) bool { return tl[i].At < tl[j].At })
	return tl
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func toJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// FindingFilter 全局问题总表筛选条件（枚举类为多值 → IN；与导出共用 findingCond）。
type FindingFilter struct {
	LibraryID   string
	BatchID     string   // 导出按批次限定用
	LibType     string   // 库类型（rn/flutter/sdk）
	Tags        []string // 库标签（逗号分隔列的 LIKE 任一命中）
	Derived     []string // 综合状态（派生值，查询后内存过滤）
	Severity    []string
	Verdict     []string // 开发判定值（终版单一口径：只查 dev_verdict）
	PType       []string // 问题类型（开发判定枚举 dev_problem_type，多值 IN）
	Source      string   // 来源：''=全部 / scan=扫描发现 / case_found=用例转出
	Owner       string   // 负责人（库上 dev_owner/test_owner 任一，模糊）
	Vendor      string   // 归属方：''=全部 / '_ours'=平台方（vendor_id 为空）/ 其余=供应商 ID
	Keyword     string
	ConfirmedBy string // 确认人（开发/测试任一侧，模糊）
	Confirmed   string // 确认口径：''=全部 / yes=确认问题（dev=是问题）/ candidate=候选（其余）
	From        int64  // 更新时间起（Unix 秒，0=不限）
	To          int64  // 更新时间止（Unix 秒，0=不限）
	Sort        string // 排序键（findingSorts 白名单，默认 updated_at）
	Desc        bool   // 默认 true
	Page        int
	PageSize    int
	Scope       LibScope // 可见库集合（权限 G4；口径=可见集 ∩ 请求参数）
}

// findingSorts 总表排序白名单（前后端共用列 key）。
var findingSorts = map[string]string{
	"updated_at":  "f.updated_at",
	"finding_key": "f.finding_key",
	"title":       "f.title",
	"library":     "l.name",
	"severity":    "f.dev_severity",
	"dev_verdict": "f.dev_verdict",
}

// inClause 多值 IN 子句（空切片不加条件）。
func inClause(col string, vals []string, args *[]any) string {
	if len(vals) == 0 {
		return ""
	}
	ph := ""
	for i, v := range vals {
		if i > 0 {
			ph += ","
		}
		ph += "?"
		*args = append(*args, v)
	}
	return ` AND ` + col + ` IN (` + ph + `)`
}

// findingCond 全局总表/导出共用的 SQL 级筛选条件（综合状态为派生值，不在此处）。
// 依赖 FROM 别名：findings f + batches b + libraries l。
func findingCond(f FindingFilter) (string, []any) {
	cond := `f.deleted_at IS NULL AND b.deleted_at IS NULL AND l.deleted_at IS NULL`
	args := []any{}
	cond += f.Scope.SQL("l.id", &args) // 可见集 ∩ 请求参数（权限 G4）
	if f.LibraryID != "" {
		cond += ` AND l.id=?`
		args = append(args, f.LibraryID)
	}
	if f.BatchID != "" {
		cond += ` AND b.id=?`
		args = append(args, f.BatchID)
	}
	if f.LibType != "" {
		cond += ` AND l.project_type=?`
		args = append(args, f.LibType)
	}
	if f.Vendor == "_ours" { // 归属方=平台方（未分配供应商）
		cond += ` AND l.vendor_id IS NULL`
	} else if f.Vendor != "" {
		cond += ` AND l.vendor_id=?`
		args = append(args, f.Vendor)
	}
	if len(f.Tags) > 0 {
		sub := ""
		for i, t := range f.Tags {
			if i > 0 {
				sub += " OR "
			}
			sub += `(',' || COALESCE(l.tags,'') || ',') LIKE ?`
			args = append(args, "%,"+t+",%")
		}
		cond += ` AND (` + sub + `)`
	}
	if len(f.Verdict) > 0 { // 终版单一口径：判定筛选只查开发列
		ph := ""
		for i := range f.Verdict {
			if i > 0 {
				ph += ","
			}
			ph += "?"
		}
		cond += ` AND COALESCE(f.dev_verdict,'待确认') IN (` + ph + `)`
		for _, v := range f.Verdict {
			args = append(args, v)
		}
	}
	// 确认口径（M3）：yes=确认问题；candidate=候选（待确认/非问题/未判）
	if f.Confirmed == "yes" {
		cond += ` AND f.dev_verdict='是问题'`
	} else if f.Confirmed == "candidate" {
		cond += ` AND COALESCE(f.dev_verdict,'')<>'是问题'`
	}
	cond += inClause("f.dev_severity", f.Severity, &args)
	cond += inClause("f.dev_problem_type", f.PType, &args)
	// 来源：scan=扫描发现（白盒产物）/ case_found=用例转出
	if f.Source == "scan" {
		cond += ` AND COALESCE(f.problem_type,'')<>'case_found'`
	} else if f.Source == "case_found" {
		cond += ` AND f.problem_type='case_found'`
	}
	if f.Owner != "" {
		cond += ` AND (l.dev_owner LIKE ? OR l.test_owner LIKE ?)`
		kw := "%" + f.Owner + "%"
		args = append(args, kw, kw)
	}
	if f.Keyword != "" {
		cond += ` AND (f.finding_key LIKE ? OR f.title LIKE ? OR f.file LIKE ?)`
		kw := "%" + f.Keyword + "%"
		args = append(args, kw, kw, kw)
	}
	if f.ConfirmedBy != "" {
		cond += ` AND (f.dev_confirmed_by LIKE ? OR f.test_confirmed_by LIKE ?)`
		kw := "%" + f.ConfirmedBy + "%"
		args = append(args, kw, kw)
	}
	if f.From > 0 {
		cond += ` AND f.updated_at>=?`
		args = append(args, f.From)
	}
	if f.To > 0 {
		cond += ` AND f.updated_at<=?`
		args = append(args, f.To)
	}
	return cond, args
}

// PagedFindings 分页结果。
type PagedFindings struct {
	Total int       `json:"total"`
	Items []Finding `json:"items"`
}

// ListAllFindings 全局问题总表：全库检索 + 筛选 + 排序 + 分页（综合状态派生用批量链）。
// 无综合状态筛选时走 SQL COUNT + LIMIT/OFFSET 下推，只对当页行做链式派生；
// 有综合状态筛选时状态由链式派生得出无法下推，回退全量内存过滤。
func (s *Store) ListAllFindings(ctx context.Context, f FindingFilter) (*PagedFindings, error) {
	cond, args := findingCond(f)
	sortCol, ok := findingSorts[f.Sort]
	if !ok {
		sortCol = "f.updated_at"
	}
	dir := "ASC"
	if f.Desc {
		dir = "DESC"
	}
	if f.PageSize <= 0 {
		f.PageSize = 50
	}
	if f.Page <= 0 {
		f.Page = 1
	}
	fromJoins := `FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id
		JOIN libraries l ON l.id=b.library_id
		WHERE ` + cond
	scanRows := func(rows *sql.Rows) ([]Finding, error) {
		out := []Finding{}
		for rows.Next() {
			var f2 Finding
			if err := rows.Scan(&f2.ID, &f2.BatchID, &f2.LibraryID, &f2.FindingKey, &f2.Title, &f2.ProblemType, &f2.ChecklistCategory,
				&f2.File, &f2.Line, &f2.Symbol, &f2.Description,
				&f2.NeedsReview,
				&f2.DevVerdict, &f2.DevProblemType, &f2.DevSeverity, &f2.DevNote, &f2.DevConfirmedBy, &f2.DevConfirmedAt,
				&f2.TestVerdict, &f2.TestNote, &f2.TestConfirmedBy, &f2.TestConfirmedAt, &f2.LibraryName, &f2.FrameworkVersion, &f2.BranchName,
				&f2.DevOwner, &f2.TestOwner, &f2.UpdatedAt, &f2.VendorID); err != nil {
				return nil, err
			}
			out = append(out, f2)
		}
		return out, rows.Err()
	}
	derive := func(out []Finding) error {
		if len(out) == 0 {
			return nil
		}
		ids := make([]string, len(out))
		for i := range out {
			ids[i] = out[i].ID
		}
		chains, err := s.loadChainsBatch(ctx, ids)
		if err != nil {
			return err
		}
		for i := range out {
			c := chains[out[i].ID]
			if c == nil {
				c = &findingChain{}
			}
			out[i].DerivedStatus = deriveFindingStatus(out[i].DevVerdict,
				c.GroupStatuses, c.VerifyTotal, c.VerifyPass, c.LatestPRStatus, c.LatestUpstreamRes, c.LatestRound)
		}
		return nil
	}
	selectCols := `SELECT f.id,f.batch_id,b.library_id,f.finding_key,f.title,COALESCE(f.problem_type,''),COALESCE(f.checklist_category,''),
	       COALESCE(f.file,''),COALESCE(f.line,0),COALESCE(f.symbol,''),COALESCE(f.description,''),
	       COALESCE(f.needs_review,0),
	       COALESCE(f.dev_verdict,'待确认'),COALESCE(f.dev_problem_type,''),COALESCE(f.dev_severity,''),
	       COALESCE(f.dev_note,''),COALESCE(f.dev_confirmed_by,''),COALESCE(f.dev_confirmed_at,0),
	       COALESCE(f.test_verdict,'待确认'),COALESCE(f.test_note,''),COALESCE(f.test_confirmed_by,''),COALESCE(f.test_confirmed_at,0),
	       COALESCE(l.name,''),COALESCE(b.framework_version,''),COALESCE(b.branch_name,''),
	       COALESCE(l.dev_owner,''),COALESCE(l.test_owner,''),COALESCE(f.updated_at,0),COALESCE(l.vendor_id,'') `
	order := ` ORDER BY ` + sortCol + ` ` + dir + `, f.finding_key`

	// 覆盖索引版 FROM/WHERE（COUNT 与慢路径窄列扫描固定走 idx_wf_stats_cov，不回大表）
	fromCov := "FROM whitebox_findings f INDEXED BY idx_wf_stats_cov\n\t\tJOIN scan_batches b ON b.id=f.batch_id\n\t\tJOIN libraries l ON l.id=b.library_id\n\t\tWHERE " + cond

	if len(f.Derived) == 0 {
		// 快路径：COUNT + 分页下推
		var total int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) `+fromCov, args...).Scan(&total); err != nil {
			return nil, err
		}
		// 两段式分页：内层只按过滤+排序取当页 rowid（排序载荷从 25 列宽行降为单列 rowid），外层再按 rowid 取当页完整行
		innerQ := `SELECT f.rowid ` + fromJoins + order + ` LIMIT ? OFFSET ?`
		pageSQL := selectCols + fromJoins + ` AND f.rowid IN (` + innerQ + `)` + order
		qargs := append(append(append([]any{}, args...), args...), f.PageSize, (f.Page-1)*f.PageSize)
		rows, err := s.DB.QueryContext(ctx, pageSQL, qargs...)
		if err != nil {
			return nil, err
		}
		out, err := scanRows(rows)
		rows.Close()
		if err != nil {
			return nil, err
		}
		if err := derive(out); err != nil {
			return nil, err
		}
		return &PagedFindings{Total: total, Items: out}, nil
	}

	// 慢路径（有综合状态筛选）：窄覆盖索引扫描 ID/判定/复核标记 → 全量派生筛出匹配 ID → 只按当页 ID 取完整行
	srows, err := s.DB.QueryContext(ctx, `SELECT f.id, COALESCE(f.dev_verdict,'待确认'), COALESCE(f.needs_review,0) `+fromCov+order, args...)
	if err != nil {
		return nil, err
	}
	type srow struct {
		id, dev string
		nrev    bool
	}
	cands := []srow{}
	for srows.Next() {
		var sr srow
		var nrev int
		if err := srows.Scan(&sr.id, &sr.dev, &nrev); err != nil {
			srows.Close()
			return nil, err
		}
		sr.nrev = nrev != 0
		cands = append(cands, sr)
	}
	srows.Close()

	chains := map[string]*findingChain{}
	if len(cands) > 0 {
		ids := make([]string, len(cands))
		for i := range cands {
			ids[i] = cands[i].id
		}
		chains, err = s.loadChainsBatch(ctx, ids)
		if err != nil {
			return nil, err
		}
	}
	set := map[string]bool{}
	for _, v := range f.Derived {
		set[v] = true
	}
	filteredIDs := []string{}
	derivedMap := map[string]string{}
	for _, c := range cands {
		ch := chains[c.id]
		if ch == nil {
			ch = &findingChain{}
		}
		st := deriveFindingStatus(c.dev, ch.GroupStatuses, ch.VerifyTotal, ch.VerifyPass, ch.LatestPRStatus, ch.LatestUpstreamRes, ch.LatestRound)
		derivedMap[c.id] = st
		if set[st] || (set["需复核"] && c.nrev) {
			filteredIDs = append(filteredIDs, c.id)
		}
	}
	total := len(filteredIDs)
	start := (f.Page - 1) * f.PageSize
	if start > total {
		start = total
	}
	end := start + f.PageSize
	if end > total {
		end = total
	}
	pageIDs := filteredIDs[start:end]
	out := []Finding{}
	if len(pageIDs) > 0 {
		pageFrom := `FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id JOIN libraries l ON l.id=b.library_id WHERE f.deleted_at IS NULL`
		rows, err := s.DB.QueryContext(ctx, selectCols+pageFrom+` AND f.id IN (SELECT value FROM json_each(?))`+order, toJSON(pageIDs))
		if err != nil {
			return nil, err
		}
		out, err = scanRows(rows)
		rows.Close()
		if err != nil {
			return nil, err
		}
		for i := range out {
			out[i].DerivedStatus = derivedMap[out[i].ID]
		}
	}
	return &PagedFindings{Total: total, Items: out}, nil
}
