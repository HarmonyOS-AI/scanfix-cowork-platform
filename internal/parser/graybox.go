// 灰盒用例解析：JSON 优先（.ohos-scan/graybox-cases.json，flutter/sdk 新库产物），
// md 表格兜底（.ohos-scan/graybox-report.md，RN 老库产物；
// 表头 `| 用例 | 标题 | 归属公开成员 | 风险路径（源码依据） |`，行 `| GB-C01-001 | … |`）。
// 两者都无时返回空切片（不解析 ohos_graybox TS，格式各异太脆弱）。
package parser

import (
	"encoding/json"
	"strings"

	"scanfix/internal/store"
)

// grayboxCase graybox-cases.json 单条用例（ClassName 不入产物，入库快照前从父类回填）。
type grayboxCase struct {
	CaseID         string `json:"case_id"`
	Title          string `json:"title"`
	PublicAPI      string `json:"public_api"`
	RiskCategory   string `json:"risk_category"`
	Trigger        string `json:"trigger"`
	ExpectedResult string `json:"expected_result"`
	FailureResult  string `json:"failure_result"`
	PagePath       string `json:"page_path"`
	ClassName      string `json:"class_name,omitempty"`
}

// grayboxCasesJSON graybox-cases.json 结构（实测 flutter/sdk 库：kind=graybox-case-summary）。
type grayboxCasesJSON struct {
	Classes []struct {
		ClassID   string        `json:"class_id"`
		ClassName string        `json:"class_name"`
		Cases     []grayboxCase `json:"cases"`
	} `json:"classes"`
}

// ParseGraybox 解析灰盒用例（JSON 优先、md 兜底）。
func ParseGraybox(r *reader) ([]store.GrayboxIngest, error) {
	if raw, ok, err := r.show(".ohos-scan/graybox-cases.json"); err != nil {
		return nil, err
	} else if ok {
		return parseGrayboxJSON(raw)
	}
	return parseGrayboxMD(r)
}

// parseGrayboxJSON 结构化产物：classes[]→cases[]，raw 存单条 JSON 快照（含 trigger/expected/failure/page_path/class_name 全字段）。
func parseGrayboxJSON(raw []byte) ([]store.GrayboxIngest, error) {
	var d grayboxCasesJSON
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []store.GrayboxIngest{}
	for _, cls := range d.Classes {
		for _, c := range cls.Cases {
			key := strings.TrimSpace(c.CaseID)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			classCode := cls.ClassID
			if classCode == "" {
				if parts := strings.Split(key, "-"); len(parts) >= 2 {
					classCode = parts[1]
				}
			}
			c.ClassName = cls.ClassName
			snap, _ := json.Marshal(c)
			out = append(out, store.GrayboxIngest{
				CaseKey:   key,
				ClassCode: classCode,
				Title:     strings.TrimSpace(c.Title),
				Raw:       string(snap),
			})
		}
	}
	return out, nil
}

// parseGrayboxMD md 表格行兜底（老库）。
func parseGrayboxMD(r *reader) ([]store.GrayboxIngest, error) {
	raw, ok, err := r.show(".ohos-scan/graybox-report.md")
	if err != nil || !ok {
		return nil, err
	}
	seen := map[string]bool{}
	out := []store.GrayboxIngest{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		// "| GB-C01-001 | 标题 | 成员 | 风险路径 |" → ["", "GB-C01-001", "标题", ...]
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		// 新格式把编号包在反引号里（| `GB-C01-001` | ...），统一去反引号再判
		key := strings.Trim(strings.TrimSpace(cells[1]), "`")
		if key == "" || seen[key] {
			continue
		}
		if !strings.HasPrefix(key, "GB-") {
			continue
		}
		seen[key] = true
		classCode := ""
		if parts := strings.Split(key, "-"); len(parts) >= 2 {
			classCode = parts[1]
		}
		out = append(out, store.GrayboxIngest{
			CaseKey:   key,
			ClassCode: classCode,
			Title:     strings.TrimSpace(cells[2]),
			Raw:       line,
		})
	}
	return out, nil
}
