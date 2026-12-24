// Package config 负责从 config.json 读取账号种子/运维 Token/服务参数与同步、AI 预审配置（明文）并校验。
// 设计：users 段仅在 DB users 表为空时作启动种子（播种后即失效，权限设计 §4 种子规则）；
// tokens 段是我方运维 token（role 必须 admin，不走用户体系）。
package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// User 一个登录账号（明文密码）。username 为唯一键。
type User struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Role     string `json:"role"` // admin | dev | test
}

// Token 一个自动化 API Token（明文）。
type Token struct {
	Name  string `json:"name"`
	Token string `json:"token"`
	Role  string `json:"role"` // admin | dev | test
}

// Git 拉取私仓所需的 GitCode 凭证与 mirror 存放位置。
type Git struct {
	Username   string `json:"username"` // GitCode 用户名（https 拉取用）
	Token      string `json:"token"`    // GitCode Access Token
	ReposDir   string `json:"repos_dir"`
	BlobFilter string `json:"blob_filter"` // partial clone blob 过滤器，默认 blob:limit=1m（HAP/LFS 实体等大 blob 不落地）；"off" 禁用
}

// Sync 定时同步参数。
type Sync struct {
	IntervalMinutes       int      `json:"interval_minutes"`        // 定时拉取周期（分钟），<=0 关闭；daily_time 非空时被定点调度取代
	DailyTime             string   `json:"daily_time"`              // 每天定点同步（本地时间 HH:MM，如 "02:30"；非空则忽略 interval_minutes 周期，手动同步不受影响）
	RoundTimeoutMinutes   int      `json:"round_timeout_minutes"`   // 单轮全量同步预算（分钟），<=0 默认 120
	Concurrency           int      `json:"concurrency"`             // 多库并行拉取上限
	ExcludePrefixes       string   `json:"exclude_prefixes"`        // 修复 commit 识别时排除的 message 前缀（逗号分隔）
	ExcludeAuthors        string   `json:"exclude_authors"`         // 排除的作者 email（逗号分隔，如 vodscan@local 工具提交）
	PRAutoPull            bool     `json:"pr_auto_pull"`            // 同步末尾自动拉取原库 PR（二期白名单方案）
	PRAuthorWhitelist     string   `json:"pr_author_whitelist"`     // PR 作者白名单（GitCode login，逗号分隔；空=不过滤）。非白名单作者的自动 PR 不收且清理；人工录入不受限
	PRSinceDays           int      `json:"pr_since_days"`           // >0 时只收「最近 N 天创建的」+ 全部 open 的 PR；0=按库登记时间过滤
	AllBranches           *bool    `json:"all_branches"`            // 全分支增量收集（fix_* 等修复分支/版本基分支直推的修复也入池），默认 true
	CommitAuthorWhitelist string   `json:"commit_author_whitelist"` // 修复 commit 作者白名单（author name 或 email，逗号分隔；空=不过滤）。非白名单作者的 commit 不入池且同步时清理存量
	CommitScan            *bool    `json:"commit_scan"`             // 老 B 仓 commit 扫描建组总开关，默认 false（PR 驱动后关闭，spec D4）
	PRGrouping            *bool    `json:"pr_grouping"`             // PR 驱动建组（默认开；关=只收 PR 不建组，纯观察）
	AutoDiscover          bool     `json:"auto_discover"`           // 组织仓+日期分支自动发现注册（待人工确认，编辑保存即确认），默认关
	DiscoverOrg           string   `json:"discover_org"`            // 自动发现的 GitCode 组织（默认 example-scan）
	DiscoverExclude       string   `json:"discover_exclude"`        // 自动发现排除的仓名（逗号分隔，如测试用例仓等非扫描对象）
	PRPullTimes           []string `json:"pr_pull_times"`           // PR 独立定时拉取时点（本地时间 HH:MM 列表，如 08:05/09:05.../22:05；空=仅随全量同步，2026-10-28 用户定）
}

