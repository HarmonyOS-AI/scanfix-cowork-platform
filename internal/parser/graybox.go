// 灰盒用例解析：.ohos-scan/graybox-report.md 中的用例表格
// （表头 `| 用例 | 标题 | 归属公开成员 | 风险路径（源码依据） |`，行 `| GB-C01-001 | … |`）。
// 无表格的库留空返回（不解析 ohos_graybox TS，格式各异太脆弱）。
package parser

import (
	"strings"

	"scanfix/internal/store"
)

// ParseGraybox 解析灰盒用例。报告缺失或无 GB 表格行时返回空切片。
func ParseGraybox(r *reader) ([]store.GrayboxIngest, error) {
	raw, ok, err := r.show(".ohos-scan/graybox-report.md")
	if err != nil || !ok {
		return nil, err
	}
	seen := map[string]bool{}
	out := []store.GrayboxIngest{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| GB-") {
			continue
		}
		// "| GB-C01-001 | 标题 | 成员 | 风险路径 |" → ["", "GB-C01-001", "标题", ...]
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		key := strings.TrimSpace(cells[1])
		if key == "" || seen[key] {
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
