// 用例三表（whitebox_demos / blackbox_cases / graybox_cases）的统一访问：
// 列表、双角色确认、测试不通过时「转问题/关联问题」。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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

// Case 三类用例的统一视图（列表/详情共用；不适用字段留空）。
type Case struct {
	ID                string `json:"id"`
	BatchID           string `json:"batch_id"`
	CaseKey           string `json:"case_key"`
	Title             string `json:"title"`
	FindingKey        string `json:"finding_key"` // demo 生成时直关联的 Finding key
	FindingID         string `json:"finding_id"`  // demo 直关联的 Finding id（前端跳转用）
	ModuleCode        string `json:"module_code"` // 黑盒 F-01
	ModuleName        string `json:"module_name"`
	ClassCode         string `json:"class_code"` // 灰盒 C01
	Level             string `json:"level"`      // 黑盒 L0/L1
	CompileStatus     string `json:"compile_status"`
	HapPath           string `json:"hap_path"`
	TestSteps         string `json:"test_steps"` // 黑盒 JSON
	ExpectedResult    string `json:"expected_result"`
	RelatedFindingID  string `json:"related_finding_id"`
	RelatedFindingKey string `json:"related_finding_key"`
	DerivedFindingID  string `json:"derived_finding_id"`
	DerivedFindingKey string `json:"derived_finding_key"`
	Raw               string `json:"raw"`
	DevResult         string `json:"dev_result"`
	DevNote           string `json:"dev_note"`
	DevPtype          string `json:"dev_ptype"`      // 开发确认：问题类型（对齐白盒问题）
	DevSeverity       string `json:"dev_severity"`   // 开发确认：问题等级
	DevRootCause      string `json:"dev_root_cause"` // 开发确认：根因分析
	DevRefLinks       string `json:"dev_ref_links"`  // 开发确认：相关资料
	DevPtypeAnalysis  string `json:"dev_ptype_analysis"`  // 开发确认：问题类型分析
	DevImpactAnalysis string `json:"dev_impact_analysis"` // 开发确认：问题影响分析
	DevPriorityAnalysis string `json:"dev_priority_analysis"` // 开发确认：修复优先级分析
	DevFixPlan        string `json:"dev_fix_plan"`        // 开发确认：修复方案
	DevBy             string `json:"dev_by"`
	DevAt             int64  `json:"dev_at"`
	TestResult        string `json:"test_result"`
	TestNote          string `json:"test_note"`
	TestBy            string `json:"test_by"`
	TestAt            int64  `json:"test_at"`
}

// caseCols 统一基础列（t=用例表，rf/df=关联/转出问题的 key）。
const caseCols = `t.id,t.batch_id,t.case_key,COALESCE(t.title,''),
	COALESCE(t.related_finding_id,''),COALESCE(rf.finding_key,''),
	COALESCE(t.derived_finding_id,''),COALESCE(df.finding_key,''),COALESCE(t.raw,''),
	COALESCE(t.dev_result,'待测试'),COALESCE(t.dev_note,''),COALESCE(t.dev_by,''),COALESCE(t.dev_at,0),
	COALESCE(t.test_result,'待测试'),COALESCE(t.test_note,''),COALESCE(t.test_by,''),COALESCE(t.test_at,0),
	COALESCE(t.dev_ptype,''),COALESCE(t.dev_severity,''),COALESCE(t.dev_root_cause,''),COALESCE(t.dev_ref_links,''),
	COALESCE(t.dev_ptype_analysis,''),COALESCE(t.dev_impact_analysis,''),COALESCE(t.dev_priority_analysis,''),COALESCE(t.dev_fix_plan,'')`

const caseJoins = ` LEFT JOIN whitebox_findings rf ON rf.id=t.related_finding_id
	LEFT JOIN whitebox_findings df ON df.id=t.derived_finding_id`

// caseQuery 按类型拼查询：基础列 + 9 个类型特定槽位（demo: compile/hap/finding_key/finding_id；
// blackbox: module_code/module_name/level/steps/expected/compile；graybox: class_code）。
func caseQuery(typ, cond string) (string, error) {
	if _, err := caseTable(typ); err != nil {
		return "", err
	}
	slots := ""
	from := ""
	switch CaseType(typ) {
	case CaseDemo:
		slots = `,COALESCE(t.compile_status,''),COALESCE(t.hap_path,''),COALESCE(f.finding_key,''),COALESCE(t.finding_id,''),'','','','',''`
		from = ` FROM whitebox_demos t LEFT JOIN whitebox_findings f ON f.id=t.finding_id` + caseJoins
	case CaseBlackbox:
		slots = `,'','','',COALESCE(t.module_code,''),COALESCE(t.module_name,''),COALESCE(t.level,''),COALESCE(t.test_steps,''),COALESCE(t.expected_result,''),COALESCE(t.demo_compile_status,'')`
		from = ` FROM blackbox_cases t` + caseJoins
	case CaseGraybox:
		slots = `,'','','','','','','','',COALESCE(t.class_code,'')`
		from = ` FROM graybox_cases t` + caseJoins
	}
	return `SELECT ` + caseCols + slots + from + ` WHERE ` + cond + ` AND t.deleted_at IS NULL ORDER BY t.case_key`, nil
}

