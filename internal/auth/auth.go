// Package auth 提供基于配置文件的登录校验与进程内存会话。
// 角色模型：admin（注册库/批次、同步、指派、purge、审计、备份）
//
//	dev（开发确认列、修复组确认、PR 录入）｜ test（测试确认列、测试集验证）。
package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"scanfix/internal/config"
)

// CookieName 会话 cookie 名。
const CookieName = "sfx_session"

// Identity 当前请求身份。
type Identity struct {
	Username string
	Role     string // admin | dev | test
	IsToken  bool   // true=API Token，false=UI 会话
}

func (i *Identity) IsAdmin() bool { return i != nil && i.Role == "admin" }
func (i *Identity) IsDev() bool   { return i != nil && i.Role == "dev" }
func (i *Identity) IsTest() bool  { return i != nil && i.Role == "test" }

// CanConfirmAsDev 是否可写「开发确认」列（admin 兼管所有列）。
func (i *Identity) CanConfirmAsDev() bool { return i.IsAdmin() || i.IsDev() }

// CanConfirmAsTest 是否可写「测试确认」列。
func (i *Identity) CanConfirmAsTest() bool { return i.IsAdmin() || i.IsTest() }

type session struct {
	username string
	role     string
	expires  time.Time
}

// Manager 会话管理器（内存）。
type Manager struct {
	cfg *config.Config
	ttl time.Duration
	mu  sync.Mutex
	ses map[string]*session
}

// NewManager 创建会话管理器。
func NewManager(cfg *config.Config) *Manager {
	return &Manager{cfg: cfg, ttl: cfg.SessionTTL(), ses: map[string]*session{}}
}

// SessionTTL 会话有效期（登录 cookie 的 MaxAge 与服务端会话过期保持同源）。
func (m *Manager) SessionTTL() time.Duration { return m.ttl }

// Login 明文校验账号，成功则建会话返回 token。
func (m *Manager) Login(username, password string) (token, role string, ok bool) {
	u, ok := m.cfg.FindUser(username, password)
	if !ok {
		return "", "", false
	}
	tok := randToken()
	m.mu.Lock()
	m.ses[tok] = &session{username: u.Username, role: u.Role, expires: time.Now().Add(m.ttl)}
	m.mu.Unlock()
	return tok, u.Role, true
}

// Logout 删除会话。
func (m *Manager) Logout(token string) {
	m.mu.Lock()
	delete(m.ses, token)
	m.mu.Unlock()
}

// resolveSession 解析 cookie 会话（滑动续期）。
func (m *Manager) resolveSession(token string) (*Identity, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.ses[token]
	if !ok {
		return nil, false
	}
	if time.Now().After(s.expires) {
		delete(m.ses, token)
		return nil, false
	}
	s.expires = time.Now().Add(m.ttl) // 滑动续期
	return &Identity{Username: s.username, Role: s.role, IsToken: false}, true
}

// Resolve 从请求解析身份：优先 API Token（Authorization: Bearer / X-API-Token），否则 cookie 会话。
func (m *Manager) Resolve(r *http.Request) (*Identity, bool) {
	if tok := apiToken(r); tok != "" {
		if t, ok := m.cfg.FindToken(tok); ok {
			return &Identity{Username: t.Name, Role: t.Role, IsToken: true}, true
		}
		return nil, false
	}
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		return m.resolveSession(c.Value)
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
