// SQLite 写锁冲突（SQLITE_BUSY / SQLITE_LOCKED）的轻量退避重试。
package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

// sqliteCoder 兼容 modernc.org/sqlite 的 *sqlite.Error（Code() 返回扩展错误码，低 8 位为主码）。
type sqliteCoder interface{ Code() int }

// IsBusy 判断是否为 SQLite 锁冲突（含扩展码如 SQLITE_BUSY_SNAPSHOT）。
func IsBusy(err error) bool {
	if err == nil {
		return false
	}
	var sc sqliteCoder
	if errors.As(err, &sc) {
		switch c := sc.Code() & 0xff; c {
		case 5 /* SQLITE_BUSY */, 6 /* SQLITE_LOCKED */ :
			return true
		}
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

// RetryBusy 对幂等写操作做有限次退避重试（最多 attempts 次总尝试；退避 100ms/300ms/800ms）。
// 注意：仅可包裹「整体回滚的单事务」或「天然幂等操作」，禁止包裹含外部副作用/非原子多步写入的函数。
// 只在 IsBusy(err) 且 ctx 未取消/超时时重试，绝不把 context 错误或确定性 SQL 错误重试放大。
func RetryBusy(ctx context.Context, attempts int, fn func() error) error {
	if attempts < 1 {
		attempts = 1
	}
	backoff := []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 800 * time.Millisecond}
	var err error
	for i := 0; i < attempts; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = fn()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !IsBusy(err) {
			return err
		}
		if i == attempts-1 {
			break
		}
		wait := backoff[min(i, len(backoff)-1)]
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return err
}
