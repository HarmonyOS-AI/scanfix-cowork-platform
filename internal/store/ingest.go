// 产物解析入库：四类条目 + 验证测试集的自然键 upsert。
// 约定：人工确认列（dev_*/test_*）与人工关联（case_issue_links）一律保留不覆盖；
// 白盒问题产物内容变化且已有任一人工确认时置 needs_review=1（未确认则静默更新）；
// 被收敛软删的行同 key 再现时复活旧行（deleted_at 置空，id/确认列/人工关联不动，不另插新行）；
// 解析为空集且存量 >0 时跳过收敛（疑似产物损坏/缺失，防误删，见 pruneGuarded）。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
)

// pruneMissingKeys 收敛软删（与 UpsertTestSuite「文件中消失的用例软删」同口径）：
// batch 下自然键不在本次解析集内的存量条目软删，保证库里只保留当前产物有效集合（2026-10-16 起，
// 解决 review/crash 通道切换后旧键残留并集的问题）。keepWhere 为额外保留条件（白盒问题排除
// case_found 转出问题——人工产物不归产物收敛管）。表名/列名仅接受代码内字面量。
func pruneMissingKeys(ctx context.Context, tx *sql.Tx, table, keyCol, batchID string, keys []string, keepWhere string) error {
	q := `UPDATE ` + table + ` SET deleted_at=strftime('%s','now') WHERE batch_id=? AND deleted_at IS NULL`
	args := []any{batchID}
	if keepWhere != "" {
		q += ` AND NOT (` + keepWhere + `)`
	}
	// 用 json_each 传自然键集合替代逐个 ? 占位符：不受 SQLite 单语句变量上限约束；
	// keys 为空时 '[]' 的 NOT IN 恒真，行为与原先不拼 NOT IN 一致（软删全部存活行）。
	q += ` AND ` + keyCol + ` NOT IN (SELECT value FROM json_each(?))`
	args = append(args, mustJSONStrings(keys))
	_, err := tx.ExecContext(ctx, q, args...)
	return err
}

// ErrBatchDeleted 批次在入库事务开始时已被软删：调用方应立即终止本批后续派生写入。
var ErrBatchDeleted = errors.New("批次已删除")

