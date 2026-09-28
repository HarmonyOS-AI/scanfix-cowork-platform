// 批次报告解析：.ohos-scan/ 仓根下的 md 报告原文（黑盒分析/用例评审/Demo 生成/灰盒简报）。
// 缺失的跳过；内容为原文整存，前端做极简 markdown 渲染。
package parser

import (
	"strings"

	"scanfix/internal/store"
)

// batchReportFiles 批次级报告清单（kind=存储键，file=产物路径，title=展示名）。
var batchReportFiles = []struct {
	kind  string
	file  string
	title string
}{
	{"demo_gen", ".ohos-scan/demo-gen-report.md", "白盒 Demo 生成报告"},
	{"test_analysis", ".ohos-scan/test-analysis-report.md", "黑盒分析报告"},
	{"case_review", ".ohos-scan/case-review-report.md", "黑盒用例评审报告"},
	{"graybox", ".ohos-scan/graybox-report.md", "灰盒简报"},
}

// ParseReports 读取批次报告 md 原文。全部缺失返回空切片。
func ParseReports(r *reader) ([]store.ReportIngest, error) {
	out := []store.ReportIngest{}
	for _, rp := range batchReportFiles {
		raw, ok, err := r.show(rp.file)
		if err != nil {
			return nil, err
		}
		if !ok || strings.TrimSpace(string(raw)) == "" {
			continue
		}
		out = append(out, store.ReportIngest{Kind: rp.kind, Title: rp.title, Content: string(raw)})
	}
	return out, nil
}
