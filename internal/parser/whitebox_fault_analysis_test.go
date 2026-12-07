package parser

import (
	"context"
	"strings"
	"testing"
)

// TestParseWhiteboxFaultAnalysisFallback 覆盖 fault-analysis 新产物目录：多 run 取最新、
// 单条字段映射、缺失 problem_type 不写入非法枚举，以及逐文件/批读结果一致。
func TestParseWhiteboxFaultAnalysisFallback(t *testing.T) {
	files := map[string]string{
		".ohos-scan/fault-analysis/20261203-205305-old/stages/findings/index.json": `{"findings":[
			{"id":"F-OLD","title":"旧 run 不应采用","problem_type":"crash"}
		]}`,
		".ohos-scan/fault-analysis/20261204-205305-61b09460/stages/findings/index.json": `{"findings":[
			{"id":"F-CR","title":"索引标题","problem_type":"crash","file":"F-CR.json"},
			{"id":"F-MF","title":"功能异常","problem_type":"malfunction","file":"F-MF.json"},
			{"id":"F-IDX","title":"仅索引条目"}
		]}`,
		".ohos-scan/fault-analysis/20261204-205305-61b09460/stages/findings/F-CR.json": `{
			"id":"F-CR","title":"Surface 解引用空 worker 崩溃","problem_type":"crash",
			"fault_pattern":"P23. 平台能力判定与选路错误","actual_behavior":"渲染过程中进程崩溃",
			"root_cause":"空指针解引用","primary_location":{"file":"src/render.cpp","line":42,"symbol":"Render"}
		}`,
		".ohos-scan/fault-analysis/20261204-205305-61b09460/stages/findings/F-MF.json": `{
			"id":"F-MF","title":"File 导入静默失败","problem_type":"malfunction",
			"fault_pattern":"P21. 缺省值与有效值混淆","actual_behavior":"公开 File 导入失败但未报错",
			"primary_location":{"file":"src/file.cpp","line":142,"symbol":"GetFactory"}
		}`,
	}
	m, gm := buildParseRepo(t, "vodscan_1204_ohos_rive", files)
	r := &reader{ctx: context.Background(), gm: gm, m: m, branch: "vodscan_1204_ohos_rive"}
	got, err := ParseWhitebox(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("解析到 %d 条，期望最新 run 的 3 条: %+v", len(got), got)
	}
	byKey := map[string]int{}
	for i := range got {
		byKey[got[i].FindingKey] = i
	}
	if _, ok := byKey["F-OLD"]; ok {
		t.Fatal("旧 run 的 F-OLD 不应入库")
	}
	crash := got[byKey["F-CR"]]
	if crash.Title != "Surface 解引用空 worker 崩溃" || crash.ProblemType != "crash" ||
		crash.ChecklistCategory != "P23. 平台能力判定与选路错误" || crash.Description != "渲染过程中进程崩溃" ||
		crash.File != "src/render.cpp" || crash.Line != 42 || crash.Symbol != "Render" ||
		!strings.Contains(crash.Raw, `"root_cause"`) {
		t.Errorf("crash 单条字段映射不完整: %+v", crash)
	}
	malfunction := got[byKey["F-MF"]]
	if malfunction.ProblemType != "malfunction" || malfunction.ChecklistCategory != "P21. 缺省值与有效值混淆" ||
		malfunction.Description != "公开 File 导入失败但未报错" {
		t.Errorf("malfunction 单条字段映射不完整: %+v", malfunction)
	}
	if idx := got[byKey["F-IDX"]]; idx.ProblemType != "" {
		t.Errorf("缺失 problem_type 时不应写入目录名作为非法枚举: %+v", idx)
	}
	compareReaders(t, m, gm, "vodscan_1204_ohos_rive")
}