// PrecheckBackend 一个预审后端（CLI 调用方式；按序降级或轮换分路由）。
type PrecheckBackend struct {
	Name string   `json:"name"` // 展示用（日志/结果记录）
	Bin  string   `json:"bin"`  // 可执行路径（pi / opencode）
	Args []string `json:"args"` // 固定参数（prompt 作为最后一个位置参数追加）
}

// OpenCode AI 预审后端（服务器需装 opencode/pi CLI 并保持登录）。
// backends 为空时退化为单后端 {bin, ["run"]}（opencode 旧语义，向后兼容）。
type OpenCode struct {
	Bin             string            `json:"bin"`              // 可执行路径，默认 opencode（backends 为空时生效）
	Timeout         string            `json:"timeout"`          // 单次预审超时，默认 10m
	MaxEntries      int               `json:"max_entries"`      // prompt 候选条目上限，默认 80
	DiffKB          int               `json:"diff_kb"`          // diff 截断 KB，默认 24
	DebounceMinutes int               `json:"debounce_minutes"` // 同库预审合并窗口（分钟），默认 10
	Backends        []PrecheckBackend `json:"backends"`         // 多后端（pi 双 provider 等）
	Strategy        string            `json:"strategy"`         // fallback（按序降级，默认）| roundrobin（轮换分路由）
}

// ResolvedBackends 解析后的后端列表（空则退化为 opencode 单后端）。
func (c *Config) ResolvedBackends() []PrecheckBackend {
	if len(c.OpenCode.Backends) > 0 {
		return c.OpenCode.Backends
	}
	return []PrecheckBackend{{Name: "opencode", Bin: c.OpenCode.Bin, Args: []string{"run"}}}
}

// SyncAllBranches 是否启用全分支增量收集（默认 true，显式 false 关闭）。
func (c *Config) SyncAllBranches() bool {
	return c.Sync.AllBranches == nil || *c.Sync.AllBranches
}

// SyncCommitScan 老 B 仓 commit 扫描建组（默认关，PR 驱动替代；spec docs/pr-driven-fixgroups.md D4）。
func (c *Config) SyncCommitScan() bool {
	return c.Sync.CommitScan != nil && *c.Sync.CommitScan
}

// SyncPRGrouping PR 驱动建组（默认开；关=只收 PR 不建组）。
func (c *Config) SyncPRGrouping() bool {
	return c.Sync.PRGrouping == nil || *c.Sync.PRGrouping
}

// ResolvedStrategy 预审调度策略（默认 fallback）。
func (c *Config) ResolvedStrategy() string {
	if c.OpenCode.Strategy == "roundrobin" {
		return "roundrobin"
	}
	return "fallback"
}

// Aggregate 修复组聚合参数（设计 8.1）。
type Aggregate struct {
	WindowHours      int     `json:"window_hours"` // 时间窗口（小时），默认 72
	JaccardThreshold float64 `json:"jaccard"`      // 文件集合 Jaccard 阈值，默认 0.5
	TitleRatio       float64 `json:"title_ratio"`  // 标题编辑距离相似度阈值，默认 0.7
}

// Server 服务运行参数。
type Server struct {
	Addr            string `json:"addr"`
	DBPath          string `json:"db_path"`
	BackupDir       string `json:"backup_dir"`
	BackupInterval  string `json:"backup_interval"` // 形如 "24h"
	BackupKeep      int    `json:"backup_keep"`
	AuditArchiveDir string `json:"audit_archive_dir"`        // 审计按月归档目录，默认 <db目录>/audit-archive（放 data 下避免被备份清理脚本误删）
	AuditHotDays    int    `json:"audit_hot_days"`           // 主库审计热保留天数，默认 30（一个月）；超期历史按月归档留存不删数据
	AuditAutoRun    *bool  `json:"audit_auto_run,omitempty"` // 是否启用后台自动归档，默认 true（false 时仍保留对已有归档文件的读取能力，不会漏查已归档数据）
	SessionTTL      string `json:"session_ttl"`              // 形如 "168h"
	LogLevel        string `json:"log_level"`                // debug|info|warn|error，默认 info
	LogFormat       string `json:"log_format"`               // text|json，默认 text

	// HTTPS（无域名 IP 直连场景：用自签名证书）
	TLSEnabled   bool     `json:"tls_enabled"`
	TLSCert      string   `json:"tls_cert"`
	TLSKey       string   `json:"tls_key"`
	TLSHosts     []string `json:"tls_hosts"`
	HTTPRedirect string   `json:"http_redirect"`
}

