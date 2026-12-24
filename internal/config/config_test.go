// config 加载/校验测试：临时目录写真配置，覆盖正常加载、缺字段报错、默认值回填、多后端解析。
package config_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"scanfix/internal/config"
)

// writeConfig 把 JSON 文本写到临时文件并返回路径。
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestLoadValid 正常加载：各段字段原样读入。
func TestLoadValid(t *testing.T) {
	p := writeConfig(t, `{
		"server": {"addr": ":9090", "db_path": "/tmp/x.db", "log_level": "debug"},
		"users": [{"username": "admin", "password": "123456", "role": "admin"},
		          {"username": "dev1", "password": "123456", "role": "dev"}],
		"tokens": [{"name": "ops", "token": "tok-1", "role": "admin"}],
		"git": {"username": "u", "token": "gittok", "repos_dir": "/tmp/repos"},
		"sync": {"interval_minutes": 15, "daily_time": "02:30", "concurrency": 4},
		"aggregate": {"window_hours": 48, "jaccard": 0.6, "title_ratio": 0.8}
	}`)
	c, err := config.Load(p)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if c.Server.Addr != ":9090" || c.Server.DBPath != "/tmp/x.db" {
		t.Errorf("server 段未读入: %+v", c.Server)
	}
	if len(c.Users) != 2 || c.Users[0].Username != "admin" {
		t.Errorf("users 段未读入: %+v", c.Users)
	}
	if c.Sync.IntervalMinutes != 15 || c.Sync.DailyTime != "02:30" || c.Sync.Concurrency != 4 {
		t.Errorf("sync 段未读入: %+v", c.Sync)
	}
	if c.Aggregate.WindowHours != 48 || c.Aggregate.JaccardThreshold != 0.6 || c.Aggregate.TitleRatio != 0.8 {
		t.Errorf("aggregate 段未读入: %+v", c.Aggregate)
	}
	if c.SlogLevel() != slog.LevelDebug {
		t.Errorf("log_level=debug 未生效: %v", c.SlogLevel())
	}
	tok, ok := c.FindToken("tok-1")
	if !ok || tok.Name != "ops" {
		t.Errorf("FindToken 未命中: ok=%v", ok)
	}
	if _, ok := c.FindToken("nope"); ok {
		t.Error("FindToken 不应命中不存在的 token")
	}
}

