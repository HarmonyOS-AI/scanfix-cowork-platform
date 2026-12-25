// Package auth 提供 DB 账号（bcrypt）登录校验与持久化会话（内存缓存 + SQLite auth_sessions 表，重启不掉登录）。
// 角色模型：我方 admin（全局）/ viewer（只读）/ dev / test；供应商 vendor_admin（三合一）/ dev / test。
// 会话每请求按 username 回查 DB users——停用/改角色即时生效。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"scanfix/internal/config"
	"scanfix/internal/store"
)

// CookieName 会话 cookie 名。
const CookieName = "sfx_session"

// Identity 当前请求身份。
type Identity struct {
	Username        string
	Name            string // 姓名（取最近一条已通过账号申请的 name；空=无姓名记录），库级双责任人豁免匹配用
	Role            string // admin | viewer | dev | test | vendor_admin
	Org             string // ours | vendor
	VendorID        string // org=vendor 时的供应商公司 id
	MustChangePw    bool   // 首登强制改密（仅放行改密接口）
	SuggestChangePw bool   // 临时密码建议改密（登录后提示条，不强制）
	IsToken         bool   // true=API Token（config 运维 token），false=UI 会话
}

func (i *Identity) IsAdmin() bool       { return i != nil && i.Role == "admin" }
func (i *Identity) IsViewer() bool      { return i != nil && i.Role == "viewer" }
func (i *Identity) IsDev() bool         { return i != nil && i.Role == "dev" }
func (i *Identity) IsTest() bool        { return i != nil && i.Role == "test" }
func (i *Identity) IsVendorAdmin() bool { return i != nil && i.Role == "vendor_admin" }

// IsVendor 供应商阵营任意角色。
func (i *Identity) IsVendor() bool { return i != nil && i.Org == "vendor" }

// CanConfirmAsDev 是否可写「开发确认」列（admin 兼管；vendor_admin 三合一兼具 dev）。
func (i *Identity) CanConfirmAsDev() bool {
	return i.IsAdmin() || i.IsDev() || i.IsVendorAdmin()
}

// CanConfirmAsTest 是否可写「测试确认」列（admin 兼管；vendor_admin 三合一兼具 test）。
func (i *Identity) CanConfirmAsTest() bool {
	return i.IsAdmin() || i.IsTest() || i.IsVendorAdmin()
}

// CanWriteLibrary 库级写权限（权限 G3 §8，policy 判定的唯一入口）：
// admin/我方 dev|test 全局可写；viewer 全拒；供应商（含 vendor_admin）仅本方库
// （libraries.vendor_id 命中自己 VendorID；未分配库 vendorID 为空 → 供应商不可写）。
func (i *Identity) CanWriteLibrary(vendorID string) bool {
	if i == nil {
		return false
	}
	if i.IsAdmin() {
		return true
	}
	if i.IsViewer() {
		return false
	}
	if !i.IsVendor() {
		return i.IsDev() || i.IsTest()
	}
	return vendorID != "" && vendorID == i.VendorID
}

type session struct {
	username   string
	expires    time.Time
	lastDBSync time.Time // 上次把滑动过期时间回写 DB 的时刻（节流，避免每次请求都写库）
}

const (
	sessionDBSyncInterval = 5 * time.Minute
	sessionDBOpTimeout    = 3 * time.Second
)

// Manager 会话管理器（SQLite 持久化 + 内存缓存 + DB 用户实时回查）：进程重启后从 auth_sessions 表恢复，不掉登录。
// 锁顺序固定为 rehydrateMu → mu（从不反向）；mu 内绝不执行 SQL。
type Manager struct {
	cfg         *config.Config
	st          *store.Store
	ttl         time.Duration
	mu          sync.Mutex // 保护内存 map m.ses
	rehydrateMu sync.Mutex // 串行化「从 DB 恢复写回内存」与「登出/停用删内存+删 DB」，防止已登出 token 复活
	ses         map[string]*session
}

// NewManager 创建会话管理器。st 用于登录校验与会话实时回查（DB users 为主账号源）。
func NewManager(cfg *config.Config, st *store.Store) *Manager {
	m := &Manager{cfg: cfg, st: st, ttl: cfg.SessionTTL(), ses: map[string]*session{}}
	m.pruneExpiredDBSessions(time.Now())
	return m
}