// Config 整个配置文件。
type Config struct {
	Server    Server    `json:"server"`
	Users     []User    `json:"users"`
	Tokens    []Token   `json:"tokens"`
	Git       Git       `json:"git"`
	Sync      Sync      `json:"sync"`
	OpenCode  OpenCode  `json:"opencode"`
	Aggregate Aggregate `json:"aggregate"`

	backupInterval  time.Duration
	sessionTTL      time.Duration
	opencodeTimeout time.Duration
}

// dailyTimeRe 严格 HH:MM（24 小时制）。
var dailyTimeRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// Load 读取并校验配置文件。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}
	if err := c.normalizeAndValidate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func validRole(r string) bool { return r == "admin" || r == "dev" || r == "test" }

func (c *Config) normalizeAndValidate() error {
	if c.Server.Addr == "" {
		c.Server.Addr = ":8081"
	}
	if c.Server.DBPath == "" {
		c.Server.DBPath = "./data/app.db"
	}
	if c.Server.BackupDir == "" {
		c.Server.BackupDir = "./backups"
	}
	if c.Server.AuditArchiveDir == "" {
		c.Server.AuditArchiveDir = filepath.Join(filepath.Dir(c.Server.DBPath), "audit-archive")
	}
	if c.Server.AuditHotDays <= 0 {
		c.Server.AuditHotDays = 30
	}
	if c.Server.BackupKeep <= 0 {
		c.Server.BackupKeep = 30
	}
	var err error
	if c.Server.BackupInterval == "" {
		c.Server.BackupInterval = "24h"
	}
	if c.backupInterval, err = time.ParseDuration(c.Server.BackupInterval); err != nil {
		return fmt.Errorf("server.backup_interval 非法: %w", err)
	}
	if c.Server.SessionTTL == "" {
		c.Server.SessionTTL = "168h"
	}
	if c.sessionTTL, err = time.ParseDuration(c.Server.SessionTTL); err != nil {
		return fmt.Errorf("server.session_ttl 非法: %w", err)
	}
	if c.Server.TLSEnabled {
		if c.Server.TLSCert == "" {
			c.Server.TLSCert = "./certs/server.crt"
		}
		if c.Server.TLSKey == "" {
			c.Server.TLSKey = "./certs/server.key"
		}
	}

	// users 段仅作启动种子（DB users 表为空时迁入）：可为空（DB 已有账号时不再生效）；
	// 非空时逐条校验且至少一个 admin（保证首启可登录）。
	seen := map[string]bool{}
	admins := 0
	for i, u := range c.Users {
		if u.Username == "" || u.Password == "" {
			return fmt.Errorf("config.users[%d] username/password 不能为空", i)
		}
		if !validRole(u.Role) {
			return fmt.Errorf("config.users[%d] role 非法(%q)，应为 admin|dev|test", i, u.Role)
		}
		if seen[u.Username] {
			return fmt.Errorf("config.users 中 username 重复: %q", u.Username)
		}
		seen[u.Username] = true
		if u.Role == "admin" {
			admins++
		}
	}
	if len(c.Users) > 0 && admins == 0 {
		return fmt.Errorf("config.users 中至少需要一个 admin")
	}
	// tokens 是我方运维 token：role 必须 admin（权限设计 §4）。
	tseen := map[string]bool{}
	for i, t := range c.Tokens {
		if t.Token == "" {
			return fmt.Errorf("config.tokens[%d] token 不能为空", i)
		}
		if t.Role != "admin" {
			return fmt.Errorf("config.tokens[%d] role 非法(%q)：运维 token 必须为 admin", i, t.Role)
		}
		if tseen[t.Token] {
			return fmt.Errorf("config.tokens 中 token 重复")
		}
		tseen[t.Token] = true
	}

	if c.Git.ReposDir == "" {
		c.Git.ReposDir = "./data/repos"
	}
	// blob_filter 默认 blob:limit=1m（>1M blob 不落地，懒拉取兜底）；显式 "off" 禁用
	if c.Git.BlobFilter == "" {
		c.Git.BlobFilter = "blob:limit=1m"
	} else if strings.EqualFold(c.Git.BlobFilter, "off") {
		c.Git.BlobFilter = ""
	}
	if c.Sync.IntervalMinutes == 0 {
		c.Sync.IntervalMinutes = 30
	}
	// daily_time 严格校验 HH:MM（Sscanf 只消费前两段，"2:3:4:5" 会被静默接受为 02:03——2026-10-26 口径修正）
	if c.Sync.DailyTime != "" {
		if !dailyTimeRe.MatchString(c.Sync.DailyTime) {
			return fmt.Errorf("sync.daily_time 非法(%q)：应为 HH:MM（24 小时制，如 02:30）", c.Sync.DailyTime)
		}
	}
	for _, t := range c.Sync.PRPullTimes {
		if !dailyTimeRe.MatchString(t) {
			return fmt.Errorf("sync.pr_pull_times 含非法时点(%q)：应为 HH:MM（24 小时制，如 08:05）", t)
		}
	}
	if c.Sync.Concurrency <= 0 {
		c.Sync.Concurrency = 2
	}
	if c.OpenCode.Bin == "" {
		c.OpenCode.Bin = "opencode"
	}
	if c.OpenCode.Timeout == "" {
		c.OpenCode.Timeout = "10m"
	}
	if c.OpenCode.MaxEntries <= 0 {
		c.OpenCode.MaxEntries = 80
	}
	if c.OpenCode.DiffKB <= 0 {
		c.OpenCode.DiffKB = 24
	}
	if c.OpenCode.DebounceMinutes <= 0 {
		c.OpenCode.DebounceMinutes = 10
	}
	if c.Aggregate.WindowHours <= 0 {
		c.Aggregate.WindowHours = 72
	}
	if c.Aggregate.JaccardThreshold <= 0 {
		c.Aggregate.JaccardThreshold = 0.5
	}
	if c.Aggregate.TitleRatio <= 0 {
		c.Aggregate.TitleRatio = 0.7
	}
	if c.opencodeTimeout, err = time.ParseDuration(c.OpenCode.Timeout); err != nil {
		return fmt.Errorf("opencode.timeout 非法: %w", err)
	}
	return nil
}

// SlogLevel 解析日志级别（默认 info）。
func (c *Config) SlogLevel() slog.Level {
	switch strings.ToLower(c.Server.LogLevel) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// BackupInterval 已解析的备份周期。
func (c *Config) BackupInterval() time.Duration { return c.backupInterval }

// AuditAutoEnabled 是否启用后台自动审计归档（默认 true；显式 false 只停后台搬移，已归档文件仍可查询）。
func (c *Config) AuditAutoEnabled() bool {
	return c.Server.AuditAutoRun == nil || *c.Server.AuditAutoRun
}

// SessionTTL 已解析的会话有效期。
func (c *Config) SessionTTL() time.Duration { return c.sessionTTL }

// OpenCodeTimeout 已解析的预审超时。
func (c *Config) OpenCodeTimeout() time.Duration { return c.opencodeTimeout }

// FindToken 按 token 明文查 Token。
func (c *Config) FindToken(token string) (*Token, bool) {
	for i := range c.Tokens {
		if c.Tokens[i].Token == token {
			return &c.Tokens[i], true
		}
	}
	return nil, false
}
