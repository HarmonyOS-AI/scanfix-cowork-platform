// Package auth 提供 DB 账号（bcrypt）登录校验与进程内存会话（权限体系 G1，docs/permissions-design.md §5）。
// 角色模型：我方 admin（全局）/ viewer（只读）/ dev / test；供应商 vendor_admin（三合一）/ dev / test。
// 会话每请求按 username 回查 DB users——停用/改角色即时生效。
package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
//（libraries.vendor_id 命中自己 VendorID；未分配库 vendorID 为空 → 供应商不可写）。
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
	username string
	expires  time.Time
}

// Manager 会话管理器（内存会话 + DB 用户实时回查）。
type Manager struct {
	cfg *config.Config
	st  *store.Store
	ttl time.Duration
	mu  sync.Mutex
	ses map[string]*session
}

// NewManager 创建会话管理器。st 用于登录校验与会话实时回查（DB users 为主账号源）。
func NewManager(cfg *config.Config, st *store.Store) *Manager {
	return &Manager{cfg: cfg, st: st, ttl: cfg.SessionTTL(), ses: map[string]*session{}}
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
	m.mu.Lock()
	m.ses[tok] = &session{username: u.Username, expires: time.Now().Add(m.ttl)}
	m.mu.Unlock()
	return tok, u, true
}

// Logout 删除会话。
func (m *Manager) Logout(token string) {
	m.mu.Lock()
	delete(m.ses, token)
	m.mu.Unlock()
}

// resolveSession 解析 cookie 会话（滑动续期 + 每请求回查 DB 用户实时状态）。
// DB 查询在会话锁外执行（锁内只维护 expires）；用户不存在/已停用 → 删会话 401。
func (m *Manager) resolveSession(ctx context.Context, token string) (*Identity, bool) {
	m.mu.Lock()
	s, ok := m.ses[token]
	if !ok {
		m.mu.Unlock()
		return nil, false
	}
	if time.Now().After(s.expires) {
		delete(m.ses, token)
		m.mu.Unlock()
		return nil, false
	}
	s.expires = time.Now().Add(m.ttl) // 滑动续期
	username := s.username
	m.mu.Unlock()

	u, err := m.st.GetUserByUsername(ctx, username)
	if err == nil && (u == nil || u.DisabledAt != nil) {
		m.mu.Lock()
		delete(m.ses, token)
		m.mu.Unlock()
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