// batchAliveTx 批次仍存活才允许入库：防同步途中管理员删批后，入库事务又把子表行复活/新增到已删批次下。
func batchAliveTx(ctx context.Context, tx *sql.Tx, batchID string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM scan_batches WHERE id=? AND deleted_at IS NULL`, batchID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// aliveCount 批次内存活条目数（keepWhere 与 pruneMissingKeys 同口径排除；表名仅接受代码内字面量）。
func aliveCount(ctx context.Context, tx *sql.Tx, table, batchID, keepWhere string) (int, error) {
	q := `SELECT COUNT(*) FROM ` + table + ` WHERE batch_id=? AND deleted_at IS NULL`
	if keepWhere != "" {
		q += ` AND NOT (` + keepWhere + `)`
	}
	var n int
	if err := tx.QueryRowContext(ctx, q, batchID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// pruneGuarded 空集收敛守卫：解析器无法区分「产物真没有」与「产物损坏/没解析出来」，
// 本次解析为空集但存量存活条目 >0 时疑似产物损坏/缺失，跳过收敛（只 upsert 不 prune）并告警，
// 宁可暂时保留旧数据也不因解析空集误删人工成果；存量为 0 时收敛本就无操作，走原路径。
// kind 为类别名（仅用于日志）。表名/列名仅接受代码内字面量。
func pruneGuarded(ctx context.Context, tx *sql.Tx, table, keyCol, batchID, kind string, keys []string, keepWhere string) error {
	if len(keys) > 0 {
		return pruneMissingKeys(ctx, tx, table, keyCol, batchID, keys, keepWhere)
	}
	alive, err := aliveCount(ctx, tx, table, batchID, keepWhere)
	if err != nil {
		return err
	}
	if alive > 0 {
		slog.Warn("解析为空但存量条目未清空，疑似产物损坏/缺失，跳过收敛",
			"batch_id", batchID, "类别", kind, "存量", alive)
		return nil
	}
	return pruneMissingKeys(ctx, tx, table, keyCol, batchID, keys, keepWhere)
}

// FindingIngest 一条待入库白盒问题（解析器输出）。
type FindingIngest struct {
	FindingKey        string
	Title             string
	ProblemType       string // crash/malfunction/case_found，其他值置空
	ChecklistCategory string
	File              string
	Line              int
	Symbol            string
	Description       string
	Raw               string
}

// DemoIngest 一条待入库白盒 Bug Demo 用例。FindingID 为已解析的 whitebox_findings.id（可空）。
type DemoIngest struct {
	CaseKey       string
	FindingID     string
	Title         string
	CompileStatus string
	HapPath       string
	Raw           string
}

// BlackboxIngest 一条待入库黑盒用例。
type BlackboxIngest struct {
	CaseKey           string
	ModuleCode        string
	ModuleName        string
	Title             string
	Level             string
	AssertionStrength string
	TestSteps         string // JSON 串
	ExpectedResult    string
	DemoCompileStatus string
	Raw               string
}

// GrayboxIngest 一条待入库灰盒用例。
type GrayboxIngest struct {
	CaseKey   string
	ClassCode string
	Title     string
	Raw       string
}

// LedgerIngest 一条待入库复核台账（review-ledger.json 单条，纯产物无人工列）。
type LedgerIngest struct {
	FindingRef      string
	SourceScanner   string
	OriginalID      string
	OriginalTitle   string
	OriginalSymptom string
	Decision        string // retain/drop
	Disposition     string // 外部输入处置：covered/out_of_scope
	ProblemType     string
	DecisionReason  string
	CallerImpact    string // JSON
	TriggerPaths    string // JSON
	DedupText       string
}

// ReportIngest 一条待入库批次报告（md 原文）。
type ReportIngest struct {
	Kind    string
	Title   string
	Content string
}

// ReportMeta 报告清单项（API 输出，不含正文）。
type ReportMeta struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Size  int    `json:"size"`
}

// UpsertReports 按 (batch_id,kind) 自然键 upsert 批次报告（单事务；纯产物全列覆盖；
// 本批缺失的报告种类软删——产物消失则页面不再展示）。
func (s *Store) UpsertReports(ctx context.Context, batchID string, items []ReportIngest) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if ok, err := batchAliveTx(ctx, tx, batchID); err != nil {
		return err
	} else if !ok {
		return ErrBatchDeleted
	}
	seen := map[string]bool{}
	for _, it := range items {
		if it.Kind == "" {
			continue
		}
		seen[it.Kind] = true
		var id, curTitle, curContent string
		err := tx.QueryRowContext(ctx, `
			SELECT id,COALESCE(title,''),COALESCE(content,'') FROM batch_reports
			WHERE batch_id=? AND kind=? AND deleted_at IS NULL`, batchID, it.Kind).Scan(&id, &curTitle, &curContent)
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO batch_reports(id,batch_id,kind,title,content) VALUES(?,?,?,?,?)`,
				newID(), batchID, it.Kind, it.Title, it.Content); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if curTitle == it.Title && curContent == it.Content {
			continue // 活行且内容未变化
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE batch_reports SET title=?,content=? WHERE id=?`, it.Title, it.Content, id); err != nil {
			return err
		}
	}
	// 本批没有的报告种类软删（重扫后产物结构变化的收敛）
	if _, err := tx.ExecContext(ctx, `
		UPDATE batch_reports SET deleted_at=strftime('%s','now')
		WHERE batch_id=? AND deleted_at IS NULL AND kind NOT IN (SELECT value FROM json_each(?))`,
		batchID, mustJSONKeys(seen)); err != nil {
		return err
	}
	return tx.Commit()
}

// mustJSONKeys 集合转 JSON 数组（kind 白名单值，无注入风险）。
func mustJSONKeys(m map[string]bool) string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	b, _ := json.Marshal(ks)
	return string(b)
}

// mustJSONStrings 自然键切片转 JSON 数组（供 prune 的 json_each 使用；nil 归一为 []）。
func mustJSONStrings(keys []string) string {
	if keys == nil {
		keys = []string{}
	}
	b, _ := json.Marshal(keys)
	return string(b)
}

// ListReports 批次报告清单（不含正文）。排序与四渠道 tab 一致：白盒 Demo → 黑盒（分析/评审）→ 灰盒。
func (s *Store) ListReports(ctx context.Context, batchID string) ([]ReportMeta, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT kind,title,length(CAST(content AS BLOB)) FROM batch_reports
		WHERE batch_id=? AND deleted_at IS NULL
		ORDER BY CASE kind WHEN 'demo_gen' THEN 1 WHEN 'test_analysis' THEN 2 WHEN 'case_review' THEN 3 WHEN 'graybox' THEN 4 ELSE 5 END`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReportMeta{}
	for rows.Next() {
		var m ReportMeta
		if err := rows.Scan(&m.Kind, &m.Title, &m.Size); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetReport 单份报告正文（不存在返回 nil, nil）。
func (s *Store) GetReport(ctx context.Context, batchID, kind string) (*ReportMeta, string, error) {
	var m ReportMeta
	var content string
	err := s.DB.QueryRowContext(ctx, `
		SELECT kind,title,content FROM batch_reports WHERE batch_id=? AND kind=? AND deleted_at IS NULL`,
		batchID, kind).Scan(&m.Kind, &m.Title, &content)
	if err == sql.ErrNoRows {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	m.Size = len(content)
	return &m, content, nil
}

// LedgerEntry 复核台账行（API 输出）。
type LedgerEntry struct {
	ID              string `json:"id"`
	FindingRef      string `json:"finding_ref"`
	SourceScanner   string `json:"source_scanner"`
	OriginalID      string `json:"original_id"`
	OriginalTitle   string `json:"original_title"`
	OriginalSymptom string `json:"original_symptom"`
	Decision        string `json:"decision"`
	Disposition     string `json:"disposition"`
	ProblemType     string `json:"problem_type"`
	DecisionReason  string `json:"decision_reason"`
	CallerImpact    string `json:"caller_impact"` // JSON 串，前端解析
	TriggerPaths    string `json:"trigger_paths"` // JSON 串，前端解析
	DedupText       string `json:"dedup_text"`
}

// UpsertReviewLedger 按 (batch_id,finding_ref) 自然键 upsert 复核台账（单事务，全列覆盖——无人工列）。
func (s *Store) UpsertReviewLedger(ctx context.Context, batchID string, items []LedgerIngest) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if ok, err := batchAliveTx(ctx, tx, batchID); err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrBatchDeleted
	}
	n := 0
	for _, it := range items {
		if it.FindingRef == "" {
			continue
		}
		var id, ss, oid, ot, os, dec, disp, pt, dr, ci, tp, dd string
		err := tx.QueryRowContext(ctx, `
			SELECT id,COALESCE(source_scanner,''),COALESCE(original_id,''),COALESCE(original_title,''),
			       COALESCE(original_symptom,''),COALESCE(decision,''),COALESCE(disposition,''),
			       COALESCE(problem_type,''),COALESCE(decision_reason,''),COALESCE(caller_impact,''),
			       COALESCE(trigger_paths,''),COALESCE(dedup_text,'')
			FROM whitebox_review_ledger WHERE batch_id=? AND finding_ref=? AND deleted_at IS NULL`,
			batchID, it.FindingRef).
			Scan(&id, &ss, &oid, &ot, &os, &dec, &disp, &pt, &dr, &ci, &tp, &dd)
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO whitebox_review_ledger(id,batch_id,finding_ref,source_scanner,original_id,original_title,
					original_symptom,decision,disposition,problem_type,decision_reason,caller_impact,trigger_paths,dedup_text)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				newID(), batchID, it.FindingRef, nz(it.SourceScanner), nz(it.OriginalID), nz(it.OriginalTitle),
				nz(it.OriginalSymptom), nz(it.Decision), nz(it.Disposition), nz(it.ProblemType), nz(it.DecisionReason),
				nz(it.CallerImpact), nz(it.TriggerPaths), nz(it.DedupText)); err != nil {
				return 0, err
			}
			n++
			continue
		}
		if err != nil {
			return 0, err
		}
		if ss == it.SourceScanner && oid == it.OriginalID && ot == it.OriginalTitle && os == it.OriginalSymptom &&
			dec == it.Decision && disp == it.Disposition && pt == it.ProblemType && dr == it.DecisionReason &&
			ci == it.CallerImpact && tp == it.TriggerPaths && dd == it.DedupText {
			continue // 活行内容未变化
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE whitebox_review_ledger SET source_scanner=?,original_id=?,original_title=?,original_symptom=?,
				decision=?,disposition=?,problem_type=?,decision_reason=?,caller_impact=?,trigger_paths=?,dedup_text=?
			WHERE id=?`,
			nz(it.SourceScanner), nz(it.OriginalID), nz(it.OriginalTitle), nz(it.OriginalSymptom),
			nz(it.Decision), nz(it.Disposition), nz(it.ProblemType), nz(it.DecisionReason),
			nz(it.CallerImpact), nz(it.TriggerPaths), nz(it.DedupText), id); err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit()
}

// ListReviewLedger 批次的复核台账（按 finding_ref 排序）。
func (s *Store) ListReviewLedger(ctx context.Context, batchID string) ([]LedgerEntry, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id,finding_ref,COALESCE(source_scanner,''),COALESCE(original_id,''),COALESCE(original_title,''),
			COALESCE(original_symptom,''),COALESCE(decision,''),COALESCE(disposition,''),COALESCE(problem_type,''),
			COALESCE(decision_reason,''),COALESCE(caller_impact,''),COALESCE(trigger_paths,''),COALESCE(dedup_text,'')
		FROM whitebox_review_ledger WHERE batch_id=? AND deleted_at IS NULL ORDER BY finding_ref`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LedgerEntry{}
	for rows.Next() {
		var e LedgerEntry
		if err := rows.Scan(&e.ID, &e.FindingRef, &e.SourceScanner, &e.OriginalID, &e.OriginalTitle,
			&e.OriginalSymptom, &e.Decision, &e.Disposition, &e.ProblemType, &e.DecisionReason,
			&e.CallerImpact, &e.TriggerPaths, &e.DedupText); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// TestSuiteCaseIngest 一条待入库验证测试集用例。
type TestSuiteCaseIngest struct {
	CaseKey string
	Title   string
	Related string // JSON 数组
	Raw     string // 含 unmatched_related（如有）
}

// UpsertFindings 按 (batch_id,finding_key) 自然键 upsert 白盒问题并收敛（单事务原子完成）。
// 活行内容无变化时不执行 UPDATE（避免触发器/索引重写与无意义写锁）；软删行复活并保留人工列。
func (s *Store) UpsertFindings(ctx context.Context, batchID string, items []FindingIngest) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if ok, err := batchAliveTx(ctx, tx, batchID); err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrBatchDeleted // 同步途中批次已删：返回哨兵错误终止本轮解析
	}
	n := 0
	keys := make([]string, 0, len(items))
	for _, it := range items {
		if it.FindingKey == "" {
			continue
		}
		keys = append(keys, it.FindingKey)
		if it.Title == "" {
			it.Title = it.FindingKey
		}
		var id, title, ptype, cat, file, symbol, desc, raw string
		var line int
		var deletedAt any
		// 自然键不限存活（依赖 idx_*_lookup 非部分索引）：软删行同 key 再现时复活旧行，
		// 保 id/确认列/人工关联，不再 INSERT 新行。活行优先，其次最早删行。
		err := tx.QueryRowContext(ctx, `
			SELECT id,COALESCE(title,''),COALESCE(problem_type,''),COALESCE(checklist_category,''),
			       COALESCE(file,''),COALESCE(line,0),COALESCE(symbol,''),COALESCE(description,''),COALESCE(raw,''),deleted_at
			FROM whitebox_findings WHERE batch_id=? AND finding_key=?
			ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`,
			batchID, it.FindingKey).
			Scan(&id, &title, &ptype, &cat, &file, &line, &symbol, &desc, &raw, &deletedAt)
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO whitebox_findings(id,batch_id,finding_key,title,problem_type,checklist_category,file,line,symbol,description,raw)
				VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
				newID(), batchID, it.FindingKey, it.Title, nz(it.ProblemType), nz(it.ChecklistCategory),
				nz(it.File), nzi(it.Line), nz(it.Symbol), nz(it.Description), nz(it.Raw)); err != nil {
				return 0, err
			}
			n++
			continue
		}
		if err != nil {
			return 0, err
		}
		if deletedAt == nil && title == it.Title && ptype == it.ProblemType && cat == it.ChecklistCategory &&
			file == it.File && line == it.Line && symbol == it.Symbol && desc == it.Description && raw == it.Raw {
			continue // 活行且内容无变化：跳过写
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE whitebox_findings SET title=?,problem_type=?,checklist_category=?,file=?,line=?,symbol=?,description=?,raw=?,
				deleted_at=NULL,
				needs_review=CASE WHEN dev_confirmed_at IS NOT NULL OR test_confirmed_at IS NOT NULL THEN 1 ELSE needs_review END
			WHERE id=?`,
			it.Title, nz(it.ProblemType), nz(it.ChecklistCategory), nz(it.File), nzi(it.Line),
			nz(it.Symbol), nz(it.Description), nz(it.Raw), id); err != nil {
			return 0, err
		}
		if deletedAt != nil {
			slog.Info("软删条目复活", "batch_id", batchID, "类别", "whitebox_finding", "key", it.FindingKey)
		}
		n++
	}
	if err := pruneGuarded(ctx, tx, "whitebox_findings", "finding_key", batchID, "whitebox_finding", keys, "COALESCE(problem_type,'')='case_found'"); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// UpsertDemos 按 (batch_id,case_key) 自然键 upsert 白盒 Demo 并收敛（单事务原子完成；仅更新产物列，人工列保留）。
func (s *Store) UpsertDemos(ctx context.Context, batchID string, items []DemoIngest) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if ok, err := batchAliveTx(ctx, tx, batchID); err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrBatchDeleted
	}
	n := 0
	keys := make([]string, 0, len(items))
	for _, it := range items {
		if it.CaseKey == "" {
			continue
		}
		keys = append(keys, it.CaseKey)
		var id, fid, title, cs, hap, raw string
		var deletedAt any
		err := tx.QueryRowContext(ctx,
			`SELECT id,COALESCE(finding_id,''),COALESCE(title,''),COALESCE(compile_status,''),COALESCE(hap_path,''),COALESCE(raw,''),deleted_at
			 FROM whitebox_demos WHERE batch_id=? AND case_key=?
			 ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`,
			batchID, it.CaseKey).Scan(&id, &fid, &title, &cs, &hap, &raw, &deletedAt)
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO whitebox_demos(id,batch_id,case_key,finding_id,title,compile_status,hap_path,raw)
				VALUES(?,?,?,?,?,?,?,?)`,
				newID(), batchID, it.CaseKey, nz(it.FindingID), nz(it.Title),
				nz(it.CompileStatus), nz(it.HapPath), nz(it.Raw)); err != nil {
				return 0, err
			}
			n++
			continue
		}
		if err != nil {
			return 0, err
		}
		if deletedAt == nil && fid == it.FindingID && title == it.Title && cs == it.CompileStatus && hap == it.HapPath && raw == it.Raw {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE whitebox_demos SET finding_id=?,title=?,compile_status=?,hap_path=?,raw=?,deleted_at=NULL WHERE id=?`,
			nz(it.FindingID), nz(it.Title), nz(it.CompileStatus), nz(it.HapPath), nz(it.Raw), id); err != nil {
			return 0, err
		}
		if deletedAt != nil {
			slog.Info("软删条目复活", "batch_id", batchID, "类别", "whitebox_demo", "key", it.CaseKey)
		}
		n++
	}
	if err := pruneGuarded(ctx, tx, "whitebox_demos", "case_key", batchID, "whitebox_demo", keys, ""); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// UpsertBlackboxCases 按 (batch_id,case_key) 自然键 upsert 黑盒用例并收敛（单事务原子完成；仅更新产物列）。
func (s *Store) UpsertBlackboxCases(ctx context.Context, batchID string, items []BlackboxIngest) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if ok, err := batchAliveTx(ctx, tx, batchID); err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrBatchDeleted
	}
	n := 0
	keys := make([]string, 0, len(items))
	for _, it := range items {
		if it.CaseKey == "" {
			continue
		}
		keys = append(keys, it.CaseKey)
		if it.Title == "" {
			it.Title = it.CaseKey
		}
		var id, mc, mn, title, lv, as, steps, exp, cs, raw string
		var deletedAt any
		err := tx.QueryRowContext(ctx,
			`SELECT id,COALESCE(module_code,''),COALESCE(module_name,''),COALESCE(title,''),COALESCE(level,''),
			        COALESCE(assertion_strength,''),COALESCE(test_steps,''),COALESCE(expected_result,''),
			        COALESCE(demo_compile_status,''),COALESCE(raw,''),deleted_at
			 FROM blackbox_cases WHERE batch_id=? AND case_key=?
			 ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`,
			batchID, it.CaseKey).Scan(&id, &mc, &mn, &title, &lv, &as, &steps, &exp, &cs, &raw, &deletedAt)
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO blackbox_cases(id,batch_id,case_key,module_code,module_name,title,level,assertion_strength,test_steps,expected_result,demo_compile_status,raw)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
				newID(), batchID, it.CaseKey, nz(it.ModuleCode), nz(it.ModuleName), it.Title,
				nz(it.Level), nz(it.AssertionStrength), nz(it.TestSteps), nz(it.ExpectedResult),
				nz(it.DemoCompileStatus), nz(it.Raw)); err != nil {
				return 0, err
			}
			n++
			continue
		}
		if err != nil {
			return 0, err
		}
		if deletedAt == nil && mc == it.ModuleCode && mn == it.ModuleName && title == it.Title && lv == it.Level &&
			as == it.AssertionStrength && steps == it.TestSteps && exp == it.ExpectedResult && cs == it.DemoCompileStatus && raw == it.Raw {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE blackbox_cases SET module_code=?,module_name=?,title=?,level=?,assertion_strength=?,test_steps=?,expected_result=?,demo_compile_status=?,raw=?,deleted_at=NULL WHERE id=?`,
			nz(it.ModuleCode), nz(it.ModuleName), it.Title, nz(it.Level), nz(it.AssertionStrength),
			nz(it.TestSteps), nz(it.ExpectedResult), nz(it.DemoCompileStatus), nz(it.Raw), id); err != nil {
			return 0, err
		}
		if deletedAt != nil {
			slog.Info("软删条目复活", "batch_id", batchID, "类别", "blackbox_case", "key", it.CaseKey)
		}
		n++
	}
	if err := pruneGuarded(ctx, tx, "blackbox_cases", "case_key", batchID, "blackbox_case", keys, ""); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// UpsertGrayboxCases 按 (batch_id,case_key) 自然键 upsert 灰盒用例并收敛（单事务原子完成；仅更新产物列）。