// SessionTTL 会话有效期（登录 cookie 的 MaxAge 与服务端会话过期保持同源）。
func (m *Manager) SessionTTL() time.Duration { return m.ttl }

// Login 校验 DB 账号（bcrypt；disabled_at 非空拒登），成功则建会话返回 token 与用户。
// 用户名先过 ResolveLoginAlias：改名/姓名输入都能解析到当前用户名（管示例 与 demo_user 等价）。
func (m *Manager) Login(ctx context.Context, username, password string) (token string, u *store.DBUser, ok bool) {
	if resolved, err := m.st.ResolveLoginAlias(ctx, username); err == nil {
		username = resolved
	}
	u, err := m.st.GetUserByUsername(ctx, username)
	if err != nil || u == nil || u.DisabledAt != nil {
		return "", nil, false
	}
	if !store.CheckPassword(u.PasswordHash, password) {
		return "", nil, false
	}
	tok := randToken()
	now := time.Now()
	exp := now.Add(m.ttl)
	m.mu.Lock()
	m.ses[tok] = &session{username: u.Username, expires: exp, lastDBSync: now}
	m.mu.Unlock()
	// 持久化失败只降级「重启后不保留」，不阻断本次登录可用性
	m.upsertDBSession(tok, u.Username, exp)
	m.pruneExpiredDBSessions(now)
	return tok, u, true
}

// Logout 删除会话（同时清内存与持久化表，与缓存未命中的恢复路径互斥，重启后也不复活）。
func (m *Manager) Logout(token string) { m.removeSession(token) }

// removeSession 在 rehydrateMu 保护下原子删除内存项与 DB 行：恢复流程要么在其前完成（随后被本函数清掉），
// 要么在其后看到 DB 已无此行而直接放弃恢复。
func (m *Manager) removeSession(token string) {
	m.rehydrateMu.Lock()
	defer m.rehydrateMu.Unlock()
	m.mu.Lock()
	delete(m.ses, token)
	m.mu.Unlock()
	m.deleteDBSession(token)
}

// restoreFromDB 内存未命中（如进程刚重启）时从持久化表恢复会话，返回 username。
func (m *Manager) restoreFromDB(ctx context.Context, token string, now time.Time) (string, bool) {
	m.rehydrateMu.Lock()
	defer m.rehydrateMu.Unlock()

	m.mu.Lock()
	if cur, ok := m.ses[token]; ok { // 另一并发请求已先行恢复（或刚写入内存）
		if !now.Before(cur.expires) {
			m.mu.Unlock()
			m.deleteDBSession(token)
			return "", false
		}
		cur.expires = now.Add(m.ttl)
		uname, newExp := cur.username, cur.expires
		m.mu.Unlock()
		m.upsertDBSession(token, uname, newExp)
		return uname, true
	}
	m.mu.Unlock()

	qctx, cancel := context.WithTimeout(ctx, sessionDBOpTimeout)
	var uname string
	var expSec int64
	err := m.st.DB.QueryRowContext(qctx, `SELECT username, expires_at FROM auth_sessions WHERE token_hash=?`, sessionTokenHash(token)).Scan(&uname, &expSec)
	cancel()
	if err != nil {
		return "", false
	}
	if now.Unix() > expSec { // Unix 秒列向下截断：用严格 > 保证不提前过期（至多晚约 1 秒）
		m.deleteDBSession(token)
		return "", false
	}
	newExp := now.Add(m.ttl)
	m.mu.Lock()
	m.ses[token] = &session{username: uname, expires: newExp, lastDBSync: now}
	m.mu.Unlock()
	m.upsertDBSession(token, uname, newExp)
	return uname, true
}

