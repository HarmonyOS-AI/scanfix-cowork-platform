// 用例三表（whitebox_demos / blackbox_cases / graybox_cases）的统一访问：
// 列表、双角色确认、测试不通过时「转问题/关联问题」。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// CaseType 三类用例的统一类型标识。
type CaseType string

const (
	CaseDemo     CaseType = "demo"
	CaseBlackbox CaseType = "blackbox"
	CaseGraybox  CaseType = "graybox"
)

// caseTable 用例类型 → 表名（白名单，防注入）。
func caseTable(typ string) (string, error) {
	switch CaseType(typ) {
	case CaseDemo:
		return "whitebox_demos", nil
	case CaseBlackbox:
		return "blackbox_cases", nil
	case CaseGraybox:
		return "graybox_cases", nil
	}
	return "", fmt.Errorf("用例类型非法: %q（应为 demo|blackbox|graybox）", typ)
}

// CaseIssueLink 用例↔问题关联（case_issue_links 表，todo/20260924.md M8）。
type CaseIssueLink struct {
	FindingID      string `json:"finding_id"`
	FindingKey     string `json:"finding_key"`
	FindingDeleted bool   `json:"finding_deleted"` // 目标问题已软删（展示标「已下架」）
	Role           string `json:"role"`            // source=转出的问题 / related=关联的既有问题
	CreatedBy      string `json:"created_by"`
	CreatedAt      int64  `json:"created_at"`
}

// Case 三类用例的统一视图（列表/详情共用；不适用字段留空）。
type Case struct {
	ID             string `json:"id"`
	BatchID        string `json:"batch_id"`
	LibraryID      string `json:"library_id"` // 归属库（行级双责任人豁免用，查询期联批次带出）
	CaseKey        string `json:"case_key"`
	Title          string `json:"title"`
	FindingKey     string `json:"finding_key"` // demo 生成时直关联的 Finding key
	FindingID      string `json:"finding_id"`  // demo 直关联的 Finding id（前端跳转用）
	ModuleCode     string `json:"module_code"` // 黑盒 F-01
	ModuleName     string `json:"module_name"`
	ClassCode      string `json:"class_code"` // 灰盒 C01
	ClassName      string `json:"class_name"` // 灰盒归属类名（raw 里的 class_name 提取下发，列表不必带 raw 原文）
	Level          string `json:"level"`      // 黑盒 L0/L1
	CompileStatus  string `json:"compile_status"`
	HapPath        string `json:"hap_path"`
	TestSteps      string `json:"test_steps"` // 黑盒 JSON
	ExpectedResult string `json:"expected_result"`
	// 关联问题列表（case_issue_links JOIN 取 finding_key+role；替代原 related/derived 两列）
	LinkedIssues        []CaseIssueLink `json:"linked_issues"`
	Raw                 string          `json:"raw"`
	DevResult           string          `json:"dev_result"`
	DevNote             string          `json:"dev_note"`
	DevPtype            string          `json:"dev_ptype"`             // 开发确认：问题类型（对齐白盒问题）
	DevSeverity         string          `json:"dev_severity"`          // 开发确认：问题等级
	DevRootCause        string          `json:"dev_root_cause"`        // 开发确认：根因分析
	DevRefLinks         string          `json:"dev_ref_links"`         // 开发确认：相关资料
	DevPtypeAnalysis    string          `json:"dev_ptype_analysis"`    // 开发确认：问题类型分析
	DevImpactAnalysis   string          `json:"dev_impact_analysis"`   // 开发确认：问题影响分析
	DevPriorityAnalysis string          `json:"dev_priority_analysis"` // 开发确认：修复优先级分析
	DevFixPlan          string          `json:"dev_fix_plan"`          // 开发确认：修复方案
	DevConfirmType      string          `json:"dev_confirm_type"`      // 开发确认类型：库问题/用例问题/非问题（空=待确认，M11）
	DevBy               string          `json:"dev_by"`
	DevAt               int64           `json:"dev_at"`
	TestResult          string          `json:"test_result"`
	TestNote            string          `json:"test_note"`
	TestBy              string          `json:"test_by"`
	TestAt              int64           `json:"test_at"`
	DeletedAt           *int64          `json:"deleted_at,omitempty"` // 已软删（关联展示标「已下架」）
	Writable            bool            `json:"writable"`             // 当前身份对本行可写（权限 G4 下发；api 层按 CanWriteLibrary 填）
}

