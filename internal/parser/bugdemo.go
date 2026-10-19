// 白盒 Bug Demo 解析（仓库根 bug_demo/）。三种格式并存，按优先级取第一种存在的：
//
//	① bug_demo/bug-demo-cases/index.json（JSON 索引 + items/*.json 单条，字段最全）
//	② bug_demo/data/testCases.ts + data/cases/chunk_*.ts（TS 常量，内容是 JSON 风格对象字面量）
//	③ bug_demo/data/cases.ts（单文件 CaseMeta，单引号 TS 字面量，正则逐字段提取）
//
// HAP 在 bug_demo/ 或 outputs/ 下找（排除 .bug_demo.building-* 暂存目录），有则 compile_status=success。
// 提取失败的字段留空，不因单条失败整批报错。
package parser

import (
	"encoding/json"
	"log/slog"
	"regexp"
	"sort"
	"strings"

	"scanfix/internal/store"
)

// DemoCase 一条白盒 Demo 用例（FindingRef 为解析期引用的 finding key，入库前解析为 FindingID）。
type DemoCase struct {
	store.DemoIngest
	FindingRef string
}

// ParseBugDemo 解析白盒 Demo 用例。bug_demo/ 缺失或无用例数据时返回空切片。
func ParseBugDemo(r *reader) ([]DemoCase, error) {
	compileStatus, hapPath, err := findDemoHap(r)
	if err != nil {
		return nil, err
	}
	apply := func(cases []DemoCase) {
		for i := range cases {
			cases[i].CompileStatus = compileStatus
			cases[i].HapPath = hapPath
		}
	}

	// ① bug-demo-cases/index.json
	if _, ok, err := r.show("bug_demo/bug-demo-cases/index.json"); err != nil {
		return nil, err
	} else if ok {
		cases, err := parseBDJSONIndex(r)
		apply(cases)
		return cases, err
	}
	// ② testCases.ts + chunk_*.ts
	if _, ok, err := r.show("bug_demo/data/testCases.ts"); err != nil {
		return nil, err
	} else if ok {
		cases, err := parseBDChunks(r)
		apply(cases)
		return cases, err
	}
	// ③ data/cases.ts
	if raw, ok, err := r.show("bug_demo/data/cases.ts"); err != nil {
		return nil, err
	} else if ok {
		cases := parseCaseMetaTS(string(raw))
		apply(cases)
		return cases, nil
	}
	// ④ src/whiteboxCases.ts（orientation-locker 等新结构：caseId/findingId/title）
	if raw, ok, err := r.show("bug_demo/src/whiteboxCases.ts"); err != nil {
		return nil, err
	} else if ok {
		cases := parseCaseMetaTS(string(raw))
		apply(cases)
		return cases, nil
	}
	// ⑤ src/cases/caseMeta.ts（flash-list 等新结构：snake_case 字段 case_id/finding_id/title）
	if raw, ok, err := r.show("bug_demo/src/cases/caseMeta.ts"); err != nil {
		return nil, err
	} else if ok {
		cases := parseCaseMetaSnakeTS(string(raw))
		apply(cases)
		return cases, nil
	}
	return nil, nil
}

// findDemoHap 在 bug_demo/ 与 outputs/ 下找 HAP（排除暂存目录），优先 bug_demo 内、其次文件名含 whitebox。
func findDemoHap(r *reader) (compileStatus, hapPath string, err error) {
	var files []string
	for _, prefix := range []string{"bug_demo", "outputs"} {
		fs, err := r.ls(prefix)
		if err != nil {
			return "", "", err
		}
		files = append(files, fs...)
	}
	var bdHaps, wbHaps []string
	for _, f := range files {
		if !strings.HasSuffix(f, ".hap") || strings.Contains(f, ".bug_demo.building-") {
			continue
		}
		if strings.HasPrefix(f, "bug_demo/") {
			bdHaps = append(bdHaps, f)
		} else if strings.Contains(strings.ToLower(f), "whitebox") {
			wbHaps = append(wbHaps, f)
		}
	}
	sort.Strings(bdHaps)
	sort.Strings(wbHaps)
	switch {
	case len(bdHaps) > 0:
		return "success", bdHaps[0], nil
	case len(wbHaps) > 0:
		return "success", wbHaps[0], nil
	}
	return "", "", nil
}

