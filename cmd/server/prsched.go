// PR 独立定时拉取调度（sync.pr_pull_times；与全量同步解耦，2026-10-28 用户定：
// 每天 08:05~22:05 每小时一次，不必等全量同步的 02:30）。
package main

import (
	"context"
	"log/slog"
	"time"

	"scanfix/internal/precheck"
	"scanfix/internal/prsync"
	"scanfix/internal/store"
)

// startPRPullScheduler PR 定时拉取循环：times 为空直接返回（仅随全量同步）。
// 拉取失败仅记日志，不阻塞后续时点；PR 驱动新组照常入 AI 预审队列。
func startPRPullScheduler(ctx context.Context, st *store.Store, token, whitelist string, sinceDays int, grouping bool, pc *precheck.Prechecker, times []string) {
	if len(times) == 0 {
		return
	}
	go func() {
		for {
			next := prsync.NextPRTime(times, time.Now())
			slog.Info("PR 拉取下一轮时点", "at", next.Format("2006-01-02 15:04:05"))
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(next)):
			}
			added, updated, skipped, newGroups, err := prsync.SyncAll(ctx, st, token, whitelist, sinceDays, grouping)
			if err != nil {
				slog.Error("PR 定时拉取失败", "err", err.Error())
			}
			if added+updated+skipped > 0 {
				slog.Info("PR 定时拉取完成", "added", added, "updated", updated, "skipped", skipped)
			}
			for _, ev := range newGroups {
				pc.Enqueue(ev.Lib, "", ev.GroupID)
			}
		}
	}()
}