// caseCols 统一基础列（t=用例表；关联问题走 case_issue_links 单独查，不进主查询）。
// 产物原文 raw 不进基础列（单批次数千条×几 KB，列表全量下发太沉）——列表只带 raw 里提取的 class_name，
// 详情/问题详情内嵌用例经 withRaw=true 补带 raw（2026-10-23 列表瘦身）。
// 注意 raw 不一定是 JSON：markdown 表格行/TS 源码兜底通道存的是原文片段（生产实测 42 行非 JSON），
// json_extract 遇非法 JSON 直接报错拖垮整查询，必须 json_valid 守卫（2026-10-26 修复组「malformed JSON」事故）。
const caseCols = `t.id,t.batch_id,t.case_key,COALESCE(t.title,''),COALESCE(CASE WHEN json_valid(t.raw) THEN json_extract(t.raw,'$.class_name') END,''),
	COALESCE(t.dev_result,'待测试'),COALESCE(t.dev_note,''),COALESCE(t.dev_by,''),COALESCE(t.dev_at,0),
	COALESCE(t.test_result,'待测试'),COALESCE(t.test_note,''),COALESCE(t.test_by,''),COALESCE(t.test_at,0),
	COALESCE(t.dev_ptype,''),COALESCE(t.dev_severity,''),COALESCE(t.dev_root_cause,''),COALESCE(t.dev_ref_links,''),
	COALESCE(t.dev_ptype_analysis,''),COALESCE(t.dev_impact_analysis,''),COALESCE(t.dev_priority_analysis,''),COALESCE(t.dev_fix_plan,''),
	COALESCE(t.dev_confirm_type,''),
	(SELECT b.library_id FROM scan_batches b WHERE b.id=t.batch_id)`

// caseQuery 按类型拼查询：基础列 + 可选 raw 原文列 + 9 个类型特定槽位（demo: compile/hap/finding_key/finding_id；
// blackbox: module_code/module_name/level/steps/expected/compile；graybox: class_code）。
func caseQuery(typ, cond string, includeDeleted, withRaw bool) (string, error) {
	if _, err := caseTable(typ); err != nil {
		return "", err
	}
	rawCol := ""
	if withRaw {
		rawCol = `,COALESCE(t.raw,'')`
	}
	slots := ""
	from := ""
	switch CaseType(typ) {
	case CaseDemo:
		slots = `,COALESCE(t.compile_status,''),COALESCE(t.hap_path,''),COALESCE(f.finding_key,''),COALESCE(t.finding_id,''),'','','','',''`
		from = ` FROM whitebox_demos t LEFT JOIN whitebox_findings f ON f.id=t.finding_id`
	case CaseBlackbox:
		slots = `,'','','',COALESCE(t.module_code,''),COALESCE(t.module_name,''),COALESCE(t.level,''),COALESCE(t.test_steps,''),COALESCE(t.expected_result,''),COALESCE(t.demo_compile_status,'')`
		from = ` FROM blackbox_cases t`
	case CaseGraybox:
		slots = `,'','','','','','','','',COALESCE(t.class_code,'')`
		from = ` FROM graybox_cases t`
	}
	return `SELECT ` + caseCols + rawCol + slots + `,t.deleted_at` + from + ` WHERE ` + cond + func() string {
		if includeDeleted {
			return "" // 关联展示允许含已删条目（标「已下架」），不静默隐藏
		}
		return ` AND t.deleted_at IS NULL`
	}() + ` ORDER BY t.case_key,t.id`, nil
}

