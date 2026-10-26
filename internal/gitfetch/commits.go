// 修复 commit 识别：产物基线定位 + 基线之后新 commit 的三级判定（设计文档 7.3）。
package gitfetch

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Commit 一条修复 commit 的元数据（diff 全文不落库，预审时按需 git show）。
type Commit struct {
	SHA         string   `json:"sha"`
	AuthorName  string   `json:"author_name"`
	AuthorEmail string   `json:"author_email"`
	CommittedAt int64    `json:"committed_at"`
	Subject     string   `json:"subject"`
	Files       []string `json:"files_changed"`
	DiffStat    string   `json:"diff_stat"` // 形如 "5 files changed, +120 -34"
}

// 产物目录前缀：改动全部落在这些目录内的 commit 视为纯产物提交，跳过。
// 含 .ohos-scan（扫描产物）、outputs（HAP 输出）、bug_demo/example_scan/ohos_graybox（三条线 demo 工程）、
// signed-hap/fixed-hap（签名/修复后 HAP 包目录）、fix_verify。
var artifactDirs = []string{".ohos-scan/", "outputs/", "bug_demo/", "example_scan/", "ohos_graybox/",
	"signed-hap/", "fixed-hap/", "fix_verify/", ".bug_demo.building-"}

// 元文件：仅改这些文件的 commit 同样视为非源码提交（如 HAP 的 git LFS 登记）。
var artifactFiles = map[string]bool{".gitattributes": true, ".gitignore": true}

// BaselineSHA 找「产物基线 commit」：分支上最后一次变更产物目录的 commit。
// 无产物提交时返回 ("", nil)。基线一经入库不前移（防 VOD-SCAN 补推产物漏收修复）。
// productPrefix 为多包仓的包目录前缀（如 packages/share_plus/；空=仓根）。
func (m *Mirror) BaselineSHA(ctx context.Context, mng *Manager, branch, productPrefix string) (string, error) {
	dirs := []string{}
	for _, d := range []string{".ohos-scan/", "outputs/", "bug_demo/", "example_scan/", "ohos_graybox/", "signed-hap/", "fixed-hap/"} {
		dirs = append(dirs, productPrefix+d)
	}
	args := append([]string{"-C", m.Dir, "log", "-1", "--format=%H", branch, "--"}, dirs...)
	out, err := mng.run(ctx, "", args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// NewCommitsOnBranchSince 收集 branch 上「时间 >= since 且不在 excludeRefs 任一分支上」的增量 commit。
// 用于全分支增量收集（修复分支 fix_*、版本基分支上直推的修复）。
func (m *Mirror) NewCommitsOnBranchSince(ctx context.Context, mng *Manager, branch string, since int64, excludeRefs []string) ([]Commit, error) {
	args := []string{"-C", m.Dir, "log", "--no-merges",
		"--format=%x1e%H%x1f%an%x1f%ae%x1f%at%x1f%s", "--numstat",
		fmt.Sprintf("--since=%d", since), branch}
	// 排除 ref 必须在路径分隔符 -- 之前，否则会被当路径过滤而静默返回空
	for _, r := range excludeRefs {
		if r != "" {
			args = append(args, "^refs/heads/"+r)
		}
	}
	out, err := mng.run(ctx, "", args...)
	if err != nil {
		return nil, err
	}
	return parseLog(string(out)), nil
}

// ErrBaselineDiverged 基线不在分支历史中（force push / 分支删除重建）。
// 需要 admin 重置基线（POST /api/batches/{id}/reset-baseline）。
var ErrBaselineDiverged = fmt.Errorf("产物基线已不在分支历史中（可能 force push），需重置基线")

// NewCommits 列出 baseline 之后（不含 baseline）到分支头的全部 commit，按时间正序。
// baseline 为空时返回空（无产物基线即无修复池）。--no-merges：merge commit 无 numstat，排除。
func (m *Mirror) NewCommits(ctx context.Context, mng *Manager, branch, baseline string) ([]Commit, error) {
	if baseline == "" {
		return nil, nil
	}
	// 先校验基线仍是分支祖先，否则 git log 报 bad revision（force push 场景）
	if _, err := mng.run(ctx, "", "-C", m.Dir, "merge-base", "--is-ancestor", baseline, branch); err != nil {
		return nil, ErrBaselineDiverged
	}
	out, err := mng.run(ctx, "", "-C", m.Dir, "log", "--reverse", "--no-merges",
		"--format=%x1e%H%x1f%an%x1f%ae%x1f%at%x1f%s", "--numstat",
		baseline+".."+branch)
	if err != nil {
		return nil, err
	}
	return parseLog(string(out)), nil
}

// parseLog 解析 %x1e 分隔的 log + numstat 输出。
func parseLog(s string) []Commit {
	commits := []Commit{}
	for _, rec := range strings.Split(s, "\x1e") {
		rec = strings.Trim(rec, "\n")
		if rec == "" {
			continue
		}
		lines := strings.Split(rec, "\n")
		f := strings.Split(lines[0], "\x1f")
		if len(f) < 5 {
			continue
		}
		at, _ := strconv.ParseInt(f[3], 10, 64)
		c := Commit{SHA: f[0], AuthorName: f[1], AuthorEmail: f[2], CommittedAt: at, Subject: f[4], Files: []string{}}
		var adds, dels int
		for _, ln := range lines[1:] {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			parts := strings.SplitN(ln, "\t", 3)
			if len(parts) != 3 {
				continue
			}
			c.Files = append(c.Files, unquoteGitPath(parts[2]))
			if n, err := strconv.Atoi(parts[0]); err == nil {
				adds += n
			}
			if n, err := strconv.Atoi(parts[1]); err == nil {
				dels += n
			}
		}
		c.DiffStat = fmt.Sprintf("%d files changed, +%d -%d", len(c.Files), adds, dels)
		commits = append(commits, c)
	}
	return commits
}

// FirstParentSHAs 分支 first-parent 链上的非 merge commit 集合（一次 rev-list 构建复用）。
// 命中集合 = 直接 push 到该分支的提交；经 merge commit（PR 合入）带入的在第二父侧，不命中。
// base 非空时限定 base..branch 窗口（扫描分支按产物基线收窄）；since>0 时按提交时间收窄
// （全分支增量收集的同 since 窗口）。rev-list 不读 blob，partial clone 下无回源副作用。
func (m *Mirror) FirstParentSHAs(ctx context.Context, mng *Manager, branch, base string, since int64) (map[string]bool, error) {
	args := []string{"-C", m.Dir, "rev-list", "--first-parent", "--no-merges"}
	if since > 0 {
		args = append(args, fmt.Sprintf("--since=%d", since))
	}
	if base != "" {
		args = append(args, base+".."+branch)
	} else {
		args = append(args, branch)
	}
	out, err := mng.run(ctx, "", args...)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			set[line] = true
		}
	}
	return set, nil
}

