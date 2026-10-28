// NextPRTime PR 独立定时拉取的下一时点计算（sync.pr_pull_times，2026-10-28 用户定）。
package prsync

import (
	"fmt"
	"time"
)

// NextPRTime 距 now 最近的一个未来定点（当天已过则推到次日；空列表返回零值时间）。
// 非法时点跳过（配置层已校验 HH:MM，这里仅防御）。
func NextPRTime(times []string, now time.Time) time.Time {
	var best time.Time
	for _, t := range times {
		var hh, mm int
		if _, err := fmt.Sscanf(t, "%d:%d", &hh, &mm); err != nil || hh > 23 || mm > 59 {
			continue
		}
		n := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
		if !n.After(now) {
			n = n.AddDate(0, 0, 1)
		}
		if best.IsZero() || n.Before(best) {
			best = n
		}
	}
	return best
}