// queryCases 用例统一查询。withRaw=true 时带产物原文 raw（详情页结构化渲染用）；
// false 只带 class_name 提取列（列表/导出，raw 原文不出库）。
func (s *Store) queryCases(ctx context.Context, typ, cond string, includeDeleted, withRaw bool, args ...any) ([]Case, error) {
	q, err := caseQuery(typ, cond, includeDeleted, withRaw)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Case{}
	for rows.Next() {
		var c Case
		var s1, s2, s3, s4, s5, s6, s7, s8, s9 string
		dest := []any{&c.ID, &c.BatchID, &c.CaseKey, &c.Title, &c.ClassName,
			&c.DevResult, &c.DevNote, &c.DevBy, &c.DevAt,
			&c.TestResult, &c.TestNote, &c.TestBy, &c.TestAt,
			&c.DevPtype, &c.DevSeverity, &c.DevRootCause, &c.DevRefLinks,
			&c.DevPtypeAnalysis, &c.DevImpactAnalysis, &c.DevPriorityAnalysis, &c.DevFixPlan,
			&c.DevConfirmType, &c.LibraryID}
		if withRaw {
			dest = append(dest, &c.Raw)
		}
		dest = append(dest, &s1, &s2, &s3, &s4, &s5, &s6, &s7, &s8, &s9, &c.DeletedAt)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		switch CaseType(typ) {
		case CaseDemo:
			c.CompileStatus, c.HapPath, c.FindingKey, c.FindingID = s1, s2, s3, s4
		case CaseBlackbox:
			c.ModuleCode, c.ModuleName, c.Level, c.TestSteps, c.ExpectedResult, c.CompileStatus = s4, s5, s6, s7, s8, s9
		case CaseGraybox:
			c.ClassCode = s9
		}
		c.LinkedIssues = []CaseIssueLink{}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 关联问题列表一次查齐按 case_id 挂回（列表量小，避免逐条 N+1）
	if len(out) > 0 {
		ids := make([]string, len(out))
		for i := range out {
			ids[i] = out[i].ID
		}
		links, err := s.loadCaseLinks(ctx, typ, ids)
		if err != nil {
			return nil, err
		}
		for i := range out {
			if ls := links[out[i].ID]; ls != nil {
				out[i].LinkedIssues = ls
			}
		}
	}
	return out, nil
}

// loadCaseLinks 批量取一组用例的关联问题（含 finding_key）。
func (s *Store) loadCaseLinks(ctx context.Context, typ string, caseIDs []string) (map[string][]CaseIssueLink, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT cl.case_id, cl.finding_id, COALESCE(f.finding_key,''), COALESCE(f.deleted_at IS NOT NULL,0), cl.role,
		       COALESCE(cl.created_by,''), cl.created_at
		FROM case_issue_links cl LEFT JOIN whitebox_findings f ON f.id=cl.finding_id
		WHERE cl.case_type=? AND cl.case_id IN (SELECT value FROM json_each(?))
		ORDER BY cl.created_at`, typ, toJSON(caseIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]CaseIssueLink{}
	for rows.Next() {
		var caseID string
		var l CaseIssueLink
		var deleted int
		if err := rows.Scan(&caseID, &l.FindingID, &l.FindingKey, &deleted, &l.Role, &l.CreatedBy, &l.CreatedAt); err != nil {
			return nil, err
		}
		l.FindingDeleted = deleted != 0
		out[caseID] = append(out[caseID], l)
	}
	return out, rows.Err()
}

// ListCases 批次内某类用例列表（不带 raw 原文，灰盒归属类走 class_name 提取列）。
func (s *Store) ListCases(ctx context.Context, batchID, typ string) ([]Case, error) {
	return s.queryCases(ctx, typ, `t.batch_id=?`, false, false, batchID)
}

// GetCase 单条用例详情（不存在返回 nil, nil；带 raw 原文供详情页结构化渲染）。
func (s *Store) GetCase(ctx context.Context, typ, id string) (*Case, error) {
	list, err := s.queryCases(ctx, typ, `t.id=?`, false, true, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return &list[0], nil
}

// caseConfirmTypes 用例开发确认类型合法取值（M11；空串=不指定/待确认）。
var caseConfirmTypes = map[string]bool{"库问题": true, "用例问题": true, "非问题": true}

// CaseConfirm 写用例的开发列或测试列（role=dev|test；result ∈ 通过/不通过/待测试）。
// dev 侧可带类型/等级/根因/资料 + 类型分析/影响分析/优先级分析/修复方案 + 确认类型（M11）；
// 撤销（result=待测试）时与白盒一致清空（确认类型一并清空）。
func (s *Store) CaseConfirm(ctx context.Context, typ, id, role, result, note, ptype, severity, rootCause, refLinks, ptypeAnalysis, impactAnalysis, priorityAnalysis, fixPlan, confirmType, by string) (bool, error) {
	table, err := caseTable(typ)
	if err != nil {
		return false, err
	}
	if result != "通过" && result != "不通过" && result != "待测试" {
		return false, fmt.Errorf("result 非法（应为 通过|不通过|待测试）")
	}
	if confirmType != "" && !caseConfirmTypes[confirmType] {
		return false, fmt.Errorf("confirm_type 非法（应为 库问题|用例问题|非问题）")
	}
	var res sql.Result
	switch role {
	case "dev":
		ct := nz(confirmType)
		if result == "待测试" {
			ct = nil // 撤销时清空确认类型
		}
		res, err = s.DB.ExecContext(ctx,
			`UPDATE `+table+` SET dev_result=?,dev_note=?,dev_ptype=?,dev_severity=?,dev_root_cause=?,dev_ref_links=?,
				dev_ptype_analysis=?,dev_impact_analysis=?,dev_priority_analysis=?,dev_fix_plan=?,dev_confirm_type=?,
				dev_by=?,dev_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`,
			result, nz(note), nz(ptype), nz(severity), nz(rootCause), nz(refLinks),
			nz(ptypeAnalysis), nz(impactAnalysis), nz(priorityAnalysis), nz(fixPlan), ct, nz(by), id)
	case "test":
		res, err = s.DB.ExecContext(ctx,
			`UPDATE `+table+` SET test_result=?,test_note=?,test_by=?,test_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`,
			result, nz(note), nz(by), id)
	default:
		return false, fmt.Errorf("role 非法")
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CaseToIssueInput 用例转问题/关联问题的请求字段（M9：转出弹窗当场编辑问题内容，不再先建后改）。
type CaseToIssueInput struct {
	FindingID        string `json:"finding_id"` // 非空=关联既有问题（role=related）；空=转出新问题
	Title            string `json:"title"`
	Description      string `json:"description"`
	Verdict          string `json:"verdict"` // 判定：是问题/非问题/待确认（仅 devOK 生效）
	ProblemType      string `json:"problem_type"`
	Severity         string `json:"severity"`
	RootCause        string `json:"root_cause"`
	RefLinks         string `json:"ref_links"`
	PtypeAnalysis    string `json:"ptype_analysis"`
	ImpactAnalysis   string `json:"impact_analysis"`
	PriorityAnalysis string `json:"priority_analysis"`
	FixPlan          string `json:"fix_plan"`
	ConfirmType      string `json:"confirm_type"` // 用例开发确认类型（库问题/用例问题/非问题；仅 devOK 生效）
}

// CaseToIssue 用例不通过时写 case_issue_links：in.FindingID 非空=关联既有问题（role=related）；
// 为空=转出 problem_type='case_found' 新问题（批次内 P-NNN 独立编号 + role=source link）。
// 对称 M:N（2026-09-28 用户定，迁移 0025）：转出/关联只是来源标记、基数一致——允许一转多、
// source+related 共存；仅防呆「同用例+同问题+同角色不重复」（related 侧校验；source 每次新建问题天然不重复）。
// 判定口径（2026-09-24 终版）：devOK（CanConfirmAsDev）时默认「是问题」（转出即流入确认问题），
// 否则强制「待确认」（进候选等开发确认）；dev_* 问题字段同样仅 devOK 时写入；不再写 test 三列。
func (s *Store) CaseToIssue(ctx context.Context, typ, id string, in CaseToIssueInput, devOK bool, by string) (string, error) {
	table, err := caseTable(typ)
	if err != nil {
		return "", err
	}
	c, err := s.GetCase(ctx, typ, id)
	if err != nil {
		return "", err
	}
	if c == nil {
		return "", sql.ErrNoRows
	}
	if in.Verdict != "" && in.Verdict != "是问题" && in.Verdict != "非问题" && in.Verdict != "待确认" {
		return "", fmt.Errorf("verdict 非法（应为 是问题|非问题|待确认）")
	}
	if in.ConfirmType != "" && !caseConfirmTypes[in.ConfirmType] {
		return "", fmt.Errorf("confirm_type 非法（应为 库问题|用例问题|非问题）")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	// 顺带写用例确认类型（devOK 且传了值；两路径共用）
	setConfirmType := func() error {
		if devOK && in.ConfirmType != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE `+table+` SET dev_confirm_type=? WHERE id=? AND deleted_at IS NULL`, in.ConfirmType, id); err != nil {
				return err
			}
		}
		return nil
	}

	if in.FindingID != "" {
		// 校验同批次存在且未按「非问题」关闭（与前端候选收窄同口径）
		var dv string
		err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(dev_verdict,'') FROM whitebox_findings WHERE id=? AND batch_id=? AND deleted_at IS NULL`,
			in.FindingID, c.BatchID).Scan(&dv)
		if err == sql.ErrNoRows {
			return "", fmt.Errorf("目标问题不存在或不属于本批次")
		}
		if err != nil {
			return "", err
		}
		if dv == "非问题" {
			return "", fmt.Errorf("目标问题已关闭为非问题，不能关联")
		}
		var dup int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM case_issue_links WHERE case_type=? AND case_id=? AND finding_id=? AND role='related'`,
			typ, id, in.FindingID).Scan(&dup); err != nil {
			return "", err
		}
		if dup > 0 {
			return "", fmt.Errorf("该用例已关联过此问题")
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO case_issue_links(id,case_type,case_id,finding_id,role,created_by) VALUES(?,?,?,?,'related',?)`,
			newID(), typ, id, in.FindingID, nz(by)); err != nil {
			return "", err
		}
		if err := setConfirmType(); err != nil {
			return "", err
		}
		return in.FindingID, tx.Commit()
	}

	// 转出新问题（对称 M:N，2026-09-28 用户定：允许一转多、source+related 共存；防手滑重复转由前端软提示兜底）
	// 判定：devOK 默认「是问题」（可覆盖），非 dev 强制「待确认」
	verdict := "待确认"
	if devOK {
		verdict = "是问题"
		if in.Verdict != "" {
			verdict = in.Verdict
		}
	}
	// P-NNN 取号：事务经 _txlock=immediate 串行无并发风险；GLOB 精确限定 P-<数字> 前缀（不能 LIKE 'P%'）；
	// 不加 deleted_at 过滤——uq_wb_findings 是部分唯一索引，软删行不挡新号，须全表取 MAX 防 key 复用。
	var seq int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(CAST(substr(finding_key,3) AS INTEGER)),0)+1
		FROM whitebox_findings WHERE batch_id=? AND finding_key GLOB 'P-[0-9]*'`, c.BatchID).Scan(&seq); err != nil {
		return "", err
	}
	key := fmt.Sprintf("P-%03d", seq)
	title := in.Title
	if title == "" {
		title = c.Title
	}
	desc := in.Description
	if desc == "" {
		desc = fmt.Sprintf("用例 %s 测试不通过转出的问题。", c.CaseKey)
	}
	// dev_verdict：待确认存 NULL（读取侧 COALESCE 回「待确认」）；确认归因只在判「是问题」时落
	var dv, vBy, vAt any
	if verdict != "待确认" {
		dv = verdict
	}
	if verdict == "是问题" {
		vBy, vAt = nz(by), time.Now().Unix()
	}
	// dev_* 问题字段仅 devOK 生效（非 dev 操作不预填，留待开发确认时填）
	var ptype, sev, rc, rl, pa, ia, pra, fp any
	if devOK {
		ptype, sev, rc, rl = nz(in.ProblemType), nz(in.Severity), nz(in.RootCause), nz(in.RefLinks)
		pa, ia, pra, fp = nz(in.PtypeAnalysis), nz(in.ImpactAnalysis), nz(in.PriorityAnalysis), nz(in.FixPlan)
	}
	newFID := newID()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO whitebox_findings(id,batch_id,finding_key,title,problem_type,description,
			dev_verdict,dev_confirmed_by,dev_confirmed_at,
			dev_problem_type,dev_severity,dev_root_cause,dev_ref_links,
			dev_ptype_analysis,dev_impact_analysis,dev_priority_analysis,dev_fix_plan)
		VALUES(?,?,?,?,'case_found',?,?,?,?,?,?,?,?,?,?,?,?)`,
		newFID, c.BatchID, key, title, desc,
		dv, vBy, vAt,
		ptype, sev, rc, rl, pa, ia, pra, fp); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", fmt.Errorf("问题编号 %s 已存在，请重试", key)
		}
		return "", err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO case_issue_links(id,case_type,case_id,finding_id,role,created_by) VALUES(?,?,?,?,'source',?)`,
		newID(), typ, id, newFID, nz(by)); err != nil {
		return "", err
	}
	if err := setConfirmType(); err != nil {
		return "", err
	}
	return newFID, tx.Commit()
}