// ---------- 格式①：bug-demo-cases/index.json ----------

type bdIndex struct {
	Cases []struct {
		CaseID    string `json:"case_id"`
		FindingID string `json:"finding_id"`
		Title     string `json:"title"`
		File      string `json:"file"`
	} `json:"cases"`
}

type bdItem struct {
	CaseID    string `json:"case_id"`
	FindingID string `json:"finding_id"`
	Title     string `json:"title"`
}

func parseBDJSONIndex(r *reader) ([]DemoCase, error) {
	raw, _, err := r.show("bug_demo/bug-demo-cases/index.json")
	if err != nil {
		return nil, err
	}
	var idx bdIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, err
	}
	out := make([]DemoCase, 0, len(idx.Cases))
	for _, e := range idx.Cases {
		c := DemoCase{FindingRef: e.FindingID}
		c.CaseKey, c.Title = e.CaseID, e.Title
		c.Raw = mustJSON(e)
		if e.File != "" {
			if itemRaw, ok, err := r.show("bug_demo/bug-demo-cases/" + e.File); err != nil {
				return nil, err
			} else if ok {
				var it bdItem
				if err := json.Unmarshal(itemRaw, &it); err != nil {
					slog.Warn("bug-demo 单条解析失败，仅保留索引字段", "file", e.File, "err", err.Error())
				} else {
					if it.CaseID != "" {
						c.CaseKey = it.CaseID
					}
					if it.Title != "" {
						c.Title = it.Title
					}
					if it.FindingID != "" {
						c.FindingRef = it.FindingID
					}
				}
				c.Raw = string(itemRaw)
			}
		}
		if c.CaseKey == "" {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// ---------- 格式②：data/testCases.ts + data/cases/chunk_*.ts ----------

// mmkvCase chunk_*.ts 中的单条用例（JSON 风格对象字面量，可直接 json.Unmarshal）。
type mmkvCase struct {
	ID               string `json:"id"`
	DisplayID        string `json:"displayId"`
	Title            string `json:"title"`
	ExpectedResult   string `json:"expectedResult"`
	NormalExpected   string `json:"normalExpected"`
	ReproObservation string `json:"reproObservation"`
}

func parseBDChunks(r *reader) ([]DemoCase, error) {
	files, err := r.ls("bug_demo/data/cases")
	if err != nil {
		return nil, err
	}
	chunks := []string{}
	for _, f := range files {
		base := f[strings.LastIndex(f, "/")+1:]
		if strings.HasPrefix(base, "chunk_") && strings.HasSuffix(base, ".ts") {
			chunks = append(chunks, f)
		}
	}
	sort.Strings(chunks)
	out := []DemoCase{}
	for _, f := range chunks {
		raw, ok, err := r.show(f)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		cases, err := parseChunkTS(raw)
		if err != nil {
			slog.Warn("bug-demo chunk 解析失败，跳过该文件", "file", f, "err", err.Error())
			continue
		}
		out = append(out, cases...)
	}
	return out, nil
}

// parseChunkTS 解析 chunk 文件：内容是 `export const casesChunkNNNN = [ ...JSON 风格对象... ];`。
// 先按 JSON 解析（实测产物即合法 JSON），失败再正则逐字段兜底。
func parseChunkTS(raw []byte) ([]DemoCase, error) {
	src := string(raw)
	i := strings.Index(src, "[")
	if i < 0 {
		return nil, nil
	}
	arr := strings.TrimSpace(src[i:])
	arr = strings.TrimSuffix(arr, ";")
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(arr), &items); err == nil {
		out := make([]DemoCase, 0, len(items))
		for _, itemRaw := range items {
			var c mmkvCase
			if err := json.Unmarshal(itemRaw, &c); err != nil {
				slog.Warn("bug-demo 用例单条解析失败，跳过", "err", err.Error())
				continue
			}
			if c.ID == "" {
				continue
			}
			d := DemoCase{FindingRef: c.DisplayID}
			d.CaseKey, d.Title, d.Raw = c.ID, c.Title, string(itemRaw)
			out = append(out, d)
		}
		return out, nil
	}
	// 兜底：按 "id" 字段切段，逐段正则提取
	return parseChunkTSRegex(src), nil
}

// parseChunkTSRegex 正则兜底：按 "id": 出现位置切段，段内提取 displayId/title。
func parseChunkTSRegex(src string) []DemoCase {
	locs := tsFieldLocRe("id").FindAllStringIndex(src, -1)
	out := []DemoCase{}
	for i, loc := range locs {
		end := len(src)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		seg := src[loc[0]:end]
		id := tsStringField(seg, "id")
		if id == "" || !strings.HasPrefix(id, "BUG-DEMO-") {
			continue
		}
		d := DemoCase{FindingRef: tsStringField(seg, "displayId")}
		d.CaseKey, d.Title, d.Raw = id, tsStringField(seg, "title"), seg
		out = append(out, d)
	}
	return out
}

// ---------- 格式③：data/cases.ts（CaseMeta，单引号 TS 字面量） ----------

// parseCaseMetaTS 按 caseId: 出现位置切段，段内正则提取 CaseMeta 各字段。
func parseCaseMetaTS(src string) []DemoCase {
	locs := tsFieldLocRe("caseId").FindAllStringIndex(src, -1)
	out := []DemoCase{}
	for i, loc := range locs {
		end := len(src)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		seg := src[loc[0]:end]
		caseID := tsStringField(seg, "caseId")
		if caseID == "" {
			continue
		}
		title := tsStringField(seg, "title")
		if title == "" {
			title = tsStringField(seg, "shortTitle")
		}
		d := DemoCase{FindingRef: tsStringField(seg, "findingId")}
		d.CaseKey, d.Title, d.Raw = caseID, title, strings.TrimSpace(seg)
		out = append(out, d)
	}
	return out
}

// parseCaseMetaSnakeTS 按 case_id: 出现位置切段，段内正则提取 snake_case 字段（flash-list 的 src/cases/caseMeta.ts 用）。
func parseCaseMetaSnakeTS(src string) []DemoCase {
	locs := tsFieldLocRe("case_id").FindAllStringIndex(src, -1)
	out := []DemoCase{}
	for i, loc := range locs {
		end := len(src)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		seg := src[loc[0]:end]
		caseID := tsStringField(seg, "case_id")
		if caseID == "" {
			continue
		}
		d := DemoCase{FindingRef: tsStringField(seg, "finding_id")}
		d.CaseKey, d.Title, d.Raw = caseID, tsStringField(seg, "title"), strings.TrimSpace(seg)
		out = append(out, d)
	}
	return out
}

// ---------- TS 字符串字段提取 ----------

// tsFieldLocRe 匹配 `field:` 或 `"field":` 的位置（用于切段）。
func tsFieldLocRe(field string) *regexp.Regexp {
	return regexp.MustCompile(`["']?` + regexp.QuoteMeta(field) + `["']?\s*:\s*['"]`)
}

// tsStringField 提取 TS 文本中指定字段的字符串值（单/双引号、可跨行、支持转义）。
func tsStringField(src, field string) string {
	// 双引号优先（JSON 风格），再试单引号（TS 风格）
	for _, q := range []byte{'"', '\''} {
		re := regexp.MustCompile(`(?s)["']?` + regexp.QuoteMeta(field) + `["']?\s*:\s*` +
			string(q) + `((?:[^` + string(q) + `\\]|\\.)*)` + string(q))
		if m := re.FindStringSubmatch(src); m != nil {
			return tsUnescape(m[1])
		}
	}
	return ""
}

// tsUnescape 还原 TS 字符串中的常见转义。
var tsEscaper = strings.NewReplacer(
	`\'`, `'`, `\"`, `"`, `\n`, "\n", `\t`, "\t", `\\`, `\`,
)

func tsUnescape(s string) string { return tsEscaper.Replace(s) }