func (s *Store) queryCases(ctx context.Context, typ, cond string, args ...any) ([]Case, error) {
	q, err := caseQuery(typ, cond)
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
		if err := rows.Scan(&c.ID, &c.BatchID, &c.CaseKey, &c.Title,
			&c.RelatedFindingID, &c.RelatedFindingKey, &c.DerivedFindingID, &c.DerivedFindingKey, &c.Raw,
			&c.DevResult, &c.DevNote, &c.DevBy, &c.DevAt,
			&c.TestResult, &c.TestNote, &c.TestBy, &c.TestAt,
			&c.DevPtype, &c.DevSeverity, &c.DevRootCause, &c.DevRefLinks,
			&c.DevPtypeAnalysis, &c.DevImpactAnalysis, &c.DevPriorityAnalysis, &c.DevFixPlan,
			&s1, &s2, &s3, &s4, &s5, &s6, &s7, &s8, &s9); err != nil {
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
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListCases 批次内某类用例列表。
func (s *Store) ListCases(ctx context.Context, batchID, typ string) ([]Case, error) {
	return s.queryCases(ctx, typ, `t.batch_id=?`, batchID)
}

// GetCase 单条用例详情（不存在返回 nil, nil）。
func (s *Store) GetCase(ctx context.Context, typ, id string) (*Case, error) {
	list, err := s.queryCases(ctx, typ, `t.id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return &list[0], nil
}

// CaseConfirm 写用例的开发列或测试列（role=dev|test；result ∈ 通过/不通过/待测试）。
// dev 侧可带类型/等级/根因/资料 + 类型分析/影响分析/优先级分析/修复方案（对齐白盒问题确认字段；撤销=待测试时与白盒一致清空）。
func (s *Store) CaseConfirm(ctx context.Context, typ, id, role, result, note, ptype, severity, rootCause, refLinks, ptypeAnalysis, impactAnalysis, priorityAnalysis, fixPlan, by string) (bool, error) {
	table, err := caseTable(typ)
	if err != nil {
		return false, err
	}
	if result != "通过" && result != "不通过" && result != "待测试" {
		return false, fmt.Errorf("result 非法（应为 通过|不通过|待测试）")
	}
	var res sql.Result
	switch role {
	case "dev":
		res, err = s.DB.ExecContext(ctx,
			`UPDATE `+table+` SET dev_result=?,dev_note=?,dev_ptype=?,dev_severity=?,dev_root_cause=?,dev_ref_links=?,
				dev_ptype_analysis=?,dev_impact_analysis=?,dev_priority_analysis=?,dev_fix_plan=?,
				dev_by=?,dev_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`,
			result, nz(note), nz(ptype), nz(severity), nz(rootCause), nz(refLinks),
			nz(ptypeAnalysis), nz(impactAnalysis), nz(priorityAnalysis), nz(fixPlan), nz(by), id)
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

// CaseToIssue 用例不通过时：findingID 非空=关联既有问题；为空=转出 problem_type='case_found' 新问题。
// 转出后 test_verdict 预填「是问题」进入统一状态机；用例自身状态保持不变（由测试修复后改判通过闭环）。
func (s *Store) CaseToIssue(ctx context.Context, typ, id, findingID, by string) (string, error) {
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
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	if findingID != "" {
		// 关联既有问题（校验同批次存在）
		var cnt int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM whitebox_findings WHERE id=? AND batch_id=? AND deleted_at IS NULL`, findingID, c.BatchID).Scan(&cnt); err != nil {
			return "", err
		}
		if cnt == 0 {
			return "", fmt.Errorf("目标问题不存在或不属于本批次")
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE `+table+` SET related_finding_id=? WHERE id=? AND deleted_at IS NULL`, findingID, id); err != nil {
			return "", err
		}
		return findingID, tx.Commit()
	}

	// 转出新问题：finding_key 用 CASE-{case_key} 保证批次内唯一
	newID := newID()
	key := "CASE-" + c.CaseKey
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO whitebox_findings(id,batch_id,finding_key,title,problem_type,description,
			dev_problem_type,dev_severity,dev_root_cause,dev_ref_links,
			dev_ptype_analysis,dev_impact_analysis,dev_priority_analysis,dev_fix_plan,
			test_verdict,test_confirmed_by,test_confirmed_at)
		VALUES(?,?,?,?,'case_found',?,?,?,?,?,?,?,?,?,'是问题',?,strftime('%s','now'))`,
		newID, c.BatchID, key, c.Title,
		fmt.Sprintf("用例 %s 测试不通过转出的问题。", c.CaseKey),
		nz(c.DevPtype), nz(c.DevSeverity), nz(c.DevRootCause), nz(c.DevRefLinks),
		nz(c.DevPtypeAnalysis), nz(c.DevImpactAnalysis), nz(c.DevPriorityAnalysis), nz(c.DevFixPlan), nz(by)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", fmt.Errorf("该用例已转出过问题（%s 已存在）", key)
		}
		return "", err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE `+table+` SET derived_finding_id=? WHERE id=? AND deleted_at IS NULL`, newID, id); err != nil {
		return "", err
	}
	return newID, tx.Commit()
}
