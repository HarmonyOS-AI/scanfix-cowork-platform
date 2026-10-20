package precheck

// AI 同修复并组（2026-10-17 拍板）：PR 驱动组的语义并组。
// 脚本相似度（编辑距离）看不懂语义变体，实测连「修复定位偏移」vs「位置偏移问题修复」都召回不了，
// 因此不做脚本预筛——同库未完成 PR 组两两都交给 pi 判定（读两个 PR 标题+描述），
// 判同即自动并组（MergeGroupInto：链接/PR 随迁去重、源组软删、人工确认保留在目标组）。
// AI 不可用或判否都保持现状，不劣化脚本结果。每库 40 对上限防爆炸（PR 组通常个位数）。
//
// 判定缓存（2026-10-20，迁移 0032 ai_merge_verdicts）：pair 按 group id 归一，
// pair_state 存双方 updated_at 拼接——双方未变则沿用上轮结论不再重判（判否也缓存）；
// 判同并组成功后删除源组相关的全部缓存行。
// 互斥：手动（POST /api/admin/ai-merge-groups）与自动（同步末尾）统一走 TryAIMergeGroups
// 的 mergeMu TryLock——撞锁手动报「已有并组任务进行中」、自动静默跳过；自动轮独立
// goroutine + context.Background() 预算，不挤占同步 30min ctx。

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"scanfix/internal/prsync"
	"scanfix/internal/store"
)

// sameFixVerdict AI 判定输出契约。
type sameFixVerdict struct {
	SameFix bool   `json:"same_fix"`
	Reason  string `json:"reason"`
}

// TryAIMergeGroups 并组统一入口（手动/自动共用 mergeMu 全局互斥）：撞锁返回 false，
// 由调用方决定报错（手动）还是静默跳过（自动）；拿到锁则异步跑一轮并回调结果。
// 内部固定 context.Background()——并组是独立预算，不随调用方 ctx 取消。
func (p *Prechecker) TryAIMergeGroups(auditBy string, onDone func(merged int, err error)) bool {
	if !p.mergeMu.TryLock() {
		return false
	}
	go func() {
		defer p.mergeMu.Unlock()
		n, err := p.AIMergeGroups(context.Background(), auditBy)
		if onDone != nil {
			onDone(n, err)
		}
	}()
	return true
}

// AIMergeGroups 对全部库的未完成 PR 组跑一轮 AI 同修复并组。返回合并次数。
// 不直接对外暴露触发——手动/自动入口统一走 TryAIMergeGroups（全局互斥）。
func (p *Prechecker) AIMergeGroups(ctx context.Context, auditBy string) (int, error) {
	libs, err := p.st.ListLibraries(ctx, store.LibScope{}) // 内部引擎不过滤可见性
	if err != nil {
		return 0, err
	}
	merged := 0
	for _, lib := range libs {
		n, err := p.aiMergeLibrary(ctx, lib.ID, lib.PrivateRepoURL, auditBy)
		if err != nil {
			slog.Error("AI 并组失败", "library", lib.Name, "err", err.Error())
			continue // 单库失败不阻断其他库
		}
		merged += n
	}
	return merged, nil
}