// AuthorIsReviewer 评审人豁免：commit 作者经别名映射（git author name/email → 平台用户名，
// 取不到再用原名/邮箱）等于该库评审人时，直推不算违规。大小写不敏感；reviewer 为空不豁免。
func AuthorIsReviewer(c Commit, reviewer string, byGitAuthor map[string]string) bool {
	reviewer = strings.ToLower(strings.TrimSpace(reviewer))
	if reviewer == "" {
		return false
	}
	for _, raw := range []string{c.AuthorName, c.AuthorEmail} {
		k := strings.ToLower(strings.TrimSpace(raw))
		if k == "" {
			continue
		}
		if mapped := byGitAuthor[k]; mapped != "" {
			if strings.ToLower(strings.TrimSpace(mapped)) == reviewer {
				return true
			}
		} else if k == reviewer {
			return true
		}
	}
	return false
}

// IsFixCommitWithWhitelist 判定（设计 7.3 + 作者管控）：作者黑名单 → 作者白名单（空则放行）→ 前缀黑名单 → 纯产物目录跳过 → 其余入修复池。
// 黑名单用于排除 VOD-SCAN 工具自身的开发提交（如 vodscan@local）；
// 白名单用于只收我方开发的修复（匹配 author name 或 email，大小写不敏感）。
func IsFixCommitWithWhitelist(c Commit, excludePrefixes, excludeAuthors, authorWhitelist []string) bool {
	email := strings.ToLower(strings.TrimSpace(c.AuthorEmail))
	name := strings.ToLower(strings.TrimSpace(c.AuthorName))
	for _, a := range excludeAuthors {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" && email == a {
			return false
		}
	}
	if len(authorWhitelist) > 0 {
		ok := false
		for _, w := range authorWhitelist {
			if w = strings.ToLower(strings.TrimSpace(w)); w != "" && (w == email || w == name) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	subject := strings.TrimSpace(c.Subject)
	for _, p := range excludePrefixes {
		if p = strings.TrimSpace(p); p != "" && strings.HasPrefix(subject, p) {
			return false
		}
	}
	if len(c.Files) > 0 {
		allArtifact := true
		for _, f := range c.Files {
			if !isArtifactPath(f) {
				allArtifact = false
				break
			}
		}
		if allArtifact {
			return false
		}
	}
	return true
}

func isArtifactPath(p string) bool {
	if artifactFiles[p] {
		return true
	}
	for _, d := range artifactDirs {
		// HasPrefix 覆盖仓根；Contains 覆盖多包仓（packages/<pkg>/.ohos-scan/ 等）
		if strings.HasPrefix(p, d) || strings.Contains(p, "/"+d) {
			return true
		}
	}
	return false
}

// unquoteGitPath 解码 git 的 C 风格引号路径（core.quotepath：非 ASCII 路径输出为
// "signed-hap/\347\201\260\347\233\222.hap" 形式）。无引号原样返回。
func unquoteGitPath(p string) string {
	if len(p) < 2 || p[0] != '"' || p[len(p)-1] != '"' {
		return p
	}
	s := p[1 : len(p)-1]
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '0', '1', '2', '3':
				// \NNN 八进制
				if i+3 < len(s) {
					if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
						b.WriteByte(byte(v))
						i += 3
						continue
					}
				}
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			case '"':
				b.WriteByte('"')
				i++
				continue
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case 't':
				b.WriteByte('\t')
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
