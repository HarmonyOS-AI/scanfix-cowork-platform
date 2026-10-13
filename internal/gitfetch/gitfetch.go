// Package gitfetch 负责私仓 mirror 的克隆/更新/清理，以及用 git show/ls-tree/log
// 在不 checkout 的前提下读取扫描产物与修复 commit。
// 凭证卫生：GitCode token 只注入 remote URL，任何对外返回的错误/日志一律 redact。
package gitfetch

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Manager 管理 reposDir 下的所有库 mirror。
type Manager struct {
	ReposDir   string
	Username   string // GitCode 用户名（https 拉取用）
	Token      string // GitCode Access Token
	BlobFilter string // partial clone blob 过滤器（如 blob:limit=1m）；空=全量克隆

	mu   sync.Mutex
	libs map[string]*sync.Mutex // per-lib 互斥（Ensure/Update/Purge 防并发 clone 互删）
}

// libLock 取库的互斥锁。
func (m *Manager) libLock(name string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.libs == nil {
		m.libs = map[string]*sync.Mutex{}
	}
	l, ok := m.libs[name]
	if !ok {
		l = &sync.Mutex{}
		m.libs[name] = l
	}
	return l
}

// NewManager 创建 Manager。
func NewManager(reposDir, username, token, blobFilter string) *Manager {
	return &Manager{ReposDir: reposDir, Username: username, Token: token, BlobFilter: blobFilter}
}

// Mirror 一个库的本地 mirror 克隆。
type Mirror struct {
	Dir string // data/repos/<library>.git
}

// SanitizeName 把库名转成安全目录名（仅保留字母数字 . _ -，其余替换为 _）。
func SanitizeName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

func (m *Manager) mirrorDir(libName string) string {
	return filepath.Join(m.ReposDir, SanitizeName(libName)+".git")
}

// credURL 给 https 私仓地址注入凭证；非 https 或凭证缺失时原样返回。
func (m *Manager) credURL(raw string) string {
	if m.Username == "" || m.Token == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return raw
	}
	u.User = url.UserPassword(m.Username, m.Token)
	return u.String()
}

// redact 把输出中出现的 token 打码。
func (m *Manager) redact(s string) string {
	if m.Token != "" {
		s = strings.ReplaceAll(s, m.Token, "***")
	}
	return s
}

// run 执行 git 命令（禁止终端交互提示，输出统一 redact 后随错误返回）。
func (m *Manager) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		// 错误信息整体 redact：args 里可能含带凭证的 remote URL（token 防泄漏）
		return nil, fmt.Errorf("git %s 失败: %s (%w)", m.redact(strings.Join(args, " ")),
			m.redact(strings.TrimSpace(errb.String())), err)
	}
	return out.Bytes(), nil
}

// Ensure 确保库的 mirror 存在：不存在则 clone --mirror，存在则复用。
// 启用 blob 过滤器时，存量全量 mirror 会自动重克隆迁移（大 blob 不落地，懒拉取兜底）。
func (m *Manager) Ensure(ctx context.Context, libName, repoURL string) (*Mirror, error) {
	l := m.libLock(libName)
	l.Lock()
	defer l.Unlock()
	dir := m.mirrorDir(libName)
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
		if m.BlobFilter == "" || m.hasBlobFilter(ctx, dir) {
			return &Mirror{Dir: dir}, nil
		}
		slog.Info("mirror 未启用 blob 过滤器，重克隆迁移", "lib", libName, "filter", m.BlobFilter)
	}
	if err := os.MkdirAll(m.ReposDir, 0o755); err != nil {
		return nil, err
	}
	if err := m.cloneMirror(ctx, libName, repoURL, dir); err != nil {
		return nil, err
	}
	return &Mirror{Dir: dir}, nil
}

// hasBlobFilter 检查 mirror 是否已是 partial clone（服务器接受了过滤器）。
func (m *Manager) hasBlobFilter(ctx context.Context, dir string) bool {
	out, err := m.run(ctx, "", "-C", dir, "config", "remote.origin.partialclonefilter")
	return err == nil && strings.TrimSpace(string(out)) != ""
}

// cloneMirror clone 到临时目录后原子换名替换目标目录（失败保留旧 mirror）。
func (m *Manager) cloneMirror(ctx context.Context, libName, repoURL, dir string) error {
	tmp := dir + ".tmp-clone"
	_ = os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args := []string{"clone", "--mirror"}
	if m.BlobFilter != "" {
		args = append(args, "--filter="+m.BlobFilter)
	}
	args = append(args, m.credURL(repoURL), tmp)
	if _, err := m.run(ctx, "", args...); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	// 服务器不支持 filter 时 git 仅警告并静默全量克隆，显式校验防无声退化
	if m.BlobFilter != "" && !m.hasBlobFilter(ctx, tmp) {
		slog.Warn("服务器未接受 blob 过滤器，mirror 为全量克隆", "lib", libName, "filter", m.BlobFilter)
	}
	// 换名替换：旧目录先挪开，新目录落位，最后清旧目录（目标目录几乎无缺失窗口）
	old := dir + ".old-swap"
	_ = os.RemoveAll(old)
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, old); err != nil {
			_ = os.RemoveAll(tmp)
			return fmt.Errorf("替换 mirror 失败: %w", err)
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.Rename(old, dir) // 尽力还原
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("替换 mirror 失败: %w", err)
	}
	_ = os.RemoveAll(old)
	return nil
}

