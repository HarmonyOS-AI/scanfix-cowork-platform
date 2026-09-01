// 同步相关的 store 方法：批次同步状态、修复 commit 入库（自然键 upsert）。
package store

import (
	"context"
	"encoding/json"
	"strings"
)

// SetBatchSyncing 标记批次进入同步中。
func (s *Store) SetBatchSyncing(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE scan_batches SET sync_status='syncing',sync_error=NULL WHERE id=? AND deleted_at IS NULL`, id)
	return err
}

// SetBatchSyncResult 写批次同步结果。baseline 一经记录不前移（仅当前为空时写入）。
// syncErr 非空时 status=failed 并记录错误，否则 ok。
func (s *Store) SetBatchSyncResult(ctx context.Context, id, headSHA, baselineSHA string, lastCommitAt int64, syncErr error) error {
	status, errStr := "ok", ""
	if syncErr != nil {
		status, errStr = "failed", syncErr.Error()
	}
	_, err := s.DB.ExecContext(ctx, `
		UPDATE scan_batches SET
			sync_status=?, sync_error=?,
			head_sha=CASE WHEN ?='' THEN head_sha ELSE ? END,
			baseline_sha=CASE WHEN (baseline_sha IS NULL OR baseline_sha='') AND ?<>'' THEN ? ELSE baseline_sha END,
			last_commit_at=CASE WHEN ?=0 THEN last_commit_at ELSE ? END,
			last_synced_at=strftime('%s','now')
		WHERE id=? AND deleted_at IS NULL`,
		status, nz(errStr), headSHA, headSHA, baselineSHA, baselineSHA, lastCommitAt, lastCommitAt, id)
	return err
}

// FixCommitInput 一条待入库的修复 commit。
type FixCommitInput struct {
	SHA         string
	AuthorName  string
	AuthorEmail string
	Message     string
	CommittedAt int64
	Files       []string
	DiffStat    string
}

// AddFixCommitWithGroup 以「一 commit 一组」的朴素策略入库（自然键 (batch_id,sha) 去重）。
// 跨版本相似聚合由 internal/aggregate 后续增强（合并既有组）。
// 返回是否新插入。
func (s *Store) AddFixCommitWithGroup(ctx context.Context, libraryID, batchID string, in FixCommitInput) (bool, error) {
	var exists int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fix_commits WHERE batch_id=? AND sha=? AND deleted_at IS NULL`, batchID, in.SHA).
		Scan(&exists); err != nil {
		return false, err
	}
	if exists > 0 {
		return false, nil
	}
	files, err := json.Marshal(in.Files)
	if err != nil {
		return false, err
	}
	title := in.Message
	if i := strings.IndexByte(title, '\n'); i >= 0 {
		title = title[:i]
	}
	if title == "" {
		title = in.SHA
	}
	if len([]rune(title)) > 80 {
		title = string([]rune(title)[:80])
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	groupID := newID()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO fix_groups(id,library_id,title,status) VALUES(?,?,?,'待确认')`,
		groupID, libraryID, title); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO fix_commits(id,fix_group_id,batch_id,sha,author_name,author_email,message,committed_at,files_changed,diff_stat)
		VALUES(?,?,?,?,?,?,?,?,?,?)`,
		newID(), groupID, batchID, in.SHA, nz(in.AuthorName), nz(in.AuthorEmail), nz(in.Message),
		nzi64(in.CommittedAt), string(files), nz(in.DiffStat)); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// nzi64 0 转 NULL（int64 版）。
func nzi64(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}
