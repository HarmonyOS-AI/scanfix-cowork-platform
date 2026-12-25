// auth 包实测：内存库 + 真实 config.Load 配置（会话 TTL 可配才能测过期/滑动续期）。
// 覆盖：登录/登出/会话过期、错误口令、停用即时拒登、改角色即时生效、must_change_pw 标识透传、
// 角色判定矩阵、API Token 与 UI 会话区分、登录别名解析（双责任人豁免的 Name 来源）。
// 注：must_change_pw「只放行改密接口」的路径白名单在 internal/api server.go 的 auth 中间件执行，
// 不在本包；本包侧只断言 Identity.MustChangePw 的正确透传与改密后翻转。
package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"scanfix/internal/auth"
	"scanfix/internal/config"
	"scanfix/internal/db"
	"scanfix/internal/store"
)

// newTestStore 起一个全新临时文件库（schema + 全量迁移）。
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return store.New(d)
}

// newManager 用临时 config.json 走真实 config.Load（sessionTTL 是私有字段，只有 Load 能解析），
// ttl 形如 "1h"/"400ms"；tokens 为运维 API Token（config 校验 role 必须 admin）。
func newManager(t *testing.T, st *store.Store, ttl string, tokens ...config.Token) *auth.Manager {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"server": map[string]any{"session_ttl": ttl},
		"tokens": tokens,
	})
	if err != nil {
		t.Fatalf("序列化配置失败: %v", err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, body, 0o600); err != nil {
		t.Fatalf("写配置失败: %v", err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	return auth.NewManager(cfg, st)
}

// mustUser 造一个账号并返回用户 id；pw 为明文密码（内部走 bcrypt）。
func mustUser(t *testing.T, s *store.Store, username, pw, org, vendorID, role string, mustChangePw bool) string {
	t.Helper()
	hash, err := store.HashPassword(pw)
	if err != nil {
		t.Fatalf("密码哈希失败: %v", err)
	}
	id, err := s.CreateUser(context.Background(), store.DBUser{
		Username: username, PasswordHash: hash, Org: org, VendorID: vendorID,
		Role: role, MustChangePw: mustChangePw,
	}, "tester")
	if err != nil {
		t.Fatalf("建账号 %s 失败: %v", username, err)
	}
	return id
}

// mustVendor 造一个供应商公司，返回 id（供应商账号的 vendor_id 有外键，必须先建公司）。
func mustVendor(t *testing.T, s *store.Store, name string) string {
	t.Helper()
	v, err := s.CreateVendor(context.Background(), name, "tester")
	if err != nil {
		t.Fatalf("建供应商失败: %v", err)
	}
	return v.ID
}

// cookieReq 带会话 cookie 的请求。
func cookieReq(token string) *http.Request {
	r, _ := http.NewRequest("GET", "/api/stats", nil)
	r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	return r
}

// mustLogin 登录成功并返回会话 token。
func mustLogin(t *testing.T, m *auth.Manager, username, pw string) string {
	t.Helper()
	tok, u, ok := m.Login(context.Background(), username, pw)
	if !ok || tok == "" || u == nil {
		t.Fatalf("登录 %s 应成功: ok=%v", username, ok)
	}
	return tok
}

// mustResolve 解析会话应成功并返回身份。
func mustResolve(t *testing.T, m *auth.Manager, token string) *auth.Identity {
	t.Helper()
	id, ok := m.Resolve(cookieReq(token))
	if !ok || id == nil {
		t.Fatalf("会话应可解析: ok=%v", ok)
	}
	return id
}

// TestLoginLogout 登录建会话、cookie 解析身份、登出后会话失效。
func TestLoginLogout(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "1h")
	ctx := context.Background()

	mustUser(t, s, "dev1", "pw-dev", "ours", "", "dev", false)

	tok, u, ok := m.Login(ctx, "dev1", "pw-dev")
	if !ok {
		t.Fatal("正确口令应登录成功")
	}
	if tok == "" || u == nil || u.Username != "dev1" || u.Role != "dev" {
		t.Fatalf("登录返回异常: tok=%q u=%+v", tok, u)
	}

	id := mustResolve(t, m, tok)
	if id.Username != "dev1" || id.Role != "dev" || id.Org != "ours" {
		t.Fatalf("身份不符: %+v", id)
	}
	if id.IsToken {
		t.Fatal("UI 会话不应标记为 API Token")
	}
	if id.MustChangePw {
		t.Fatal("未标记首登改密的账号 MustChangePw 应为 false")
	}

	// 会话持久化跨进程（新 Manager 内存 map 为空、共享同一 SQLite）恢复：重启不掉登录
	if _, err := s.DB.Exec(`UPDATE auth_sessions SET created_at=12345 WHERE username='dev1'`); err != nil {
		t.Fatal(err)
	}
	mRestart := newManager(t, s, "1h")
	idAfterRestart := mustResolve(t, mRestart, tok)
	if idAfterRestart.Username != "dev1" || idAfterRestart.Role != "dev" {
		t.Fatalf("重启后会话恢复身份不符: %+v", idAfterRestart)
	}
	var createdAt int64
	if err := s.DB.QueryRow(`SELECT created_at FROM auth_sessions WHERE username='dev1'`).Scan(&createdAt); err != nil || createdAt != 12345 {
		t.Fatalf("upsert 续期回写不应重置 created_at: got=%d err=%v", createdAt, err)
	}
	// DB 中只存 SHA-256 哈希（64 hex），不落明文 token（明文 48 hex）
	var plainCnt, hashCnt int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE token_hash=?`, tok).Scan(&plainCnt); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE username='dev1' AND length(token_hash)=64`).Scan(&hashCnt); err != nil {
		t.Fatal(err)
	}
	if plainCnt != 0 || hashCnt != 1 {
		t.Fatalf("auth_sessions 应只存哈希: plain=%d hash=%d", plainCnt, hashCnt)
	}
	// 在另一进程登出后，第三个全新 Manager 也不得再凭该 cookie 复活会话
	mRestart.Logout(tok)
	mThird := newManager(t, s, "1h")
	if _, ok := mThird.Resolve(cookieReq(tok)); ok {
		t.Fatal("另一实例登出并删除持久化记录后，新 Manager 不应再恢复该会话")
	}

	// 并发交错：缓存未命中恢复（restoreFromDB）与登出（removeSession）不得把已登出 token 复活回 DB
	for round := 0; round < 15; round++ {
		mA := newManager(t, s, "1h")
		tokC := mustLogin(t, mA, "dev1", "pw-dev")
		mB := newManager(t, s, "1h") // 空内存缓存，触发 DB 恢复路径
		var wg sync.WaitGroup
		for k := 0; k < 6; k++ {
			wg.Add(1)
			go func() { defer wg.Done(); _, _ = mB.Resolve(cookieReq(tokC)) }()
		}
		wg.Add(1)
		go func() { defer wg.Done(); mB.Logout(tokC) }()
		wg.Wait() // 不加任何兜底操作直接断言：所有并发操作结束后，已执行过的登出最终必然反映为 DB 无该行
		sumC := sha256.Sum256([]byte(tokC))
		var left int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE token_hash=?`, hex.EncodeToString(sumC[:])).Scan(&left); err != nil || left != 0 {
			t.Fatalf("登出完成后持久化会话行不应残留: round=%d left=%d err=%v", round, left, err)
		}
		if _, ok := newManager(t, s, "1h").Resolve(cookieReq(tokC)); ok {
			t.Fatalf("登出完成后新 Manager 不应恢复旧会话: round=%d", round)
		}
	}

	// 登出后同 token 立即失效
	m.Logout(tok)
	if _, ok := m.Resolve(cookieReq(tok)); ok {
		t.Fatal("登出后会话应失效")
	}
	// 重复登出不 panic、无副作用
	m.Logout(tok)

	// 无 cookie / 伪造 cookie 均不可解析
	bare, _ := http.NewRequest("GET", "/api/stats", nil)
	if _, ok := m.Resolve(bare); ok {
		t.Fatal("无凭证请求不应解析出身份")
	}
	if _, ok := m.Resolve(cookieReq("forged-token")); ok {
		t.Fatal("伪造会话 token 不应解析出身份")
	}
}

// TestLoginRejects 错误口令、未知用户、停用账号均拒登。
func TestLoginRejects(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "1h")
	ctx := context.Background()

	uid := mustUser(t, s, "dev1", "pw-dev", "ours", "", "dev", false)

	if _, _, ok := m.Login(ctx, "dev1", "wrong-pw"); ok {
		t.Fatal("错误口令不应登录成功")
	}
	if _, _, ok := m.Login(ctx, "nobody", "pw-dev"); ok {
		t.Fatal("未知用户不应登录成功")
	}
	if _, _, ok := m.Login(ctx, "dev1", ""); ok {
		t.Fatal("空口令不应登录成功")
	}

	// 停用后立即拒登
	if ok, err := s.SetUserDisabled(ctx, uid, true); err != nil || !ok {
		t.Fatalf("停用失败: ok=%v err=%v", ok, err)
	}
	if _, _, ok := m.Login(ctx, "dev1", "pw-dev"); ok {
		t.Fatal("停用账号不应登录成功")
	}
	// 重新启用后恢复登录
	if ok, err := s.SetUserDisabled(ctx, uid, false); err != nil || !ok {
		t.Fatalf("启用失败: ok=%v err=%v", ok, err)
	}
	mustLogin(t, m, "dev1", "pw-dev")
}

// TestDisabledSessionKilledImmediately 会话每请求回查 DB：停用后旧会话立即失效且被删除，
// 即使之后重新启用，旧 token 也不能复活（必须重新登录）。
func TestDisabledSessionKilledImmediately(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "1h")
	ctx := context.Background()

	uid := mustUser(t, s, "dev1", "pw-dev", "ours", "", "dev", false)
	tok := mustLogin(t, m, "dev1", "pw-dev")
	mustResolve(t, m, tok)

	if _, err := s.SetUserDisabled(ctx, uid, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Resolve(cookieReq(tok)); ok {
		t.Fatal("停用后旧会话应立即失效")
	}
	// 会话已被删除：重新启用后旧 token 仍不可用
	if _, err := s.SetUserDisabled(ctx, uid, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Resolve(cookieReq(tok)); ok {
		t.Fatal("会话被删除后，重新启用账号不应复活旧 token")
	}
	// 跨重启同样不可复活（持久化行也已随停用删除）
	if _, ok := newManager(t, s, "1h").Resolve(cookieReq(tok)); ok {
		t.Fatal("重启后也不应恢复已被停用清除的旧会话")
	}
	// 重新登录可拿到新会话
	tok2 := mustLogin(t, m, "dev1", "pw-dev")
	if tok2 == tok {
		t.Fatal("新会话 token 应与旧 token 不同")
	}
	mustResolve(t, m, tok2)
}

// TestRoleChangeEffectiveImmediately 改角色即时生效：同一会话下一次解析即带新角色，
// 确认列权限（CanConfirmAsDev/CanConfirmAsTest）随角色翻转。
func TestRoleChangeEffectiveImmediately(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "1h")
	ctx := context.Background()

	uid := mustUser(t, s, "dev1", "pw-dev", "ours", "", "dev", false)
	tok := mustLogin(t, m, "dev1", "pw-dev")

	id := mustResolve(t, m, tok)
	if !id.CanConfirmAsDev() || id.CanConfirmAsTest() {
		t.Fatalf("dev 应只能写开发列: %+v", id)
	}

	// dev → test：无需重新登录，下一次解析即生效
	if ok, err := s.ChangeUserRole(ctx, uid, "test"); err != nil || !ok {
		t.Fatalf("改角色失败: ok=%v err=%v", ok, err)
	}
	id = mustResolve(t, m, tok)
	if id.Role != "test" || id.CanConfirmAsDev() || !id.CanConfirmAsTest() {
		t.Fatalf("改角色后身份应立即翻转: %+v", id)
	}

	// test → viewer：确认双列全关
	if ok, err := s.ChangeUserRole(ctx, uid, "viewer"); err != nil || !ok {
		t.Fatalf("改角色失败: ok=%v err=%v", ok, err)
	}
	id = mustResolve(t, m, tok)
	if id.Role != "viewer" || id.CanConfirmAsDev() || id.CanConfirmAsTest() {
		t.Fatalf("viewer 应无双列确认权: %+v", id)
	}
	if id.CanWriteLibrary("") {
		t.Fatal("viewer 对任何库应无写权限")
	}
}

// TestSessionExpiryAndSlidingRenewal 会话过期 + 滑动续期：
// 每次成功解析都把过期时间顺延一个 TTL，静默超过 TTL 后会话失效。
func TestSessionExpiryAndSlidingRenewal(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "400ms")
	mustUser(t, s, "dev1", "pw-dev", "ours", "", "dev", false)
	tok := mustLogin(t, m, "dev1", "pw-dev")
	if m.SessionTTL() != 400*time.Millisecond {
		t.Fatalf("SessionTTL=%v, want 400ms", m.SessionTTL())
	}

	// t≈250ms：距登录 250ms < 400ms，活跃续期
	time.Sleep(250 * time.Millisecond)
	mustResolve(t, m, tok)
	// t≈500ms：距上次活跃 250ms，仍在续期窗口内
	time.Sleep(250 * time.Millisecond)
	mustResolve(t, m, tok)
	// t≈1000ms：距上次活跃 500ms > TTL，会话过期
	time.Sleep(500 * time.Millisecond)
	if _, ok := m.Resolve(cookieReq(tok)); ok {
		t.Fatal("静默超过 TTL 后会话应过期")
	}

	// 持久化会话的过期时间在重启后仍生效（过期记录不会被新 Manager 复活）
	mShort := newManager(t, s, "1s")
	tokShort := mustLogin(t, mShort, "dev1", "pw-dev")
	time.Sleep(2100 * time.Millisecond) // 保证墙钟 Unix 秒跨过持久化 expires_at
	mAfterRestart := newManager(t, s, "1h")
	if _, ok := mAfterRestart.Resolve(cookieReq(tokShort)); ok {
		t.Fatal("持久化会话过期后，重启的新 Manager 不应恢复该会话")
	}
}

// TestMustChangePwFlag 首登强制改密标识随会话透传；改密（SetUserPassword mustChange=false）
// 后同一会话下一次解析即解除。（「只放行改密接口」的路径白名单在 api 中间件执行，见文件头注。）
func TestMustChangePwFlag(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "1h")
	ctx := context.Background()

	uid := mustUser(t, s, "dev1", "temp-pw", "ours", "", "dev", true)
	tok := mustLogin(t, m, "dev1", "temp-pw")

	id := mustResolve(t, m, tok)
	if !id.MustChangePw {
		t.Fatal("首登账号会话身份 MustChangePw 应为 true")
	}

	hash, err := store.HashPassword("new-pw")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SetUserPassword(ctx, uid, hash, false); err != nil || !ok {
		t.Fatalf("改密失败: ok=%v err=%v", ok, err)
	}
	id = mustResolve(t, m, tok)
	if id.MustChangePw {
		t.Fatal("改密后 MustChangePw 应解除")
	}
	// 旧口令失效、新口令可登
	if _, _, ok := m.Login(ctx, "dev1", "temp-pw"); ok {
		t.Fatal("改密后旧口令不应可登录")
	}
	mustLogin(t, m, "dev1", "new-pw")
}

// TestRoleMatrix 角色判定矩阵：Identity 纯函数（不依赖 DB），覆盖
// admin/viewer/dev/test/vendor_admin（供应商 dev/test）× 角色谓词/确认列/库写门。
func TestRoleMatrix(t *testing.T) {
	type expect struct {
		isDev, isTest, isVendor bool
		canDevCol, canTestCol   bool
		writeOwn, writeOtherLib bool // 供应商：本方库 v1 / 他方库 v2
		writeOursLib            bool // 未分配库（vendorID=""）
	}
	cases := []struct {
		name string
		id   *auth.Identity
		want expect
	}{
		{"nil", nil, expect{}},
		{"admin 全局全能", &auth.Identity{Role: "admin", Org: "ours"},
			expect{canDevCol: true, canTestCol: true, writeOwn: true, writeOtherLib: true, writeOursLib: true}},
		{"viewer 只读全拒", &auth.Identity{Role: "viewer", Org: "ours"},
			expect{}},
		{"我方 dev 写开发列+全局库", &auth.Identity{Role: "dev", Org: "ours"},
			expect{isDev: true, canDevCol: true, writeOwn: true, writeOtherLib: true, writeOursLib: true}},
		{"我方 test 写测试列+全局库", &auth.Identity{Role: "test", Org: "ours"},
			expect{isTest: true, canTestCol: true, writeOwn: true, writeOtherLib: true, writeOursLib: true}},
		{"vendor_admin 三合一但仅本方库", &auth.Identity{Role: "vendor_admin", Org: "vendor", VendorID: "v1"},
			expect{isVendor: true, canDevCol: true, canTestCol: true, writeOwn: true}},
		{"供应商 dev 写开发列仅本方库", &auth.Identity{Role: "dev", Org: "vendor", VendorID: "v1"},
			expect{isDev: true, isVendor: true, canDevCol: true, writeOwn: true}},
		{"供应商 test 写测试列仅本方库", &auth.Identity{Role: "test", Org: "vendor", VendorID: "v1"},
			expect{isTest: true, isVendor: true, canTestCol: true, writeOwn: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			if got := id.IsDev(); got != tc.want.isDev {
				t.Errorf("IsDev=%v, want %v", got, tc.want.isDev)
			}
			if got := id.IsTest(); got != tc.want.isTest {
				t.Errorf("IsTest=%v, want %v", got, tc.want.isTest)
			}
			if got := id.IsVendor(); got != tc.want.isVendor {
				t.Errorf("IsVendor=%v, want %v", got, tc.want.isVendor)
			}
			if got := id.CanConfirmAsDev(); got != tc.want.canDevCol {
				t.Errorf("CanConfirmAsDev=%v, want %v", got, tc.want.canDevCol)
			}
			if got := id.CanConfirmAsTest(); got != tc.want.canTestCol {
				t.Errorf("CanConfirmAsTest=%v, want %v", got, tc.want.canTestCol)
			}
			if got := id.CanWriteLibrary("v1"); got != tc.want.writeOwn {
				t.Errorf("CanWriteLibrary(本方库)=%v, want %v", got, tc.want.writeOwn)
			}
			if got := id.CanWriteLibrary("v2"); got != tc.want.writeOtherLib {
				t.Errorf("CanWriteLibrary(他方库)=%v, want %v", got, tc.want.writeOtherLib)
			}
			if got := id.CanWriteLibrary(""); got != tc.want.writeOursLib {
				t.Errorf("CanWriteLibrary(未分配库)=%v, want %v", got, tc.want.writeOursLib)
			}
		})
	}

	// 单独锚定几个易错组合
	admin := &auth.Identity{Role: "admin", Org: "ours"}
	if !admin.IsAdmin() || admin.IsViewer() || admin.IsVendor() {
		t.Error("admin 谓词异常")
	}
	va := &auth.Identity{Role: "vendor_admin", Org: "vendor", VendorID: "v1"}
	if !va.IsVendorAdmin() || va.IsAdmin() {
		t.Error("vendor_admin 不应等同 admin")
	}
	// 供应商对本方库可写的前提是非空匹配；空 VendorID 的供应商身份对任何库都不可写
	broken := &auth.Identity{Role: "dev", Org: "vendor", VendorID: ""}
	if broken.CanWriteLibrary("v1") {
		t.Error("VendorID 为空的供应商不应对任何库可写")
	}
}

// TestVendorSessionIdentity 供应商账号走完整登录→会话解析链路：
// 身份带 org=vendor 与 VendorID，库写门仅放行本方库。
func TestVendorSessionIdentity(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "1h")

	v1 := mustVendor(t, s, "甲供应商")
	v2 := mustVendor(t, s, "乙供应商")
	mustUser(t, s, "vadmin1", "pw-v", "vendor", v1, "vendor_admin", false)
	tok := mustLogin(t, m, "vadmin1", "pw-v")

	id := mustResolve(t, m, tok)
	if !id.IsVendor() || id.VendorID != v1 || !id.IsVendorAdmin() {
		t.Fatalf("供应商管理员身份不符: %+v", id)
	}
	if !id.CanConfirmAsDev() || !id.CanConfirmAsTest() {
		t.Fatal("vendor_admin 三合一应兼具开发/测试确认权")
	}
	if !id.CanWriteLibrary(v1) || id.CanWriteLibrary(v2) || id.CanWriteLibrary("") {
		t.Fatal("vendor_admin 应仅对本方库可写")
	}
}

// TestAPITokenVsSession API Token（config 运维 token）与 UI 会话的区分：
// token 优先于 cookie；Bearer/X-API-Token 双通道；token 不走用户体系（同名停用账号不影响）。
func TestAPITokenVsSession(t *testing.T) {
	s := newTestStore(t)
	opsTok := config.Token{Name: "ops-bot", Token: "secret-token-1", Role: "admin"}
	m := newManager(t, s, "1h", opsTok)
	ctx := context.Background()

	// Bearer 通道
	r, _ := http.NewRequest("GET", "/api/stats", nil)
	r.Header.Set("Authorization", "Bearer secret-token-1")
	id, ok := m.Resolve(r)
	if !ok || !id.IsToken || id.Role != "admin" || id.Username != "ops-bot" || id.Org != "ours" {
		t.Fatalf("Bearer token 身份异常: ok=%v id=%+v", ok, id)
	}
	if id.MustChangePw {
		t.Fatal("token 身份无首登改密语义")
	}

	// X-API-Token 通道
	r2, _ := http.NewRequest("GET", "/api/stats", nil)
	r2.Header.Set("X-API-Token", "secret-token-1")
	if _, ok := m.Resolve(r2); !ok {
		t.Fatal("X-API-Token 头应可解析")
	}

	// 错误 token 拒绝
	r3, _ := http.NewRequest("GET", "/api/stats", nil)
	r3.Header.Set("Authorization", "Bearer nope")
	if _, ok := m.Resolve(r3); ok {
		t.Fatal("未知 token 不应解析出身份")
	}

	// token 不走用户体系：即使 DB 里存在同名且已停用的账号，token 照常可用
	uid := mustUser(t, s, "ops-bot", "pw-x", "ours", "", "admin", false)
	if _, err := s.SetUserDisabled(ctx, uid, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Resolve(r); !ok {
		t.Fatal("token 身份不应受同名 DB 账号停用影响")
	}

	// token 优先于 cookie：同时携带时按 token 解析（IsToken=true）
	mustUser(t, s, "dev1", "pw-dev", "ours", "", "dev", false)
	sesTok := mustLogin(t, m, "dev1", "pw-dev")
	r4 := cookieReq(sesTok)
	r4.Header.Set("Authorization", "Bearer secret-token-1")
	id4, ok := m.Resolve(r4)
	if !ok || !id4.IsToken || id4.Username != "ops-bot" {
		t.Fatalf("token 应优先于 cookie 会话: ok=%v id=%+v", ok, id4)
	}
	// cookie 会话仍是 dev（不被 token 污染）
	id5 := mustResolve(t, m, sesTok)
	if id5.IsToken || id5.Username != "dev1" || id5.Role != "dev" {
		t.Fatalf("cookie 会话身份异常: %+v", id5)
	}
}

// TestLoginAliasAndDisplayName 登录别名解析：申请时姓名与用户名分开登记的账号，
// 用中文姓名也能登录（ResolveLoginAlias）；会话身份带出 Name（UserDisplayName），
// 作为库级双责任人豁免的匹配输入。
func TestLoginAliasAndDisplayName(t *testing.T) {
	s := newTestStore(t)
	m := newManager(t, s, "1h")
	ctx := context.Background()

	hash, err := store.HashPassword("pw-g")
	if err != nil {
		t.Fatal(err)
	}
	// 走申请-审批通道建号：username=demo_user，姓名=管示例
	arID, err := s.CreateAccountRequest(ctx, store.AccountRequest{
		Username: "demo_user", Name: "管示例", Org: "ours", Role: "dev", PasswordHash: hash,
	})
	if err != nil {
		t.Fatalf("建申请失败: %v", err)
	}
	if _, err := s.ReviewAccountRequest(ctx, arID, "admin1", true, ""); err != nil {
		t.Fatalf("审批失败: %v", err)
	}

	// 用户名可登
	tok := mustLogin(t, m, "demo_user", "pw-g")
	// 姓名别名也可登，且解析到同一账号
	tok2, u, ok := m.Login(ctx, "管示例", "pw-g")
	if !ok || u.Username != "demo_user" {
		t.Fatalf("姓名别名登录应解析到 demo_user: ok=%v u=%+v", ok, u)
	}
	mustResolve(t, m, tok2)

	// 会话身份带 Name（与用户名不同才非空），双责任人豁免匹配用
	id := mustResolve(t, m, tok)
	if id.Name != "管示例" {
		t.Fatalf("身份 Name=%q, want 管示例", id.Name)
	}
}
