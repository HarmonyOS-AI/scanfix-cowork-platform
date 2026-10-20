// AI 同修复并组判定缓存（迁移 0032 ai_merge_verdicts）：pair 按 group id 字典序归一，
// pair_state 存双方 updated_at 拼接（失效判断），判否也落缓存避免每轮同步重复调 AI；
// 判同并组成功后删除被并组（源组）相关的全部缓存行。
package store

import (
	"context"
	"database/sql"
)

// AIMergeVerdict 一对组的 AI 同修复判定结论。
type AIMergeVerdict struct {
	ID        string
	GroupA    string
	GroupB    string
	PairState string
	Verdict   int // 1=判同 0=判否
	Reason    string
	JudgedAt  int64
}

// NormAIMergePair pair 归一：按 group id 字典序排序，保证 (a,b) 与 (b,a) 命中同一缓存行。
func NormAIMergePair(a, b string) (string, string) {
	if a > b {
		return b, a
	}
	return a, b
}

// GetAIMergeVerdict 查一对组的缓存结论；无缓存返回 (nil, nil)。
func (s *Store) GetAIMergeVerdict(ctx context.Context, groupA, groupB string) (*AIMergeVerdict, error) {
	groupA, groupB = NormAIMergePair(groupA, groupB)
	var v AIMergeVerdict
	var reason sql.NullString
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, group_a, group_b, pair_state, verdict, reason, judged_at
		FROM ai_merge_verdicts WHERE group_a=? AND group_b=?`, groupA, groupB).
		Scan(&v.ID, &v.GroupA, &v.GroupB, &v.PairState, &v.Verdict, &reason, &v.JudgedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v.Reason = reason.String
	return &v, nil
}

// SaveAIMergeVerdict 落缓存（同 pair 覆盖更新：状态变化后重判的新结论）。
func (s *Store) SaveAIMergeVerdict(ctx context.Context, groupA, groupB, pairState string, verdict int, reason string) error {
	groupA, groupB = NormAIMergePair(groupA, groupB)
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO ai_merge_verdicts(id, group_a, group_b, pair_state, verdict, reason, judged_at)
		VALUES(?,?,?,?,?,?,strftime('%s','now'))
		ON CONFLICT(group_a, group_b) DO UPDATE SET
			pair_state=excluded.pair_state, verdict=excluded.verdict,
			reason=excluded.reason, judged_at=excluded.judged_at`,
		newID(), groupA, groupB, pairState, verdict, nz(reason))
	return err
}

// DeleteAIMergeVerdictsOf 删除涉及某组的全部缓存行（该组被并入他组/软删后其 pair 全部失效）。
func (s *Store) DeleteAIMergeVerdictsOf(ctx context.Context, groupID string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM ai_merge_verdicts WHERE group_a=? OR group_b=?`, groupID, groupID)
	return err
}