// UnlinkCaseIssue 解除用例与问题的关联（source/related 不限）。
// 返回该问题剩余关联数与是否 case_found——前端据此提示「零关联的转出问题可删除」（2026-09-28 用户定）。
func (s *Store) UnlinkCaseIssue(ctx context.Context, typ, caseID, findingID string) (remaining int, caseFound bool, err error) {
	if _, err := caseTable(typ); err != nil {
		return 0, false, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`DELETE FROM case_issue_links WHERE case_type=? AND case_id=? AND finding_id=?`, typ, caseID, findingID)
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, false, fmt.Errorf("关联不存在或已解除")
	}
	var ptype string
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(problem_type,''),
		       (SELECT COUNT(*) FROM case_issue_links WHERE finding_id=?)
		FROM whitebox_findings WHERE id=?`, findingID, findingID).Scan(&ptype, &remaining); err != nil {
		return 0, false, err
	}
	return remaining, ptype == "case_found", tx.Commit()
}

// DeleteCaseFoundIssue 删除转出问题（仅 case_found 可删；必须先解除全部用例关联——删除前置，2026-09-28 用户定）。
// 指向本问题的修复组关联（fix_links target）一并删除；问题行软删（deleted_at）。
func (s *Store) DeleteCaseFoundIssue(ctx context.Context, id string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var ptype string
	err = tx.QueryRowContext(ctx,
		`SELECT COALESCE(problem_type,'') FROM whitebox_findings WHERE id=? AND deleted_at IS NULL`, id).Scan(&ptype)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ptype != "case_found" {
		return false, fmt.Errorf("只有用例转出的问题（case_found）可删除")
	}
	var cnt int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM case_issue_links WHERE finding_id=?`, id).Scan(&cnt); err != nil {
		return false, err
	}
	if cnt > 0 {
		return false, fmt.Errorf("该问题仍关联着 %d 条用例，请先在用例侧解除全部关联", cnt)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM fix_links WHERE target_type='whitebox_finding' AND target_id=?`, id); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE whitebox_findings SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, tx.Commit()
}
