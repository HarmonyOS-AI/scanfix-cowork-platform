// 前端筛选器元数据：枚举值 + 数据内实际存在的框架版本。
package store

import "context"

// MetaFilters 筛选器候选值。
type MetaFilters struct {
	ProblemTypes      []string `json:"problem_types"`      // finding.problem_type 枚举
	DevProblemTypes   []string `json:"dev_problem_types"`  // 开发确认问题类型下拉
	Severities        []string `json:"severities"`         // 等级
	Verdicts          []string `json:"verdicts"`           // 白盒判定
	CaseResults       []string `json:"case_results"`       // 用例结果
	DerivedStatuses   []string `json:"derived_statuses"`   // 综合状态
	FixGroupStatuses  []string `json:"fix_group_statuses"` // 修复组状态
	PRStatuses        []string `json:"pr_statuses"`        // PR 状态
	UpstreamResults   []string `json:"upstream_results"`   // 原库测试结果
	FrameworkVersions []string `json:"framework_versions"` // 数据内实际存在
}

// MetaFilters 返回筛选器候选（枚举照 schema CHECK / 设计 6.2；版本候选按可见库集合过滤，权限 G4）。
func (s *Store) MetaFilters(ctx context.Context, sc LibScope) (*MetaFilters, error) {
	m := &MetaFilters{
		ProblemTypes:     []string{"crash", "malfunction", "case_found"},
		Severities:       []string{"L0", "L1", "L2"},
		Verdicts:         []string{"是问题", "非问题", "待确认"},
		CaseResults:      []string{"通过", "不通过", "待测试"},
		DerivedStatuses:  []string{"待确认", "非问题关闭", "待修复", "修复中", "修复完成", "验证通过", "PR已提交", "已合入", "原库测试通过"},
		FixGroupStatuses: []string{"待确认", "修复中", "修复完成"},
		PRStatuses:       []string{"评审中", "已合入", "已关闭"},
		UpstreamResults:  []string{"通过", "不通过", "待定", "无结果"},
	}
	pt, err := s.GetProblemTypes(ctx)
	if err != nil {
		return nil, err
	}
	m.DevProblemTypes = pt
	fwArgs := []any{}
	fwCond := sc.SQL("library_id", &fwArgs)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT framework_version FROM scan_batches
		WHERE deleted_at IS NULL AND framework_version IS NOT NULL AND framework_version<>''`+fwCond+` ORDER BY framework_version`, fwArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m.FrameworkVersions = []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		m.FrameworkVersions = append(m.FrameworkVersions, v)
	}
	return m, rows.Err()
}
