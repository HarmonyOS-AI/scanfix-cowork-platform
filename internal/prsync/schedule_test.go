// NextPRTime 下一时点计算（sync.pr_pull_times）。
package prsync

import (
	"testing"
	"time"
)

func TestNextPRTime(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 10, 28, 8, 30, 0, 0, loc)
	times := []string{"08:05", "12:05", "22:05"}
	// 当天已过 08:05，最近的是 12:05
	got := NextPRTime(times, now)
	want := time.Date(2026, 10, 28, 12, 5, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("应为 12:05，实际 %v", got)
	}
	// 22:05 已过 → 次日 08:05
	late := time.Date(2026, 10, 28, 22, 30, 0, 0, loc)
	got = NextPRTime(times, late)
	want = time.Date(2026, 10, 29, 8, 5, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("跨日应为次日 08:05，实际 %v", got)
	}
	// 整点之前：当天 08:05
	early := time.Date(2026, 10, 28, 7, 0, 0, 0, loc)
	got = NextPRTime(times, early)
	want = time.Date(2026, 10, 28, 8, 5, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("应为当天 08:05，实际 %v", got)
	}
	// 非法时点跳过 + 空列表零值
	if got := NextPRTime([]string{"bad", "25:99"}, now); !got.IsZero() {
		t.Fatalf("全非法应为零值，实际 %v", got)
	}
	if got := NextPRTime(nil, now); !got.IsZero() {
		t.Fatalf("空列表应为零值，实际 %v", got)
	}
}
