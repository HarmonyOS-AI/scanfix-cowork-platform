// AI 预审支撑：候选清单（含相关度字段）、预审结果与 AI 关联落库。
package store

import (
	"context"
	"encoding/json"
	"fmt"
)

// PrecheckCandidate 预审候选条目（key+标题+相关度匹配字段）。
type PrecheckCandidate struct {
	TargetType string `json:"target_type"`
	ID         string `json:"id"`
	Key        string `json:"key"`
	Title      string `json:"title"`
	Hint       string `json:"hint"` // 相关度匹配用：file:line / 模块 / 类
}

// PrecheckCandidates 该库未闭环四类条目（预审 prompt 输入，规模由调用方控制）。
func (s *Store) PrecheckCandidates(ctx context.Context, libraryID string) ([]PrecheckCandidate, error) {
	out := []PrecheckCandidate{}
	queries := []struct {
		typ, q string
	}{
		{"whitebox_finding", `SELECT f.id,f.finding_key,f.title,(COALESCE(f.file,'')||':'||COALESCE(f.line,0)) FROM whitebox_findings f
			JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
			WHERE b.library_id=? AND f.deleted_at IS NULL
			  AND COALESCE(f.dev_verdict,'')<>'非问题' ORDER BY f.finding_key`},
		{"whitebox_demo", `SELECT t.id,t.case_key,COALESCE(t.title,''),COALESCE(f.file,'') FROM whitebox_demos t
			JOIN scan_batches b ON b.id=t.batch_id AND b.deleted_at IS NULL
			LEFT JOIN whitebox_findings f ON f.id=t.finding_id
			WHERE b.library_id=? AND t.deleted_at IS NULL ORDER BY t.case_key`},
		{"blackbox_case", `SELECT t.id,t.case_key,t.title,(COALESCE(t.module_code,'')||' '||COALESCE(t.module_name,'')) FROM blackbox_cases t
			JOIN scan_batches b ON b.id=t.batch_id AND b.deleted_at IS NULL
			WHERE b.library_id=? AND t.deleted_at IS NULL ORDER BY t.case_key`},
		{"graybox_case", `SELECT t.id,t.case_key,COALESCE(t.title,''),COALESCE(t.class_code,'') FROM graybox_cases t
			JOIN scan_batches b ON b.id=t.batch_id AND b.deleted_at IS NULL
			WHERE b.library_id=? AND t.deleted_at IS NULL ORDER BY t.case_key`},
	}
	for _, q := range queries {
		rows, err := s.DB.QueryContext(ctx, q.q, libraryID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c PrecheckCandidate
			if err := rows.Scan(&c.ID, &c.Key, &c.Title, &c.Hint); err != nil {
				rows.Close()
				return nil, err
			}
			c.TargetType = q.typ
			out = append(out, c)
		}
		rows.Close()
	}
	return out, nil
}

// SetGroupPrecheck 写预审状态与结果（status: pending|done|failed）。
func (s *Store) SetGroupPrecheck(ctx context.Context, groupID, status string, result any) error {
	var resultStr *string
	if result != nil {
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		rs := string(b)
		resultStr = &rs
	}
	_, err := s.DB.ExecContext(ctx, `
		UPDATE fix_groups SET ai_precheck_status=?, ai_precheck_result=?, ai_precheck_at=CASE WHEN ?='done' OR ?='failed' THEN strftime('%s','now') ELSE ai_precheck_at END
		WHERE id=? AND deleted_at IS NULL`, status, resultStr, status, status, groupID)
	return err
}

// AILink AI 预审返回的一条关联。
type AILink struct {
	TargetType string  `json:"target_type"`
	TargetKey  string  `json:"target_key"`
	Confidence float64 `json:"confidence"`
	Reason     string  `json:"reason"`
}

// ReplaceAILinks 重写组的 AI 预审关联（组级、source=ai；幂等：先清旧 AI 行）。
// 开发已确认的组直接丢弃迟到的 AI 结果（防 AI 行与 dev 行混杂，语义混乱）。
// 已确认复查必须在事务内（2026-10-23 评审修复 TOCTOU）：_txlock=immediate 下 BEGIN 即持写锁，
// 事务外先查再写会让「确认」与「AI 落库」并发时写进已确认组。
// keys 解析不到的目标跳过（记入返回的 unmatched）。
func (s *Store) ReplaceAILinks(ctx context.Context, groupID string, links []AILink, idOf func(targetType, key string) (string, bool)) (unmatched []string, err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var confirmedAt any
	if err := tx.QueryRowContext(ctx,
		`SELECT dev_confirmed_at FROM fix_groups WHERE id=? AND deleted_at IS NULL`, groupID).Scan(&confirmedAt); err != nil {
		return nil, err
	}
	if confirmedAt != nil {
		return nil, nil // 组已确认，丢弃迟到的 AI 结果（defer 回滚）
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM fix_links WHERE owner_type='group' AND owner_id=? AND source='ai'`, groupID); err != nil {
		return nil, err
	}
	for _, l := range links {
		tid, ok := idOf(l.TargetType, l.TargetKey)
		if !ok {
			unmatched = append(unmatched, l.TargetType+":"+l.TargetKey)
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO fix_links(id,owner_type,owner_id,target_type,target_id,source,confidence)
			VALUES(?,?,?,?,?,'ai',?)`,
			newID(), "group", groupID, l.TargetType, tid, l.Confidence); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return unmatched, nil
}

// SetGroupPrecheckPending 标记组进入预审排队。
func (s *Store) SetGroupPrecheckPending(ctx context.Context, groupID string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE fix_groups SET ai_precheck_status='pending' WHERE id=? AND deleted_at IS NULL`, groupID)
	return err
}

// ErrGroupNotFound 组不存在（预审时可能已被删除）。
var ErrGroupNotFound = fmt.Errorf("修复组不存在")

// ResetStalePrechecks 启动时重置卡死的 pending（预审队列在内存，重启后永远等不到 fire）。
func (s *Store) ResetStalePrechecks(ctx context.Context) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE fix_groups SET ai_precheck_status='failed',
			ai_precheck_result='{"error":"服务重启导致预审中断，请重试"}'
		WHERE ai_precheck_status='pending' AND deleted_at IS NULL`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListPrecheckRetryable 可重试预审的组（failed 或从未预审的非空组；PR 组无 commit 行，按 source='pr' 放行）。
func (s *Store) ListPrecheckRetryable(ctx context.Context) ([]FixGroup, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT g.id FROM fix_groups g
		WHERE g.deleted_at IS NULL
		  AND (g.ai_precheck_status='failed' OR g.ai_precheck_status IS NULL OR g.ai_precheck_status='')
		  AND (g.source='pr' OR EXISTS(SELECT 1 FROM fix_commits c WHERE c.fix_group_id=g.id AND c.deleted_at IS NULL))
		ORDER BY g.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FixGroup{}
	for rows.Next() {
		var g FixGroup
		if err := rows.Scan(&g.ID); err != nil {
			return nil, err
		}
		full, err := s.GetFixGroup(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		if full != nil {
			out = append(out, *full)
		}
	}
	return out, nil
}