// resolveSession 解析 cookie 会话（内存优先、未命中查 DB 恢复、滑动续期节流回写 + 每请求回查 DB 用户实时状态）。
// DB 查询在 mu 锁外执行；用户不存在/已停用 → 经 removeSession 清内存与 DB 并拒绝。
func (m *Manager) resolveSession(ctx context.Context, token string) (*Identity, bool) {
	now := time.Now()
	var username string

	m.mu.Lock()
	s, ok := m.ses[token]
	if ok {
		if !now.Before(s.expires) {
			m.mu.Unlock()
			m.removeSession(token)
			return nil, false
		}
		s.expires = now.Add(m.ttl) // 滑动续期
		needSync := now.Sub(s.lastDBSync) >= sessionDBSyncInterval
		if needSync {
			s.lastDBSync = now
		}
		username = s.username
		newExp := s.expires
		m.mu.Unlock()
		if needSync {
			// 只 UPDATE 已存在行（不 INSERT）：即使与并发登出交错，也不会把已删除的持久化行重新插回
			m.touchDBSession(token, newExp)
		}
	} else {
		m.mu.Unlock()
		var restored bool
		username, restored = m.restoreFromDB(ctx, token, now)
		if !restored {
			return nil, false
		}
	}

	u, err := m.st.GetUserByUsername(ctx, username)
	if err == nil && (u == nil || u.DisabledAt != nil) {
		m.removeSession(token)
		return nil, false
	}
	if err != nil || u == nil {
		return nil, false
	}
	return &Identity{
		Username:        u.Username,
		Name:            m.st.UserDisplayName(ctx, u.Username),
		Role:            u.Role,
		Org:             u.Org,
		VendorID:        u.VendorID,
		MustChangePw:    u.MustChangePw,
		SuggestChangePw: u.SuggestChangePw,
		IsToken:         false,
	}, true
}

// Resolve 从请求解析身份：优先 API Token（Authorization: Bearer / X-API-Token），否则 cookie 会话。
// config tokens 是我方运维 token（加载时已校验 role=admin），不走用户体系、无首登改密/停用语义。
func (m *Manager) Resolve(r *http.Request) (*Identity, bool) {
	if tok := apiToken(r); tok != "" {
		if t, ok := m.cfg.FindToken(tok); ok {
			return &Identity{Username: t.Name, Role: t.Role, Org: "ours", IsToken: true}, true
		}
		return nil, false
	}
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		return m.resolveSession(r.Context(), c.Value)
	}
	return nil, false
}

func apiToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); len(h) > 7 && (h[:7] == "Bearer " || h[:7] == "bearer ") {
		return h[7:]
	}
	return r.Header.Get("X-API-Token")
}

func sessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) upsertDBSession(token, username string, expires time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionDBOpTimeout)
	defer cancel()
	if _, err := m.st.DB.ExecContext(ctx,
		`INSERT INTO auth_sessions(token_hash, username, expires_at) VALUES(?,?,?)
		 ON CONFLICT(token_hash) DO UPDATE SET expires_at=excluded.expires_at`,
		sessionTokenHash(token), username, expires.Unix()); err != nil {
		slog.Warn("会话持久化写入失败（进程内会话仍有效）", "err", err.Error())
	}
}

// touchDBSession 周期滑动续期回写：只 UPDATE 不 INSERT，避免与登出删除交错时复活已删会话行。
func (m *Manager) touchDBSession(token string, expires time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionDBOpTimeout)
	defer cancel()
	if _, err := m.st.DB.ExecContext(ctx,
		`UPDATE auth_sessions SET expires_at=? WHERE token_hash=?`, expires.Unix(), sessionTokenHash(token)); err != nil {
		slog.Warn("会话过期时间同步失败（进程内会话仍有效）", "err", err.Error())
	}
}

func (m *Manager) deleteDBSession(token string) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionDBOpTimeout)
	defer cancel()
	if _, err := m.st.DB.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_hash=?`, sessionTokenHash(token)); err != nil {
		slog.Warn("会话持久化删除失败", "err", err.Error())
	}
}

func (m *Manager) pruneExpiredDBSessions(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionDBOpTimeout)
	defer cancel()
	if _, err := m.st.DB.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at < ?`, now.Unix()); err != nil {
		slog.Warn("过期会话清理失败", "err", err.Error())
	}
}

func randToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- request context ----

type ctxKey struct{}

// WithIdentity 把身份放进 context。
func WithIdentity(ctx context.Context, id *Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext 取出身份。
func FromContext(ctx context.Context) *Identity {
	id, _ := ctx.Value(ctxKey{}).(*Identity)
	return id
}
