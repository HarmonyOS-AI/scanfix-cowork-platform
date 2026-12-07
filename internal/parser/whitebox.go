// 白盒问题解析：review 优先（review/current/manifest.json → runs/<id>/stages/review-findings.json
// 索引 → stages/findings/review-finding-*.json 单条），crash/malfunction/fault-analysis 各 run 的
// stages/findings/index.json 兜底（多 run 取目录名排序最后者；各扫描器按 id 去重）。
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

// reviewIndex review-findings.json / crash|malfunction|fault-analysis findings index.json 的索引结构。
type reviewIndex struct {
	Findings []struct {
		ID          string `json:"id"`
		File        string `json:"file"` // 单条 JSON 相对路径（review 相对 stages/，兜底相对 stages/findings/）
		Title       string `json:"title"`
		ProblemType string `json:"problem_type"`
	} `json:"findings"`
}

// findingDoc 单条 Finding JSON（review 单条与 crash/malfunction/fault-analysis 单条同构，后者少 _review）。
type findingDoc struct {
	ID                string `json:"id"`
	Title             string `json:"title"`
	Description       string `json:"description"`
	ActualBehavior    string `json:"actual_behavior"`
	ProblemType       string `json:"problem_type"`
	ChecklistCategory string `json:"checklist_category"`
	FaultPattern      string `json:"fault_pattern"`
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
	if err := json.Unmarshal(raw, &mf); err != nil {
		slog.Warn("白盒 review manifest 解析失败，按无 review 处理", "branch", r.branch, "err", err.Error())
		return nil, false, nil
	}
	if mf.ReviewRunID == "" {
		slog.Warn("白盒 review manifest 缺少 review_run_id，按无 review 处理", "branch", r.branch)
		return nil, false, nil
	}
	stagesDir := ".ohos-scan/review/runs/" + mf.ReviewRunID + "/stages"
	idxRaw, ok, err := r.show(stagesDir + "/review-findings.json")
	if err != nil || !ok {
		return nil, false, err
	}
	var idx reviewIndex
	if err := json.Unmarshal(idxRaw, &idx); err != nil {
		slog.Warn("白盒 review 索引 JSON 解析失败，按无 review 处理",
			"branch", r.branch, "path", stagesDir+"/review-findings.json", "err", err.Error())
		return nil, false, nil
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

// parseScanFallback 兜底：crash/、malfunction/ 与 fault-analysis/ 下各取目录名排序最后的 run 的 findings/index.json。
func parseScanFallback(r *reader) ([]store.FindingIngest, error) {
	seen := map[string]bool{}
	out := []store.FindingIngest{}
	for _, scanner := range []string{"crash", "malfunction", "fault-analysis"} {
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
			slog.Warn("白盒兜底索引解析失败，跳过", "branch", r.branch, "path", idxPath, "err", err.Error())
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
				// fault-analysis 同时包含 crash/malfunction，目录名不能作为缺省问题类型。
				it.ProblemType = normProblemType(scanner)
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
	if it.ChecklistCategory == "" {
		it.ChecklistCategory = doc.FaultPattern
	}
	it.File = doc.PrimaryLocation.File
	it.Line = doc.PrimaryLocation.Line
	it.Symbol = doc.PrimaryLocation.Symbol
	it.Description = doc.Description
	if it.Description == "" {
		it.Description = doc.ActualBehavior
	}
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

// ---------- 复核台账（review-ledger.json） ----------

// ledgerDoc review-ledger.json 顶层结构（{count, items[]}）。
type ledgerDoc struct {
	Items []ledgerItem `json:"items"`
}

// ledgerItem 一条复核处置记录（字段与 VOD-SCAN review-ledger.json 同构）。
type ledgerItem struct {
	FindingRef      string          `json:"finding_ref"`
	SourceScanner   string          `json:"source_scanner"`
	OriginalID      string          `json:"original_id"`
	OriginalTitle   string          `json:"original_title"`
	OriginalSymptom string          `json:"original_symptom"`
	Decision        string          `json:"decision"`         // retain/drop
	DecisionStage   string          `json:"decision_stage"`   // external-input = 外部输入处置
	Disposition     string          `json:"disposition"`      // covered/out_of_scope
	ProblemType     string          `json:"problem_type"`
	DecisionReason  json.RawMessage `json:"decision_reason"`  // 可能是字符串或 {status,reason} 对象
	CallerImpact    json.RawMessage `json:"caller_impact"`
	TriggerPaths    json.RawMessage `json:"trigger_paths"`
	Dedup           json.RawMessage `json:"dedup"`
}

// ledgerText 取文本字段：字符串直取，对象按 status/conclusion/reason/detail 拼，数组顿号连接
//（对齐 VOD-SCAN _gate_text 的容错口径）。
func ledgerText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil {
		for _, k := range []string{"status", "state"} {
			if v := ledgerText(m[k]); v != "" {
				for _, dk := range []string{"reason", "conclusion", "detail"} {
					if d := ledgerText(m[dk]); d != "" {
						return v + " · " + d
					}
				}
				return v
			}
		}
		for _, dk := range []string{"reason", "conclusion", "detail"} {
			if d := ledgerText(m[dk]); d != "" {
				return d
			}
		}
		return string(raw)
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		parts := make([]string, 0, len(arr))
		for _, it := range arr {
			if t := ledgerText(it); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "、")
	}
	return ""
}

// ledgerDedupText 去重关系文本：duplicate → target · reason（对齐 VOD-SCAN _dedup_text）。
func ledgerDedupText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return ledgerText(raw)
	}
	action := ledgerText(m["action"])
	target := ledgerText(m["duplicate_of"])
	reason := ledgerText(m["reason"])
	head := action
	if action == "duplicate" && target != "" {
		head = "duplicate → " + target
	}
	if reason != "" {
		if head != "" {
			return head + " · " + reason
		}
		return reason
	}
	return head
}

// ParseReviewLedger 解析复核台账（review/current/manifest.json → runs/<id>/stages/review-ledger.json）。
// 无 review 产物或台账缺失返回空切片（老批次没有台账属正常）。
func ParseReviewLedger(r *reader) ([]store.LedgerIngest, error) {
	raw, ok, err := r.show(".ohos-scan/review/current/manifest.json")
	if err != nil || !ok {
		return nil, err
	}
	var mf reviewManifest
	if err := json.Unmarshal(raw, &mf); err != nil || mf.ReviewRunID == "" {
		return nil, nil
	}
	lgRaw, ok, err := r.show(".ohos-scan/review/runs/" + mf.ReviewRunID + "/stages/review-ledger.json")
	if err != nil || !ok {
		return nil, err
	}
	var doc ledgerDoc
	if err := json.Unmarshal(lgRaw, &doc); err != nil {
		slog.Warn("复核台账解析失败，跳过", "err", err.Error())
		return nil, nil
	}
	out := make([]store.LedgerIngest, 0, len(doc.Items))
	for _, it := range doc.Items {
		if it.FindingRef == "" {
			continue
		}
		row := store.LedgerIngest{
			FindingRef:      it.FindingRef,
			SourceScanner:   it.SourceScanner,
			OriginalID:      it.OriginalID,
			OriginalTitle:   it.OriginalTitle,
			OriginalSymptom: it.OriginalSymptom,
			Decision:        it.Decision,
			ProblemType:     it.ProblemType,
			DecisionReason:  ledgerText(it.DecisionReason),
			DedupText:       ledgerDedupText(it.Dedup),
		}
		if it.DecisionStage == "external-input" {
			row.Disposition = it.Disposition
		}
		if len(it.CallerImpact) > 0 && string(it.CallerImpact) != "null" {
			row.CallerImpact = string(it.CallerImpact)
		}
		if len(it.TriggerPaths) > 0 && string(it.TriggerPaths) != "null" {
			row.TriggerPaths = string(it.TriggerPaths)
		}
		out = append(out, row)
	}
	return out, nil
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
