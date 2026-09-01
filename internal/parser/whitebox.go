// 白盒问题解析：review 优先（review/current/manifest.json → runs/<id>/stages/review-findings.json
// 索引 → stages/findings/review-finding-*.json 单条），crash/malfunction 各 run 的
// stages/findings/index.json 兜底（多 run 取目录名排序最后者；crash 与 malfunction 都取，按 id 去重）。
// manifest 里 run_path 是扫描机绝对路径，一律只用 review_run_id 拼相对路径。
package parser

import (
	"encoding/json"
	"log/slog"
	"path"
	"sort"
	"strings"

	"scanfix/internal/store"
)

// reviewManifest review/current/manifest.json（只取 review_run_id）。
type reviewManifest struct {
	ReviewRunID string `json:"review_run_id"`
}

// reviewIndex review-findings.json / crash|malfunction findings index.json 的索引结构。
type reviewIndex struct {
	Findings []struct {
		ID          string `json:"id"`
		File        string `json:"file"` // 单条 JSON 相对路径（review 相对 stages/，兜底相对 stages/findings/）
		Title       string `json:"title"`
		ProblemType string `json:"problem_type"`
	} `json:"findings"`
}

// findingDoc 单条 Finding JSON（review 单条与 crash/malfunction 单条同构，后者少 _review）。
type findingDoc struct {
	ID                string `json:"id"`
	Title             string `json:"title"`
	Description       string `json:"description"`
	ProblemType       string `json:"problem_type"`
	ChecklistCategory string `json:"checklist_category"`
	PrimaryLocation   struct {
		File   string `json:"file"`
		Line   int    `json:"line"`
		Symbol string `json:"symbol"`
	} `json:"primary_location"`
}

// ParseWhitebox 解析白盒问题。整类缺失返回空切片。
func ParseWhitebox(r *reader) ([]store.FindingIngest, error) {
	items, ok, err := parseReview(r)
	if err != nil {
		return nil, err
	}
	if ok {
		return items, nil
	}
	return parseScanFallback(r)
}

// parseReview 走 review 通道；review 产物缺失/不完整时 ok=false 由调用方兜底。
func parseReview(r *reader) ([]store.FindingIngest, bool, error) {
	raw, ok, err := r.show(".ohos-scan/review/current/manifest.json")
	if err != nil || !ok {
		return nil, false, err
	}
	var mf reviewManifest
	if err := json.Unmarshal(raw, &mf); err != nil || mf.ReviewRunID == "" {
		return nil, false, nil // manifest 异常按无 review 处理
	}
	stagesDir := ".ohos-scan/review/runs/" + mf.ReviewRunID + "/stages"
	idxRaw, ok, err := r.show(stagesDir + "/review-findings.json")
	if err != nil || !ok {
		return nil, false, err
	}
	var idx reviewIndex
	if err := json.Unmarshal(idxRaw, &idx); err != nil {
		return nil, false, nil // 索引损坏按无 review 处理
	}
	items := make([]store.FindingIngest, 0, len(idx.Findings))
	for _, e := range idx.Findings {
		it := store.FindingIngest{FindingKey: e.ID, Title: e.Title, ProblemType: normProblemType(e.ProblemType)}
		// 单条 JSON：索引 file 相对 stages/（形如 findings/review-finding-0001.json）
		if e.File != "" {
			if docRaw, ok, err := r.show(stagesDir + "/" + e.File); err != nil {
				return nil, false, err
			} else if ok {
				mergeFindingDoc(&it, docRaw)
			}
		}
		if it.Raw == "" {
			it.Raw = mustJSON(e)
		}
		items = append(items, it)
	}
	return items, true, nil
}

// parseScanFallback 兜底：crash/ 与 malfunction/ 下各取目录名排序最后的 run 的 findings/index.json。
func parseScanFallback(r *reader) ([]store.FindingIngest, error) {
	seen := map[string]bool{}
	out := []store.FindingIngest{}
	for _, scanner := range []string{"crash", "malfunction"} {
		files, err := r.ls(".ohos-scan/" + scanner)
		if err != nil {
			return nil, err
		}
		// run 目录 → index.json 路径
		runs := map[string]string{}
		for _, f := range files {
			parts := strings.Split(f, "/")
			// .ohos-scan/<scanner>/<run>/stages/findings/index.json
			if len(parts) == 6 && parts[0] == ".ohos-scan" && parts[1] == scanner &&
				parts[3] == "stages" && parts[4] == "findings" && parts[5] == "index.json" {
				runs[parts[2]] = f
			}
		}
		if len(runs) == 0 {
			continue
		}
		names := make([]string, 0, len(runs))
		for n := range runs {
			names = append(names, n)
		}
		sort.Strings(names)
		idxPath := runs[names[len(names)-1]]
		idxRaw, ok, err := r.show(idxPath)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var idx reviewIndex
		if err := json.Unmarshal(idxRaw, &idx); err != nil {
			slog.Warn("白盒兜底索引解析失败，跳过", "path", idxPath, "err", err.Error())
			continue
		}
		findingsDir := path.Dir(idxPath) // .../stages/findings
		for _, e := range idx.Findings {
			if e.ID == "" || seen[e.ID] {
				continue // crash 与 malfunction 索引可能重叠，按 id 去重（crash 优先）
			}
			seen[e.ID] = true
			it := store.FindingIngest{FindingKey: e.ID, Title: e.Title, ProblemType: normProblemType(e.ProblemType)}
			if it.ProblemType == "" {
				it.ProblemType = scanner
			}
			if e.File != "" {
				// 清单式 file 通常是裸文件名（相对 stages/findings/），带路径的按相对 stages/ 兜底
				cand := findingsDir + "/" + e.File
				docRaw, ok, err := r.show(cand)
				if err != nil {
					return nil, err
				}
				if !ok && strings.Contains(e.File, "/") {
					stagesDir := path.Dir(findingsDir)
					docRaw, ok, err = r.show(stagesDir + "/" + e.File)
					if err != nil {
						return nil, err
					}
				}
				if ok {
					mergeFindingDoc(&it, docRaw)
				}
			}
			if it.Raw == "" {
				it.Raw = mustJSON(e)
			}
			out = append(out, it)
		}
	}
	return out, nil
}

// mergeFindingDoc 把单条 Finding JSON 的字段并入条目（doc 字段优先），raw 存整单条。
func mergeFindingDoc(it *store.FindingIngest, docRaw []byte) {
	var doc findingDoc
	if err := json.Unmarshal(docRaw, &doc); err != nil {
		slog.Warn("单条 Finding JSON 解析失败，仅保留索引字段", "key", it.FindingKey, "err", err.Error())
		return
	}
	if doc.ID != "" {
		it.FindingKey = doc.ID
	}
	if doc.Title != "" {
		it.Title = doc.Title
	}
	if pt := normProblemType(doc.ProblemType); pt != "" {
		it.ProblemType = pt
	}
	it.ChecklistCategory = doc.ChecklistCategory
	it.File = doc.PrimaryLocation.File
	it.Line = doc.PrimaryLocation.Line
	it.Symbol = doc.PrimaryLocation.Symbol
	it.Description = doc.Description
	it.Raw = string(docRaw)
}

// normProblemType 只接受 schema 约束内的值，其他置空。
func normProblemType(s string) string {
	switch s {
	case "crash", "malfunction", "case_found":
		return s
	}
	return ""
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