// aiMergeLibrary 单库：候选对粗筛 → 缓存命中跳过 → 逐对 AI 判定（结论落缓存）→ 判同并组。
func (p *Prechecker) aiMergeLibrary(ctx context.Context, libID, repoURL, auditBy string) (int, error) {
	groups, err := p.st.ListOpenPRGroups(ctx, libID)
	if err != nil || len(groups) < 2 {
		return 0, err
	}
	owner, repo, err := prsync.RepoCoords(repoURL)
	if err != nil {
		return 0, err
	}
	gc := prsync.New(p.token)
	bodyCache := map[int]string{}
	bodyOf := func(num int) string {
		if num == 0 {
			return ""
		}
		if b, ok := bodyCache[num]; ok {
			return b
		}
		b, err := gc.PRBody(ctx, owner, repo, num)
		if err != nil {
			bodyCache[num] = ""
			return ""
		}
		bodyCache[num] = b
		return b
	}

	dead := map[string]bool{} // 已并入他组的源组 id
	merged := 0
	pairs := 0
outer:
	for i := 0; i < len(groups); i++ {
		for j := i + 1; j < len(groups); j++ {
			a, b := groups[i], groups[j]
			if dead[a.ID] || dead[b.ID] {
				continue
			}
			if pairs >= 40 { // 每库判定对数上限（防大库组合爆炸），直接终止两层循环
				break outer
			}
			pairs++
			// 判定缓存：双方 updated_at 未变 → 沿用上轮结论（判同上一轮就已并掉，此处等价判否跳过）
			pairState := fmt.Sprintf("%d:%d", a.UpdatedAt, b.UpdatedAt)
			cached, err := p.st.GetAIMergeVerdict(ctx, a.ID, b.ID)
			if err != nil {
				slog.Warn("并组判定缓存读取失败，按无缓存处理", "err", err.Error())
			}
			if cached != nil && cached.PairState == pairState {
				continue
			}
			var v sameFixVerdict
			if err := p.RunJSON(ctx, mergePrompt(a, bodyOf(a.PRNumber), b, bodyOf(b.PRNumber)), &v); err != nil {
				slog.Error("AI 并组判定失败，保持不并", "a", a.Title, "b", b.Title, "err", err.Error())
				continue // AI 不可用不落缓存，下轮重试
			}
			verdict := 0
			if v.SameFix {
				verdict = 1
			}
			if err := p.st.SaveAIMergeVerdict(ctx, a.ID, b.ID, pairState, verdict, v.Reason); err != nil {
				slog.Warn("并组判定缓存写入失败", "err", err.Error())
			}
			if !v.SameFix {
				continue
			}
			// 目标组=先创建的（i<j，created_at 升序），源组并入
			ok, err := p.st.MergeGroupInto(ctx, a.ID, b.ID)
			if err != nil {
				return merged, err
			}
			if !ok {
				continue
			}
			// 并组成功：源组已软删，其参与的全部 pair 缓存失效
			if err := p.st.DeleteAIMergeVerdictsOf(ctx, b.ID); err != nil {
				slog.Warn("并组判定缓存清理失败", "err", err.Error())
			}
			dead[b.ID] = true
			merged++
			slog.Info("AI 并组完成", "target", a.Title, "merged", b.Title, "reason", v.Reason)
			p.st.Audit(ctx, auditBy, "ai_merge", "fix_group", a.ID,
				map[string]string{"merged_group": b.ID, "merged_title": b.Title, "reason": v.Reason})
		}
	}
	return merged, nil
}

// mergePrompt 同修复判定 prompt（严格 JSON 输出契约）。
func mergePrompt(a store.PRGroupBrief, bodyA string, b store.PRGroupBrief, bodyB string) string {
	return fmt.Sprintf(`判断两个 PR 是否为「同一个问题/修复」在不同分支上的移植（cherry-pick/backport）。

PR A 标题：%s
PR A 描述：%s

PR B 标题：%s
PR B 描述：%s

判定要点：
- 同一修复的不同分支变体（标题常带版本注记如 0.72/0.77/master）→ same_fix=true
- 修的是同一个缺陷/同一处代码行为，即使措辞不同 → true
- 只是同模块/同文件的不同问题 → false
- 拿不准 → false（宁缺毋滥）

只输出一个 JSON 对象，不要输出任何其他内容：{"same_fix": true/false, "reason": "一句话理由"}`,
		a.Title, trunc(bodyA, 800), b.Title, trunc(bodyB, 800))
}

// trunc 按 rune 截断（按字节会切断多字节 UTF-8 字符产生乱码）。
func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}
