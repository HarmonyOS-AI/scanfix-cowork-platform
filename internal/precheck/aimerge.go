package precheck

// AI 同修复并组（2026-10-17 拍板）：PR 驱动组的语义并组。
// 脚本相似度（编辑距离）看不懂语义变体，实测连「修复定位偏移」vs「位置偏移问题修复」都召回不了，
// 因此不做脚本预筛——同库未完成 PR 组两两都交给 pi 判定（读两个 PR 标题+描述），
// 判同即自动并组（MergeGroupInto：链接/PR 随迁去重、源组软删、人工确认保留在目标组）。
// AI 不可用或判否都保持现状，不劣化脚本结果。每库 40 对上限防爆炸（PR 组通常个位数）。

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

// AIMergeGroups 对全部库的未完成 PR 组跑一轮 AI 同修复并组。返回合并次数。
// 由 PR 自动拉取后调用（AfterSync 钩子），也可由 admin 手动触发（POST /api/admin/ai-merge-groups）。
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

// aiMergeLibrary 单库：候选对粗筛 → 逐对 AI 判定 → 判同并组。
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
	for i := 0; i < len(groups); i++ {
		for j := i + 1; j < len(groups); j++ {
			a, b := groups[i], groups[j]
			if dead[a.ID] || dead[b.ID] {
				continue
			}
			if pairs >= 40 { // 每库判定对数上限（防大库组合爆炸）
				break
			}
			pairs++
			var v sameFixVerdict
			if err := p.RunJSON(ctx, mergePrompt(a, bodyOf(a.PRNumber), b, bodyOf(b.PRNumber)), &v); err != nil {
				slog.Error("AI 并组判定失败，保持不并", "a", a.Title, "b", b.Title, "err", err.Error())
				continue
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

func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