// TestLoadDefaults 空配置走默认值（只列影响运行的关键默认）。
func TestLoadDefaults(t *testing.T) {
	c, err := config.Load(writeConfig(t, `{}`))
	if err != nil {
		t.Fatalf("空配置应可加载: %v", err)
	}
	if c.Server.Addr != ":8081" {
		t.Errorf("Addr 默认 = %q, want :8081", c.Server.Addr)
	}
	if c.Server.DBPath != "./data/app.db" {
		t.Errorf("DBPath 默认 = %q", c.Server.DBPath)
	}
	if c.Server.BackupDir != "./backups" || c.Server.BackupKeep != 30 {
		t.Errorf("备份默认 = %q/%d", c.Server.BackupDir, c.Server.BackupKeep)
	}
	if c.Server.AuditHotDays != 30 || c.Server.AuditArchiveDir != filepath.Join("data", "audit-archive") {
		t.Errorf("审计归档默认 = %q/%d", c.Server.AuditArchiveDir, c.Server.AuditHotDays)
	}
	if c.BackupInterval() != 24*time.Hour {
		t.Errorf("BackupInterval 默认 = %v", c.BackupInterval())
	}
	if c.SessionTTL() != 168*time.Hour {
		t.Errorf("SessionTTL 默认 = %v", c.SessionTTL())
	}
	if c.Git.ReposDir != "./data/repos" {
		t.Errorf("ReposDir 默认 = %q", c.Git.ReposDir)
	}
	if c.Git.BlobFilter != "blob:limit=1m" {
		t.Errorf("BlobFilter 默认 = %q", c.Git.BlobFilter)
	}
	if c.Sync.IntervalMinutes != 30 || c.Sync.Concurrency != 2 {
		t.Errorf("sync 默认 = %dmin/%d并发", c.Sync.IntervalMinutes, c.Sync.Concurrency)
	}
	if c.OpenCode.Bin != "opencode" || c.OpenCode.MaxEntries != 80 || c.OpenCode.DiffKB != 24 || c.OpenCode.DebounceMinutes != 10 {
		t.Errorf("opencode 默认 = %+v", c.OpenCode)
	}
	if c.OpenCodeTimeout() != 10*time.Minute {
		t.Errorf("OpenCodeTimeout 默认 = %v", c.OpenCodeTimeout())
	}
	if c.Aggregate.WindowHours != 72 || c.Aggregate.JaccardThreshold != 0.5 || c.Aggregate.TitleRatio != 0.7 {
		t.Errorf("aggregate 默认 = %+v", c.Aggregate)
	}
	// 指针型开关默认：all_branches/pr_grouping 默认开，commit_scan 默认关
	if !c.SyncAllBranches() {
		t.Error("SyncAllBranches 默认应为 true")
	}
	if !c.SyncPRGrouping() {
		t.Error("SyncPRGrouping 默认应为 true")
	}
	if c.SyncCommitScan() {
		t.Error("SyncCommitScan 默认应为 false")
	}
	// 指针显式 false/true 时按配置走
	c2, err := config.Load(writeConfig(t, `{"sync": {"all_branches": false, "commit_scan": true, "pr_grouping": false}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c2.SyncAllBranches() || !c2.SyncCommitScan() || c2.SyncPRGrouping() {
		t.Errorf("显式开关未生效: all=%v scan=%v pr=%v", c2.SyncAllBranches(), c2.SyncCommitScan(), c2.SyncPRGrouping())
	}
}

// TestLoadFileErrors 文件缺失 / JSON 损坏要报错。
func TestLoadFileErrors(t *testing.T) {
	if _, err := config.Load(filepath.Join(t.TempDir(), "nope.json")); err == nil {
		t.Error("缺失文件应报错")
	}
	if _, err := config.Load(writeConfig(t, `{invalid json`)); err == nil {
		t.Error("坏 JSON 应报错")
	}
}

// TestLoadValidationErrors 字段校验：逐条断言拒绝原因。
func TestLoadValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"user 缺密码", `{"users": [{"username": "a", "role": "admin"}]}`},
		{"user 非法角色", `{"users": [{"username": "a", "password": "p", "role": "root"}]}`},
		{"user 重名", `{"users": [{"username": "a", "password": "p", "role": "admin"}, {"username": "a", "password": "p", "role": "dev"}]}`},
		{"users 非空无 admin", `{"users": [{"username": "a", "password": "p", "role": "dev"}]}`},
		{"token 为空", `{"tokens": [{"name": "x", "role": "admin"}]}`},
		{"token 角色非 admin", `{"tokens": [{"name": "x", "token": "t", "role": "dev"}]}`},
		{"token 重复", `{"tokens": [{"name": "x", "token": "t", "role": "admin"}, {"name": "y", "token": "t", "role": "admin"}]}`},
		{"坏 backup_interval", `{"server": {"backup_interval": "not-a-duration"}}`},
		{"坏 session_ttl", `{"server": {"session_ttl": "abc"}}`},
		{"坏 opencode.timeout", `{"opencode": {"timeout": "xyz"}}`},
		{"daily_time 多段串被 Sscanf 静默截断的回归", `{"sync": {"daily_time": "2:3:4:5"}}`},
		{"daily_time 小时越界", `{"sync": {"daily_time": "25:00"}}`},
		{"daily_time 缺前导零", `{"sync": {"daily_time": "2:30"}}`},
	}
	for _, tc := range cases {
		if _, err := config.Load(writeConfig(t, tc.body)); err == nil {
			t.Errorf("%s: 应报错", tc.name)
		}
	}
	// 合法 HH:MM 放行
	if c, err := config.Load(writeConfig(t, `{"sync": {"daily_time": "02:30"}}`)); err != nil || c.Sync.DailyTime != "02:30" {
		t.Errorf("合法 daily_time 应放行: %v", err)
	}
}

// TestBlobFilterOff blob_filter 显式 "off"（大小写不敏感）禁用 partial clone。
func TestBlobFilterOff(t *testing.T) {
	c, err := config.Load(writeConfig(t, `{"git": {"blob_filter": "OFF"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Git.BlobFilter != "" {
		t.Errorf("blob_filter=off 应归一为空串，实际 %q", c.Git.BlobFilter)
	}
}

// TestResolvedBackends backends 多后端解析：非空按配置返回，空退化为 opencode 单后端。
func TestResolvedBackends(t *testing.T) {
	c, err := config.Load(writeConfig(t, `{"opencode": {"backends": [
		{"name": "kimi", "bin": "pi", "args": ["-p", "--model", "kimi-for-coding"]},
		{"name": "volc", "bin": "pi", "args": ["-p", "--model", "volceapi"]}
	], "strategy": "roundrobin"}}`))
	if err != nil {
		t.Fatal(err)
	}
	bs := c.ResolvedBackends()
	if len(bs) != 2 || bs[0].Name != "kimi" || bs[1].Name != "volc" {
		t.Fatalf("多后端未读入: %+v", bs)
	}
	if len(bs[0].Args) != 3 || bs[0].Args[0] != "-p" {
		t.Errorf("args 未读入: %+v", bs[0].Args)
	}
	if c.ResolvedStrategy() != "roundrobin" {
		t.Errorf("strategy=roundrobin 未生效: %q", c.ResolvedStrategy())
	}

	// 空 backends：退化为 {bin, ["run"]} 单后端（向后兼容旧语义）
	c2, err := config.Load(writeConfig(t, `{"opencode": {"bin": "pi"}}`))
	if err != nil {
		t.Fatal(err)
	}
	bs2 := c2.ResolvedBackends()
	if len(bs2) != 1 || bs2[0].Bin != "pi" || len(bs2[0].Args) != 1 || bs2[0].Args[0] != "run" {
		t.Errorf("单后端退化错误: %+v", bs2)
	}
	if c2.ResolvedStrategy() != "fallback" {
		t.Errorf("strategy 默认应为 fallback，实际 %q", c2.ResolvedStrategy())
	}
	// 非法 strategy 也回落 fallback
	c3, err := config.Load(writeConfig(t, `{"opencode": {"strategy": "weird"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c3.ResolvedStrategy() != "fallback" {
		t.Errorf("非法 strategy 应回落 fallback，实际 %q", c3.ResolvedStrategy())
	}
}

// TestPRPullTimesConfig PR 独立拉取时点校验（sync.pr_pull_times）。
func TestPRPullTimesConfig(t *testing.T) {
	for _, bad := range []string{
		`{"sync": {"pr_pull_times": ["25:05"]}}`,
		`{"sync": {"pr_pull_times": ["8:05"]}}`,
		`{"sync": {"pr_pull_times": ["08:05:01"]}}`,
	} {
		if _, err := config.Load(writeConfig(t, bad)); err == nil {
			t.Errorf("%s 应报错", bad)
		}
	}
	c, err := config.Load(writeConfig(t, `{"sync": {"pr_pull_times": ["08:05", "22:05"]}}`))
	if err != nil || len(c.Sync.PRPullTimes) != 2 {
		t.Errorf("合法时点应放行: %+v err=%v", c.Sync.PRPullTimes, err)
	}
}
