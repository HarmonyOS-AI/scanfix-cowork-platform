// 同步相关的 store 方法：批次同步状态、修复 commit 入库（自然键 upsert）。
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// SetBatchSyncing 标记批次进入同步中。
func (s *Store) SetBatchSyncing(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE scan_batches SET sync_status='syncing',sync_error=NULL WHERE id=? AND deleted_at IS NULL`, id)
	return err
}

// ResetStaleSyncing 启动时重置卡死的 syncing（进程重启后这类批次永远等不到收尾，标 failed 待下轮重试）。
func (s *Store) ResetStaleSyncing(ctx context.Context) (int64, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE scan_batches SET sync_status='failed',sync_error='服务重启导致同步中断，待下轮重试' WHERE sync_status='syncing' AND deleted_at IS NULL`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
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

// AddFixCommit 把 commit 插入指定组；groupID 为空时先建新组（标题取 message 首行）。
// 自然键 (batch_id,sha) 去重，返回是否新插入。
func (s *Store) AddFixCommit(ctx context.Context, libraryID, batchID, groupID string, in FixCommitInput) (bool, error) {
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
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	if groupID == "" {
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
		groupID = newID()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO fix_groups(id,library_id,title,status) VALUES(?,?,?,'待确认')`,
			groupID, libraryID, title); err != nil {
			return false, err
		}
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

// GroupIDOfCommit 查 commit 所属组（用于 AddFixCommit 新建组后取回组 ID）。
func (s *Store) GroupIDOfCommit(ctx context.Context, batchID, sha string) (string, error) {
	var gid string
	err := s.DB.QueryRowContext(ctx,
		`SELECT fix_group_id FROM fix_commits WHERE batch_id=? AND sha=? AND deleted_at IS NULL`, batchID, sha).Scan(&gid)
	return gid, err
}

// GroupHasLinks 组是否有任何关联（组级或组内 commit 级 fix_links）。
func (s *Store) GroupHasLinks(ctx context.Context, groupID string) (bool, error) {
	var cnt int
	err := s.DB.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM fix_links WHERE owner_type='group' AND owner_id=?) +
		       (SELECT COUNT(*) FROM fix_links l JOIN fix_commits c ON c.id=l.owner_id
		        WHERE l.owner_type='commit' AND c.fix_group_id=? AND c.deleted_at IS NULL)`,
		groupID, groupID).Scan(&cnt)
	return cnt > 0, err
}

// ReplaceGroups 重聚落库（单事务）：建新组 → 移动 commit → 软删旧组。
// 事务内复查旧组仍「待确认且无确认无关联」（防读快照到提交之间被确认/并入新 commit 的 TOCTOU）。
func (s *Store) ReplaceGroups(ctx context.Context, libraryID string, oldIDs []string, titles []string, commitIDs [][]string) error {
	if len(titles) != len(commitIDs) {
		return fmt.Errorf("titles 与 commitIDs 长度不一致")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, oid := range oldIDs {
		var status string
		var confirmedAt any
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(status,''), dev_confirmed_at FROM fix_groups WHERE id=? AND deleted_at IS NULL`, oid).
			Scan(&status, &confirmedAt); err != nil {
			return fmt.Errorf("重聚复查失败: %w", err)
		}
		if status != "待确认" || confirmedAt != nil {
			return fmt.Errorf("组 %s 在重聚期间被确认或状态已变，已中止（可重试）", oid[:8])
		}
		var links int
		if err := tx.QueryRowContext(ctx, `
			SELECT (SELECT COUNT(*) FROM fix_links WHERE owner_type='group' AND owner_id=?) +
			       (SELECT COUNT(*) FROM fix_links l JOIN fix_commits c ON c.id=l.owner_id
			        WHERE l.owner_type='commit' AND c.fix_group_id=? AND c.deleted_at IS NULL)`, oid, oid).
			Scan(&links); err != nil {
			return fmt.Errorf("重聚复查失败: %w", err)
		}
		if links > 0 {
			return fmt.Errorf("组 %s 在重聚期间产生了关联，已中止（可重试）", oid[:8])
		}
	}
	for i, title := range titles {
		gid := newID()
		if len([]rune(title)) > 80 {
			title = string([]rune(title)[:80])
		}
		if title == "" {
			title = "修复组"
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO fix_groups(id,library_id,title,status) VALUES(?,?,?,'待确认')`, gid, libraryID, title); err != nil {
			return err
		}
		for _, cid := range commitIDs[i] {
			if _, err := tx.ExecContext(ctx,
				`UPDATE fix_commits SET fix_group_id=? WHERE id=? AND deleted_at IS NULL`, gid, cid); err != nil {
				return err
			}
		}
	}
	for _, oid := range oldIDs {
		if _, err := tx.ExecContext(ctx,
			`UPDATE fix_groups SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, oid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// nzi64 0 转 NULL（int64 版）。
func nzi64(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// FailBatches 将一批批次一次性标为 failed（单条 UPDATE 走 json_each，避免逐批串行等锁叠加 10s×N 秒）。
func (s *Store) FailBatches(ctx context.Context, ids []string, syncErr error) error {
	if len(ids) == 0 {
		return nil
	}
	msg := "同步失败"
	if syncErr != nil {
		msg = syncErr.Error()
	}
	return RetryBusy(ctx, 2, func() error {
		_, err := s.DB.ExecContext(ctx, `
			UPDATE scan_batches SET sync_status='failed', sync_error=?, last_synced_at=strftime('%s','now')
			WHERE deleted_at IS NULL AND id IN (SELECT value FROM json_each(?))`, msg, mustJSONStrings(ids))
		return err
	})
}

// ResetBatchBaseline 清空批次基线与 head（force push 后由 admin 重置，下次同步重新定位产物基线）。
func (s *Store) ResetBatchBaseline(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE scan_batches SET baseline_sha=NULL, head_sha=NULL, sync_status='pending', sync_error=NULL
		WHERE id=? AND deleted_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SHAExistsInLibrary 该 sha 是否已存在于本库任意批次的修复池（全库去重用）。
func (s *Store) SHAExistsInLibrary(ctx context.Context, libraryID, sha string) (bool, error) {
	var cnt int
	err := s.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM fix_commits c JOIN scan_batches b ON b.id=c.batch_id AND b.deleted_at IS NULL
		WHERE b.library_id=? AND c.sha=? AND c.deleted_at IS NULL`, libraryID, sha).Scan(&cnt)
	return cnt > 0, err
}

// CleanupFixCommitsNotInWhitelist 软删库内非白名单作者的修复 commit（返回清理的 commit 数与随之变空软删的组数）。
// 白名单匹配 author name 或 email（小写精确匹配）。
func (s *Store) CleanupFixCommitsNotInWhitelist(ctx context.Context, libraryID string, whitelist []string) (int, int, error) {
	wl := map[string]bool{}
	for _, w := range whitelist {
		wl[strings.ToLower(strings.TrimSpace(w))] = true
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.id, COALESCE(c.author_email,''), COALESCE(c.author_name,'')
		FROM fix_commits c JOIN scan_batches b ON b.id=c.batch_id AND b.deleted_at IS NULL
		WHERE b.library_id=? AND c.deleted_at IS NULL`, libraryID)
	if err != nil {
		return 0, 0, err
	}
	ids := []string{}
	for rows.Next() {
		var id, email, name string
		if err := rows.Scan(&id, &email, &name); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if !wl[strings.ToLower(email)] && !wl[strings.ToLower(name)] {
			ids = append(ids, id)
		}
	}
	rows.Close()
	n := 0
	for _, id := range ids {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fix_commits SET deleted_at=strftime('%s','now') WHERE id=?`, id); err != nil {
			return n, 0, err
		}
		n++
	}
	// 随之变空的组软删（只限扫描聚合组；PR 驱动组天生无 fix_commits 行，误删会导致
	// 每轮同步「删旧组→PR 拉取重建新组→PR 仍挂旧组 id→详情 404 修复组不存在」——2026-10-22 生产实证）
	g := 0
	res, err := s.DB.ExecContext(ctx, `
		UPDATE fix_groups SET deleted_at=strftime('%s','now')
		WHERE deleted_at IS NULL AND library_id=? AND COALESCE(source,'')<>'pr'
		  AND NOT EXISTS(SELECT 1 FROM fix_commits c WHERE c.fix_group_id=fix_groups.id AND c.deleted_at IS NULL)`, libraryID)
	if err != nil {
		return n, g, err
	}
	gn, _ := res.RowsAffected()
	return n, int(gn), nil
}
