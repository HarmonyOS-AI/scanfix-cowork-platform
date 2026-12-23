package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"scanfix/internal/db"
)

// TestRetryBusyWithRealSQLiteLock 另一连接持写锁 ~350ms：用短 busy_timeout 的专用连接做写，
// 前几次真实返回 modernc SQLITE_BUSY，经 RetryBusy 退避后自动成功，无需上层报错。
func TestRetryBusyWithRealSQLiteLock(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "busy.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS busy_t(id INTEGER PRIMARY KEY, v INT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO busy_t(id, v) VALUES(1, 0)`); err != nil {
		t.Fatal(err)
	}

	// 主 goroutine 先占住写锁，稍后释放。
	holdTx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holdTx.Exec(`UPDATE busy_t SET v=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(350 * time.Millisecond)
		_ = holdTx.Commit()
	}()

	c, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(context.Background(), `PRAGMA busy_timeout=20`); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	calls := 0
	start := time.Now()
	err = RetryBusy(ctx, 8, func() error {
		calls++
		_, err := c.ExecContext(ctx, `UPDATE busy_t SET v=v+1 WHERE id=1`)
		return err
	})
	if err != nil {
		t.Fatalf("锁释放后 RetryBusy 应成功: err=%v calls=%d", err, calls)
	}
	if calls < 2 || time.Since(start) < 300*time.Millisecond {
		t.Fatalf("应经历真实 BUSY 等待与重试：calls=%d 耗时=%v", calls, time.Since(start))
	}
}