func (s *Store) UpsertGrayboxCases(ctx context.Context, batchID string, items []GrayboxIngest) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if ok, err := batchAliveTx(ctx, tx, batchID); err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrBatchDeleted
	}
	n := 0
	keys := make([]string, 0, len(items))
	for _, it := range items {
		if it.CaseKey == "" {
			continue
		}
		keys = append(keys, it.CaseKey)
		var id, cc, title, raw string
		var deletedAt any
		err := tx.QueryRowContext(ctx,
			`SELECT id,COALESCE(class_code,''),COALESCE(title,''),COALESCE(raw,''),deleted_at
			 FROM graybox_cases WHERE batch_id=? AND case_key=?
			 ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`,
			batchID, it.CaseKey).Scan(&id, &cc, &title, &raw, &deletedAt)
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO graybox_cases(id,batch_id,case_key,class_code,title,raw) VALUES(?,?,?,?,?,?)`,
				newID(), batchID, it.CaseKey, nz(it.ClassCode), nz(it.Title), nz(it.Raw)); err != nil {
				return 0, err
			}
			n++
			continue
		}
		if err != nil {
			return 0, err
		}
		if deletedAt == nil && cc == it.ClassCode && title == it.Title && raw == it.Raw {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE graybox_cases SET class_code=?,title=?,raw=?,deleted_at=NULL WHERE id=?`,
			nz(it.ClassCode), nz(it.Title), nz(it.Raw), id); err != nil {
			return 0, err
		}
		if deletedAt != nil {
			slog.Info("软删条目复活", "batch_id", batchID, "类别", "graybox_case", "key", it.CaseKey)
		}
		n++
	}
	if err := pruneGuarded(ctx, tx, "graybox_cases", "case_key", batchID, "graybox_case", keys, ""); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// UpsertTestSuite 按 (batch_id,path) upsert 测试集 + 按 (suite_id,case_key) upsert 用例（单事务）。
