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
// 含 .ohos-scan（扫描产物）、outputs（HAP 输出）、bug_demo/example_scan/ohos_graybox（三条线的 demo 工程）、fix_verify。
var artifactDirs = []string{".ohos-scan/", "outputs/", "bug_demo/", "example_scan/", "ohos_graybox/", "fix_verify/"}

// BaselineSHA 找「产物基线 commit」：分支上最后一次变更产物目录的 commit。
// 无产物提交时返回 ("", nil)。基线一经入库不前移（防 VOD-SCAN 补推产物漏收修复）。
func (m *Mirror) BaselineSHA(ctx context.Context, mng *Manager, branch string) (string, error) {
	out, err := mng.run(ctx, "", "-C", m.Dir, "log", "-1", "--format=%H", branch,
		"--", ".ohos-scan/", "outputs/", "bug_demo/")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// NewCommits 列出 baseline 之后（不含 baseline）到分支头的全部 commit，按时间正序。
// baseline 为空时返回空（无产物基线即无修复池）。
func (m *Mirror) NewCommits(ctx context.Context, mng *Manager, branch, baseline string) ([]Commit, error) {
	if baseline == "" {
		return nil, nil
	}
	out, err := mng.run(ctx, "", "-C", m.Dir, "log", "--reverse",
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
			c.Files = append(c.Files, parts[2])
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

// IsFixCommit 三级判定（设计 7.3）：作者黑名单 → 前缀黑名单 → 纯产物目录跳过 → 其余入修复池。
// 作者黑名单用于排除 VOD-SCAN 工具自身的开发提交（如 vodscan@local，message 无规律前缀挡不住）。
func IsFixCommit(c Commit, excludePrefixes, excludeAuthors []string) bool {
	email := strings.ToLower(strings.TrimSpace(c.AuthorEmail))
	for _, a := range excludeAuthors {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" && email == a {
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
	for _, d := range artifactDirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}
