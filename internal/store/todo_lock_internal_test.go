// 待办零写锁验证与 BUSY 退避重试单元测试（package store 内部测试）。
package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"scanfix/internal/db"
)

type fakeSQLiteErr struct{ code int }

func (e fakeSQLiteErr) Error() string { return "fake sqlite error" }
func (e fakeSQLiteErr) Code() int     { return e.code }

func TestIsBusyAndRetryBusy(t *testing.T) {
	if !IsBusy(fakeSQLiteErr{code: 5}) || !IsBusy(fakeSQLiteErr{code: 517}) || !IsBusy(fakeSQLiteErr{code: 6}) {
		t.Fatal("主码 5/扩展码 517/主码 6 均应识别为 BUSY")
	}
	// 相对归档目录转 SQLite URI 必须补成绝对三斜杠路径，防 file://data/... 报 invalid uri authority（生产相对 db_path 实证）
	if dsn := sqliteDSN("data/audit-archive/x.db", "mode=ro"); len(dsn) < 8 || dsn[:8] != "file:///" {
		t.Fatalf("相对路径应转为 file:/// 绝对 URI，实际 %q", dsn)
	}
	if !IsBusy(errors.New(`wrapped: database is locked (5) (SQLITE_BUSY)`)) {
		t.Fatal("包装后的 BUSY 字符串应识别")
	}
	if IsBusy(fakeSQLiteErr{code: 1}) || IsBusy(context.DeadlineExceeded) || IsBusy(nil) {
		t.Fatal("非 BUSY 错误不得误判")
	}

	// BUSY 连续 2 次后成功 → 共调用 3 次并返回 nil。
	calls := 0
	err := RetryBusy(context.Background(), 3, func() error {
		calls++
		if calls < 3 {
			return fakeSQLiteErr{code: 5}
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("RetryBusy 成功路径: calls=%d err=%v", calls, err)
	}

	// 非 BUSY 错误立即返回不重试。
	calls = 0
	err = RetryBusy(context.Background(), 3, func() error {
		calls++
		return errors.New("constraint failed")
	})
	if err == nil || calls != 1 {
		t.Fatalf("RetryBusy 非 BUSY 不应重试: calls=%d err=%v", calls, err)
	}

	// ctx 取消时不重试。
	ctx, cancel := context.WithCancel(context.Background())
	calls = 0
	err = RetryBusy(ctx, 5, func() error {
		calls++
		cancel()
		return fakeSQLiteErr{code: 5}
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("ctx 取消后应立即停止重试: calls=%d err=%v", calls, err)
	}

	// 后台定期清理协程：小批参数下自动清空超期 resolved、保留 open，并随 ctx 取消退出
	d, err := db.Open(filepath.Join(t.TempDir(), "prune.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := New(d)
	old := time.Now().Add(-10 * 24 * time.Hour).Unix()
	for i := 0; i < 6; i++ {
		if _, err := d.Exec(`INSERT INTO todo_items(id,dedup_key,type,username,object_type,object_id,title,link,first_seen_at,last_seen_at,status,resolved_at)
			VALUES(?,?,'T1','pu','case',?,'t','#',1,1,'resolved',?)`, string(rune('a'+i)), string(rune('A'+i)), string(rune('1'+i)), old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO todo_items(id,dedup_key,type,username,object_type,object_id,title,link,first_seen_at,last_seen_at,status)
		VALUES('op1','opk1','T1','pu','case','ox','t','#',1,1,'open')`); err != nil {
		t.Fatal(err)
	}
	keepVars := []time.Duration{resolvedTodoInitialDelay, resolvedTodoPruneInterval, resolvedTodoPrunePause}
	keepBatch := resolvedTodoPruneBatch
	defer func() {
		resolvedTodoInitialDelay, resolvedTodoPruneInterval, resolvedTodoPrunePause = keepVars[0], keepVars[1], keepVars[2]
		resolvedTodoPruneBatch = keepBatch
	}()
	resolvedTodoInitialDelay = 5 * time.Millisecond
	resolvedTodoPruneInterval = 10 * time.Millisecond
	resolvedTodoPrunePause = time.Millisecond
	resolvedTodoPruneBatch = 2

	pctx, pcancel := context.WithCancel(context.Background())
	s.StartResolvedTodoPruner(pctx)
	deadline := time.Now().Add(3 * time.Second)
	var left int
	for time.Now().Before(deadline) {
		if err := d.QueryRow(`SELECT COUNT(*) FROM todo_items WHERE status='resolved'`).Scan(&left); err == nil && left == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	pcancel()
	time.Sleep(20 * time.Millisecond) // 给协程收到取消信号退出的时间
	if left != 0 {
		t.Fatalf("后台协程应清空超期 resolved，剩余 %d", left)
	}
	var openLeft int
	d.QueryRow(`SELECT COUNT(*) FROM todo_items WHERE status='open'`).Scan(&openLeft)
	if openLeft != 1 {
		t.Fatalf("后台协程不得删除 open 行，剩余 open=%d", openLeft)
	}
}

func TestApplyTodoTypeUnchangedTakesNoWriteLock(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "todo.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := New(d)
	ctx := context.Background()

	cand := todoCandidate{typ: "D1", username: "u1", objType: "finding", objID: "o1", title: "标题", link: "/a"}
	if _, err := s.applyTodoType(ctx, "D1", []todoCandidate{cand}, "u1"); err != nil {
		t.Fatalf("初始插入待办失败: %v", err)
	}

	// 外部连接持有未提交写事务（占住 SQLite 全库写锁）。_txlock=immediate 下若走 BEGIN IMMEDIATE 必然阻塞。
	holder, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holdTx, err := holder.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holdTx.Rollback()
	if _, err := holdTx.ExecContext(ctx, `UPDATE todo_items SET title=title WHERE 1=1`); err != nil {
		t.Fatalf("无法建立持锁写事务: %v", err)
	}

	// 未变化候选：必须在 300ms 内直接成功返回，不触碰写锁。
	start := time.Now()
	out, err := s.applyTodoType(ctx, "D1", []todoCandidate{cand}, "u1")
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("无变化候选不应争抢写锁: err=%v out=%v 耗时=%v", err, out, time.Since(start))
	}
	if out[0] != 0 || out[1] != 0 || out[2] != 0 {
		t.Fatalf("无变化候选不应产生计数: %v", out)
	}

	// 反证锁确实被占着：另开连接设 30ms busy_timeout 做脏写，应立即收到 BUSY。
	c2, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err := c2.ExecContext(ctx, `PRAGMA busy_timeout=30`); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.ExecContext(ctx, `UPDATE todo_items SET title='probe' WHERE username='u1'`); !IsBusy(err) {
		t.Fatalf("外部持写锁期间独立写连接本应报 BUSY，实际 err=%v（说明持锁测试环境无效）", err)
	}
}
