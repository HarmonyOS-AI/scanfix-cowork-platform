// 验证测试集解析：仓库根 fix_verify/test-cases.json（开发提交，可能不存在）。
// 格式 {"suite":{id,name},"cases":[{id,title,related:[...],steps:[...],expected_result}]}。
// related 中在本库四类条目 key 里匹配不到的，记入 raw 的 unmatched_related。
package parser

import (
	"encoding/json"

	"scanfix/internal/store"
)

// TestSuitePath 测试集文件在仓库中的固定路径（也是 test_suites.path 的自然键）。
const TestSuitePath = "fix_verify/test-cases.json"

// SuiteCase 一条测试集用例（related 原始列表用于 unmatched 标注）。
type SuiteCase struct {
	store.TestSuiteCaseIngest
	relatedList []string
	origRaw     string
}

// TestSuite 一个验证测试集。
type TestSuite struct {
	Path  string
	Cases []SuiteCase
}

type fvFile struct {
	Suite struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"suite"`
	Cases []json.RawMessage `json:"cases"`
}

type fvCase struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Related        []string `json:"related"`
	ExpectedResult string   `json:"expected_result"`
}

// ParseTestSuite 解析验证测试集。文件不存在时 ok=false（不动既有数据）。
func ParseTestSuite(r *reader) (*TestSuite, bool, error) {
	raw, ok, err := r.show(TestSuitePath)
	if err != nil || !ok {
		return nil, false, err
	}
	var f fvFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, false, err
	}
	ts := &TestSuite{Path: TestSuitePath, Cases: []SuiteCase{}}
	for _, caseRaw := range f.Cases {
		var c fvCase
		if err := json.Unmarshal(caseRaw, &c); err != nil || c.ID == "" {
			continue // 单条失败跳过
		}
		related := "[]"
		if len(c.Related) > 0 {
			related = mustJSON(c.Related)
		}
		ts.Cases = append(ts.Cases, SuiteCase{
			TestSuiteCaseIngest: store.TestSuiteCaseIngest{
				CaseKey: c.ID,
				Title:   c.Title,
				Related: related,
				Raw:     string(caseRaw),
			},
			relatedList: c.Related,
			origRaw:     string(caseRaw),
		})
	}
	return ts, true, nil
}

// MarkUnmatchedRelated 用四类条目 key 全集校验 related，匹配不到的写入 raw.unmatched_related。
func (ts *TestSuite) MarkUnmatchedRelated(keySet map[string]bool) {
	for i := range ts.Cases {
		c := &ts.Cases[i]
		unmatched := []string{}
		for _, k := range c.relatedList {
			if !keySet[k] {
				unmatched = append(unmatched, k)
			}
		}
		if len(unmatched) == 0 {
			c.Raw = c.origRaw
			continue
		}
		c.Raw = mustJSON(map[string]any{
			"case":              json.RawMessage(c.origRaw),
			"unmatched_related": unmatched,
		})
	}
}
