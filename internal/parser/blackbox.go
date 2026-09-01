// 黑盒用例解析：.ohos-scan/test-cases.json（suite → modules[] → test_cases[]）。
// demo-gen.json 的 compilationStatus（pass→success / fail→failed）写入批次内全部用例的 demo_compile_status。
package parser

import (
	"encoding/json"

	"scanfix/internal/store"
)

type blackboxFile struct {
	Modules []struct {
		ModuleCode string            `json:"moduleCode"`
		ModuleName string            `json:"moduleName"`
		TestCases  []json.RawMessage `json:"test_cases"`
	} `json:"modules"`
}

type blackboxCase struct {
	ID                string          `json:"id"`
	Title             string          `json:"title"`
	Level             string          `json:"level"`
	AssertionStrength string          `json:"assertionStrength"`
	TestSteps         json.RawMessage `json:"test_steps"`
	ExpectedResult    string          `json:"expected_result"`
}

type demoGen struct {
	CompilationStatus string `json:"compilationStatus"`
}

// ParseBlackbox 解析黑盒用例。test-cases.json 缺失返回空切片。
func ParseBlackbox(r *reader) ([]store.BlackboxIngest, error) {
	raw, ok, err := r.show(".ohos-scan/test-cases.json")
	if err != nil || !ok {
		return nil, err
	}
	var f blackboxFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}

	compileStatus := ""
	if dgRaw, ok, err := r.show(".ohos-scan/demo-gen.json"); err != nil {
		return nil, err
	} else if ok {
		var dg demoGen
		if err := json.Unmarshal(dgRaw, &dg); err == nil {
			switch dg.CompilationStatus {
			case "pass":
				compileStatus = "success"
			case "fail":
				compileStatus = "failed"
			}
		}
	}

	out := []store.BlackboxIngest{}
	for _, m := range f.Modules {
		for _, caseRaw := range m.TestCases {
			var c blackboxCase
			if err := json.Unmarshal(caseRaw, &c); err != nil || c.ID == "" {
				continue // 单条失败跳过，不影响整批
			}
			steps := ""
			if len(c.TestSteps) > 0 && string(c.TestSteps) != "null" {
				steps = string(c.TestSteps)
			}
			out = append(out, store.BlackboxIngest{
				CaseKey:           c.ID,
				ModuleCode:        m.ModuleCode,
				ModuleName:        m.ModuleName,
				Title:             c.Title,
				Level:             c.Level,
				AssertionStrength: c.AssertionStrength,
				TestSteps:         steps,
				ExpectedResult:    c.ExpectedResult,
				DemoCompileStatus: compileStatus,
				Raw:               string(caseRaw),
			})
		}
	}
	return out, nil
}
