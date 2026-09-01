// Package aggregate 修复组聚合（设计 8.1）：同作者（email 归一）+ 时间窗口（默认 72h）+
// 标题相似（归一后包含/编辑距离）或改动文件 Jaccard ≥ 阈值 → 并入同一未完成修复组；
// 「修复完成」的组已关闭，不参与聚合。参数经 config.json 可配。
package aggregate

import (
	"strings"
	"unicode"
)

// Params 聚合参数（config.json aggregate 段）。
type Params struct {
	WindowHours      int     // 时间窗口（小时），默认 72
	JaccardThreshold float64 // 文件集合 Jaccard 阈值，默认 0.5
	TitleRatio       float64 // 标题编辑距离相似度阈值，默认 0.7
}

// DefaultParams 默认参数。
func DefaultParams() Params {
	return Params{WindowHours: 72, JaccardThreshold: 0.5, TitleRatio: 0.7}
}

// NormalizeEmail 作者归一：小写 + 去 plus 别名。
func NormalizeEmail(email string) string {
	e := strings.ToLower(strings.TrimSpace(email))
	if i := strings.IndexByte(e, '@'); i > 0 {
		local := e[:i]
		if j := strings.IndexByte(local, '+'); j > 0 {
			local = local[:j]
		}
		return local + e[i:]
	}
	return e
}

// NormalizeTitle 标题归一：小写、去 conventional commits 前缀、去括号版本注记、去标点空白。
func NormalizeTitle(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	// 去 conventional commits 前缀（fix:/feat(scope): 等）
	if i := strings.IndexByte(s, ':'); i > 0 && i < 30 {
		head := s[:i]
		ok := true
		for _, r := range head {
			if !unicode.IsLetter(r) && r != '(' && r != ')' && r != '-' && r != '_' {
				ok = false
				break
			}
		}
		if ok {
			for _, p := range []string{"fix", "feat", "chore", "refactor", "perf", "docs", "test"} {
				if strings.Contains(head, p) {
					s = strings.TrimSpace(s[i+1:])
					break
				}
			}
		}
	}
	// 去括号注记（中英文括号，如 （0.77 同步）/(0.77)）
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '（' || r == '）' || r == '(' || r == ')' || r == '【' || r == '】' || r == '[' || r == ']':
			return -1
		case unicode.IsPunct(r) || unicode.IsSpace(r) || unicode.IsSymbol(r):
			return -1
		}
		return r
	}, s)
	return s
}

// TitleSimilar 标题相似：归一后互相包含（较短 ≥6 字符）或编辑距离相似度 ≥ ratio。
func TitleSimilar(a, b string, ratio float64) bool {
	na, nb := NormalizeTitle(a), NormalizeTitle(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	short, long := na, nb
	if len([]rune(short)) > len([]rune(long)) {
		short, long = long, short
	}
	if len([]rune(short)) >= 6 && strings.Contains(long, short) {
		return true
	}
	return similarity(na, nb) >= ratio
}

// similarity 编辑距离相似度（rune 级 Levenshtein，1 - dist/maxLen）。
func similarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 || lb == 0 {
		return 0
	}
	prev := make([]int, lb+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		cur := make([]int, lb+1)
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 0
			if ra[i-1] != rb[j-1] {
				cost = 1
			}
			cur[j] = min3(cur[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return 1 - float64(prev[lb])/float64(max(la, lb))
}

func min3(a, b, c int) int {
	if a < b {
		if a < c {
			return a
		}
		return c
	}
	if b < c {
		return b
	}
	return c
}

// Jaccard 文件集合相似度 = |交集| / |并集|。
func Jaccard(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inA := make(map[string]bool, len(a))
	for _, f := range a {
		inA[f] = true
	}
	inter, extra := 0, 0
	for _, f := range b {
		if inA[f] {
			inter++
		} else {
			extra++
		}
	}
	union := len(a) + extra
	return float64(inter) / float64(union)
}

// Match 判定 commit 是否应并入组代表（rep 标题/作者/文件 + 组内最晚时间）。
func (p Params) Match(commitAuthor, commitTitle string, commitFiles []string, commitAt int64,
	repAuthor, repTitle string, repFiles []string, latestAt int64) bool {
	if NormalizeEmail(commitAuthor) == "" || NormalizeEmail(commitAuthor) != NormalizeEmail(repAuthor) {
		return false
	}
	window := int64(p.WindowHours) * 3600
	if diff := commitAt - latestAt; diff > window || diff < -window {
		return false
	}
	return TitleSimilar(commitTitle, repTitle, p.TitleRatio) ||
		Jaccard(commitFiles, repFiles) >= p.JaccardThreshold
}