// OpenExisting 打开已存在的 mirror（未克隆过的库返回 nil, nil——自动发现等只读场景用，不触发 clone）。
func (m *Manager) OpenExisting(libName string) (*Mirror, error) {
	dir := m.mirrorDir(libName)
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return nil, nil
	}
	return &Mirror{Dir: dir}, nil
}

// Purge 删除库的 mirror 物理目录（删库时调用）。
func (m *Manager) Purge(libName string) error {
	l := m.libLock(libName)
	l.Lock()
	defer l.Unlock()
	return os.RemoveAll(m.mirrorDir(libName))
}

// Update 拉取远端最新（git remote update --prune）。
func (m *Mirror) Update(ctx context.Context, mng *Manager) error {
	l := mng.libLock(strings.TrimSuffix(filepath.Base(m.Dir), ".git"))
	l.Lock()
	defer l.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	_, err := mng.run(ctx, "", "-C", m.Dir, "remote", "update", "--prune")
	return err
}

// HeadSHA 返回分支头 commit；分支不存在时返回 ("", nil)。
func (m *Mirror) HeadSHA(ctx context.Context, mng *Manager, branch string) (string, error) {
	out, err := mng.run(ctx, "", "-C", m.Dir, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		// rev-parse --verify 对不存在的 ref 报错，按「无此分支」处理
		return "", nil
	}
	return strings.TrimSpace(string(out)), nil
}

// Show 读分支上某文件内容；不存在返回 (nil, false, nil)。
func (m *Mirror) Show(ctx context.Context, mng *Manager, branch, path string) ([]byte, bool, error) {
	out, err := mng.run(ctx, "", "-C", m.Dir, "show", branch+":"+path)
	if err != nil {
		if strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "exists on disk, but not in") {
			return nil, false, nil
		}
		return nil, false, err
	}
	return out, true, nil
}

// LsTreeDirs 列出分支上 prefix 目录的直接子项名（非递归，含目录；用于多包仓产物路径探测）。
func (m *Mirror) LsTreeDirs(ctx context.Context, mng *Manager, branch, prefix string) ([]string, error) {
	args := []string{"-C", m.Dir, "ls-tree", "--name-only", branch}
	if prefix != "" {
		args = append(args, "--", strings.TrimSuffix(prefix, "/")+"/")
	}
	out, err := mng.run(ctx, "", args...)
	if err != nil {
		return nil, err
	}
	dirs := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			dirs = append(dirs, line)
		}
	}
	return dirs, nil
}

// LsTree 列出分支上 prefix 目录下的全部文件相对路径（递归）。
func (m *Mirror) LsTree(ctx context.Context, mng *Manager, branch, prefix string) ([]string, error) {
	args := []string{"-C", m.Dir, "ls-tree", "-r", "--name-only", branch}
	if prefix != "" {
		args = append(args, "--", strings.TrimSuffix(prefix, "/")+"/")
	}
	out, err := mng.run(ctx, "", args...)
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files = append(files, line)
		}
	}
	return files, nil
}

// ListBranches 列出 mirror 全部分支名（refs/heads）。
func (m *Mirror) ListBranches(ctx context.Context, mng *Manager) ([]string, error) {
	out, err := mng.run(ctx, "", "-C", m.Dir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, err
	}
	branches := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			branches = append(branches, line)
		}
	}
	return branches, nil
}

// CommitTime 取 commit 时间（Unix 秒）。
func (m *Mirror) CommitTime(ctx context.Context, mng *Manager, sha string) (int64, error) {
	out, err := mng.run(ctx, "", "-C", m.Dir, "log", "-1", "--format=%at", sha)
	if err != nil {
		return 0, err
	}
	t, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return t, nil
}

// CommitAuthor 取 commit 作者名（%an；批次推送人=产物基线 commit 作者）。
func (m *Mirror) CommitAuthor(ctx context.Context, mng *Manager, sha string) (string, error) {
	out, err := mng.run(ctx, "", "-C", m.Dir, "log", "-1", "--format=%an", sha)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Diff 取 commit 的 message+diff 全文（预审输入；调用方控制截断）。
func (m *Mirror) Diff(ctx context.Context, mng *Manager, sha string) (string, error) {
	out, err := mng.run(ctx, "", "-C", m.Dir, "show", "--format=%s%n%an <%ae>%n%ad%n", sha)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