// 文件中消失的用例软删；人工验证列（dev_*/test_*）保留。
func (s *Store) UpsertTestSuite(ctx context.Context, batchID, path, commitSHA string, cases []TestSuiteCaseIngest) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if ok, err := batchAliveTx(ctx, tx, batchID); err != nil {
		return 0, err
	} else if !ok {
		return 0, ErrBatchDeleted
	}
	var suiteID string
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM test_suites WHERE batch_id=? AND path=? AND deleted_at IS NULL`, batchID, path).Scan(&suiteID)
	if err == sql.ErrNoRows {
		suiteID = newID()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO test_suites(id,batch_id,path,commit_sha,parsed_at) VALUES(?,?,?,?,strftime('%s','now'))`,
			suiteID, batchID, path, nz(commitSHA)); err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	} else {
		// parsed_at 前端展示为「解析于」，每轮解析照常刷新（仅 1 行，开销可忽略）
		if _, err := tx.ExecContext(ctx, `
			UPDATE test_suites SET commit_sha=?,parsed_at=strftime('%s','now') WHERE id=?`,
			nz(commitSHA), suiteID); err != nil {
			return 0, err
		}
	}

	n := 0
	seen := make([]string, 0, len(cases))
	for _, it := range cases {
		if it.CaseKey == "" {
			continue
		}
		seen = append(seen, it.CaseKey)
		var id, title, related, raw string
		var deletedAt any
		err := tx.QueryRowContext(ctx,
			`SELECT id,COALESCE(title,''),COALESCE(related,''),COALESCE(raw,''),deleted_at
			 FROM test_suite_cases WHERE suite_id=? AND case_key=?
			 ORDER BY deleted_at IS NOT NULL, rowid LIMIT 1`,
			suiteID, it.CaseKey).Scan(&id, &title, &related, &raw, &deletedAt)
		if err == sql.ErrNoRows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO test_suite_cases(id,suite_id,case_key,title,related,raw) VALUES(?,?,?,?,?,?)`,
				newID(), suiteID, it.CaseKey, nz(it.Title), nz(it.Related), nz(it.Raw)); err != nil {
				return n, err
			}
			n++
			continue
		}
		if err != nil {
			return n, err
		}
		if deletedAt == nil && title == it.Title && related == it.Related && raw == it.Raw {
			continue // 活行且内容未变化
		}
		// 命中已软删行则复活（人工验证列天然保留，不随软删丢失）
		if _, err := tx.ExecContext(ctx, `
			UPDATE test_suite_cases SET title=?,related=?,raw=?,deleted_at=NULL WHERE id=?`,
			nz(it.Title), nz(it.Related), nz(it.Raw), id); err != nil {
			return 0, err
		}
		n++
	}

	// 文件中消失的用例软删（json_each 传集合，避免大集合超出 SQLite 变量上限）
	if _, err := tx.ExecContext(ctx, `
		UPDATE test_suite_cases SET deleted_at=strftime('%s','now')
		WHERE suite_id=? AND deleted_at IS NULL AND case_key NOT IN (SELECT value FROM json_each(?))`,
		suiteID, mustJSONStrings(seen)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return n, err
	}
	return n, nil
}

// FindingIDMap 返回批次内白盒问题 finding_key → id 映射（供 Demo 关联解析）。
func (s *Store) FindingIDMap(ctx context.Context, batchID string) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT finding_key,id FROM whitebox_findings WHERE batch_id=? AND deleted_at IS NULL`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, id string
		if err := rows.Scan(&k, &id); err != nil {
			return nil, err
		}
		out[k] = id
	}
	return out, rows.Err()
}

// ItemKeySet 返回批次内四类条目的 key 全集（finding_key + 三表 case_key，供测试集 related 匹配）。
func (s *Store) ItemKeySet(ctx context.Context, batchID string) (map[string]bool, error) {
	out := map[string]bool{}
	queries := []string{
		`SELECT finding_key FROM whitebox_findings WHERE batch_id=? AND deleted_at IS NULL`,
		`SELECT case_key FROM whitebox_demos WHERE batch_id=? AND deleted_at IS NULL`,
		`SELECT case_key FROM blackbox_cases WHERE batch_id=? AND deleted_at IS NULL`,
		`SELECT case_key FROM graybox_cases WHERE batch_id=? AND deleted_at IS NULL`,
	}
	for _, q := range queries {
		rows, err := s.DB.QueryContext(ctx, q, batchID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return nil, err
			}
			out[k] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}
