// 验证测试集：suite/case 列表 + 测试验证列与开发自验列。
package store

import (
	"context"
	"fmt"
	"strings"
)

// TestSuiteCase 测试集单条用例。
type TestSuiteCase struct {
	ID         string `json:"id"`
	SuiteID    string `json:"suite_id"`
	LibraryID  string `json:"library_id"` // 归属库（行级双责任人豁免用；api 层随行下发，不落库）
	CaseKey    string `json:"case_key"`
	Title      string `json:"title"`
	Related    string `json:"related"` // JSON 数组：开发声明的关联 key
	Raw        string `json:"raw"`
	DevResult  string `json:"dev_result"`
	DevNote    string `json:"dev_note"`
	DevBy      string `json:"dev_by"`
	DevAt      int64  `json:"dev_at"`
	TestResult string `json:"test_result"`
	TestNote   string `json:"test_note"`
	TestBy     string `json:"test_by"`
	TestAt     int64  `json:"test_at"`
	Writable   bool   `json:"writable"` // 当前身份对本行可写（权限 G4 下发；api 层按 CanWriteLibrary 填）
}

// TestSuite 一套验证测试集（含用例）。
type TestSuite struct {
	ID        string          `json:"id"`
	BatchID   string          `json:"batch_id"`
	Path      string          `json:"path"`
	CommitSHA string          `json:"commit_sha"`
	ParsedAt  int64           `json:"parsed_at"`
	Cases     []TestSuiteCase `json:"cases"`
}

// ListTestSuites 批次内全部测试集（含用例）。
func (s *Store) ListTestSuites(ctx context.Context, batchID string) ([]TestSuite, error) {
	srows, err := s.DB.QueryContext(ctx, `
		SELECT id,batch_id,path,COALESCE(commit_sha,''),COALESCE(parsed_at,0)
		FROM test_suites WHERE batch_id=? AND deleted_at IS NULL ORDER BY path`, batchID)
	if err != nil {
		return nil, err
	}
	defer srows.Close()
	out := []TestSuite{}
	for srows.Next() {
		var ts TestSuite
		if err := srows.Scan(&ts.ID, &ts.BatchID, &ts.Path, &ts.CommitSHA, &ts.ParsedAt); err != nil {
			return nil, err
		}
		out = append(out, ts)
	}
	if err := srows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		crows, err := s.DB.QueryContext(ctx, `
			SELECT id,suite_id,case_key,COALESCE(title,''),COALESCE(related,'[]'),COALESCE(raw,''),
			       COALESCE(dev_result,'待测试'),COALESCE(dev_note,''),COALESCE(dev_by,''),COALESCE(dev_at,0),
			       COALESCE(test_result,'待测试'),COALESCE(test_note,''),COALESCE(test_by,''),COALESCE(test_at,0)
			FROM test_suite_cases WHERE suite_id=? AND deleted_at IS NULL ORDER BY case_key`, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Cases = []TestSuiteCase{}
		for crows.Next() {
			var c TestSuiteCase
			if err := crows.Scan(&c.ID, &c.SuiteID, &c.CaseKey, &c.Title, &c.Related, &c.Raw,
				&c.DevResult, &c.DevNote, &c.DevBy, &c.DevAt,
				&c.TestResult, &c.TestNote, &c.TestBy, &c.TestAt); err != nil {
				crows.Close()
				return nil, err
			}
			out[i].Cases = append(out[i].Cases, c)
		}
		crows.Close()
	}
	return out, nil
}

// VerifySuiteCase 写测试集用例的验证列（role=test 写测试列；role=dev 写开发自验列）。
func (s *Store) VerifySuiteCase(ctx context.Context, id, role, result, note, by string) (bool, error) {
	if result != "通过" && result != "不通过" && result != "待测试" {
		return false, fmt.Errorf("result 非法（应为 通过|不通过|待测试）")
	}
	var col string
	switch role {
	case "test":
		col = "test_result=?,test_note=?,test_by=?,test_at=strftime('%s','now')"
	case "dev":
		col = "dev_result=?,dev_note=?,dev_by=?,dev_at=strftime('%s','now')"
	default:
		return false, fmt.Errorf("role 非法")
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE test_suite_cases SET `+col+` WHERE id=? AND deleted_at IS NULL`, result, nz(strings.TrimSpace(note)), nz(by), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// TestSuiteCounts 每批次测试集用例数（批次下拉标注用，一次查询；sc 可见库集合过滤，权限 G4）。
func (s *Store) TestSuiteCounts(ctx context.Context, sc LibScope) (map[string]int, error) {
	args := []any{}
	cond := `ts.deleted_at IS NULL` + sc.SQL("b.library_id", &args)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT ts.batch_id, COUNT(tc.id) FROM test_suites ts
		JOIN test_suite_cases tc ON tc.suite_id=ts.id AND tc.deleted_at IS NULL
		JOIN scan_batches b ON b.id=ts.batch_id AND b.deleted_at IS NULL
		WHERE `+cond+` GROUP BY ts.batch_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var bid string
		var n int
		if err := rows.Scan(&bid, &n); err != nil {
			return nil, err
		}
		out[bid] = n
	}
	return out, rows.Err()
}
