// HTTP 级 handler 权限矩阵测试（与 policy_test.go 的门函数单测互补：这里走完整路由链
// httptest.NewServer + DB 账号 cookie 登录，断言真实响应体）。
// 覆盖：未登录 401 / viewer 只读 / 供应商跨库 404 读 + 403 写 / vendor_admin 本方双修 /
// dev-test 确认列角色门互换 / 人员别名自助通道 / 账号申请审批流。
// 测试库为临时文件 SQLite（db.Open 全量 schema + 迁移，WAL 多连接安全），账号经 bcrypt 落库走真实登录。
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"scanfix/internal/auth"
	"scanfix/internal/config"
	"scanfix/internal/db"
	"scanfix/internal/exporttask"
	"scanfix/internal/gitfetch"
	"scanfix/internal/store"
)

// httpEnv 测试环境：内存库 + 完整 HTTP 服务 + 三种归属的库（供应商A/供应商B/未分配直管）+ 各库批次/问题/用例。
type httpEnv struct {
	ts       *httptest.Server
	st       *store.Store
	cli      *http.Client
	exporter *exporttask.Worker

	vendAID, vendBID   string // 供应商公司 id
	vendASeq           int    // 供应商A 数字组织 ID（申请页 org_id 用）
	libA, libB, libOwn string // 库 id（A 归属 vendA / B 归属 vendB / Own 未分配）
	batchA, batchB     string
	batchOwn           string
	findA, findB       string // 白盒问题 id
	findOwn            string
	demoA, demoB       string // 白盒 demo 用例 id
	demoOwn            string

	cookies map[string]*http.Cookie // username → 会话 cookie（登录一次缓存，免重复 bcrypt）
}

// 测试账号口令统一规则（登录用）。
func testPassword(username string) string { return "pw-" + username + "-123456" }

func newHTTPEnv(t *testing.T) *httpEnv {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	st := store.New(d)
	ctx := context.Background()

	// 最小配置（session_ttl 供会话管理器；users 段留空，账号直接落 DB）
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"server":{"session_ttl":"1h"}}`), 0o600); err != nil {
		t.Fatalf("写测试配置失败: %v", err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("加载测试配置失败: %v", err)
	}

	env := &httpEnv{st: st, cookies: map[string]*http.Cookie{}}

	// 供应商公司（seq 即申请页组织 ID）
	vendA, err := st.CreateVendor(ctx, "供应商A", "seed")
	if err != nil {
		t.Fatalf("建供应商A失败: %v", err)
	}
	vendB, err := st.CreateVendor(ctx, "供应商B", "seed")
	if err != nil {
		t.Fatalf("建供应商B失败: %v", err)
	}
	env.vendAID, env.vendBID, env.vendASeq = vendA.ID, vendB.ID, vendA.Seq

	// 库 + 批次 + 问题/用例（最小列，够权限判定与确认写即可）
	mkLib := func(name, vendorID string) (libID, batchID, findID, demoID string) {
		n := name
		priv := "https://gitcode.test/example-scan/" + name + ".git"
		up := "https://gitcode.test/EXAMPLE-RN/" + name + ".git"
		lib, err := st.CreateLibrary(ctx, store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "seed")
		if err != nil {
			t.Fatalf("建库失败: %v", err)
		}
		libID = lib.ID
		if vendorID != "" {
			if _, err := st.DB.ExecContext(ctx, `UPDATE libraries SET vendor_id=? WHERE id=?`, vendorID, libID); err != nil {
				t.Fatalf("设置库归属失败: %v", err)
			}
		}
		branch := "br_" + name
		b, err := st.CreateBatch(ctx, libID, store.BatchInput{BranchName: &branch}, "seed")
		if err != nil {
			t.Fatalf("建批次失败: %v", err)
		}
		batchID = b.ID
		findID = "find-" + name
		if _, err := st.DB.ExecContext(ctx,
			`INSERT INTO whitebox_findings(id,batch_id,finding_key,title) VALUES(?,?,?,?)`,
			findID, batchID, "C01-P01", "标题"+name); err != nil {
			t.Fatalf("造白盒问题失败: %v", err)
		}
		demoID = "demo-" + name
		if _, err := st.DB.ExecContext(ctx,
			`INSERT INTO whitebox_demos(id,batch_id,case_key,title) VALUES(?,?,?,?)`,
			demoID, batchID, "BUG-DEMO-0001", "用例"+name); err != nil {
			t.Fatalf("造白盒用例失败: %v", err)
		}
		return libID, batchID, findID, demoID
	}
	env.libA, env.batchA, env.findA, env.demoA = mkLib("lib-a", env.vendAID)
	env.libB, env.batchB, env.findB, env.demoB = mkLib("lib-b", env.vendBID)
	env.libOwn, env.batchOwn, env.findOwn, env.demoOwn = mkLib("lib-own", "")

	// 账号：我方 admin/dev/test/viewer + 供应商A dev/vendor_admin（bcrypt 真实哈希，走真实登录）
	mustUser := func(username, org, vendorID, role string) {
		t.Helper()
		hash, err := store.HashPassword(testPassword(username))
		if err != nil {
			t.Fatalf("哈希密码失败: %v", err)
		}
		if _, err := st.CreateUser(ctx, store.DBUser{
			Username: username, Org: org, VendorID: vendorID, Role: role, PasswordHash: hash,
		}, "seed"); err != nil {
			t.Fatalf("建账号 %s 失败: %v", username, err)
		}
	}
	mustUser("admin", "ours", "", "admin")
	mustUser("dev1", "ours", "", "dev")
	mustUser("test1", "ours", "", "test")
	mustUser("viewer1", "ours", "", "viewer")
	mustUser("vadev", "vendor", env.vendAID, "dev")
	mustUser("vadmin", "vendor", env.vendAID, "vendor_admin")

	syncer := gitfetch.NewSyncer(st, nil, 0, 0, 1, "", "", "", false, false)
	srv := NewServer(st, auth.NewManager(cfg, st), nil, syncer, nil, nil,
		fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>ok</html>")}}, nil)
	env.exporter = exporttask.New(st, filepath.Join(t.TempDir(), "app.db"))
	env.exporter.XLSXBuilder = srv.BuildImageXLSX
	srv.SetExportWorker(env.exporter)
	env.ts = httptest.NewServer(srv.Handler())
	t.Cleanup(env.ts.Close)
	env.cli = env.ts.Client()
	return env
}

// as 以指定账号登录并缓存会话 cookie（登录响应体顺带校验角色字段）。
func (e *httpEnv) as(t *testing.T, username string) *http.Cookie {
	t.Helper()
	if ck, ok := e.cookies[username]; ok {
		return ck
	}
	resp, err := e.cli.Post(e.ts.URL+"/api/auth/login", "application/json",
		bytes.NewReader([]byte(fmt.Sprintf(`{"username":%q,"password":%q}`, username, testPassword(username)))))
	if err != nil {
		t.Fatalf("登录 %s 请求失败: %v", username, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读登录响应失败: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("登录 %s = %d，期望 200（body=%s）", username, resp.StatusCode, body)
	}
	for _, c := range resp.Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			e.cookies[username] = c
			return c
		}
	}
	t.Fatalf("登录 %s 未下发会话 cookie", username)
	return nil
}

// do 发请求（body 非 nil 时序列化为 JSON；ck 非空携带会话）。返回状态码与原始响应体。
func (e *httpEnv) do(t *testing.T, method, path string, ck *http.Cookie, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, rd)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ck != nil {
		req.AddCookie(ck)
	}
	resp, err := e.cli.Do(req)
	if err != nil {
		t.Fatalf("%s %s 请求失败: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应体失败: %v", err)
	}
	return resp.StatusCode, data
}

// doMap 发请求并把响应体解析为 JSON 对象。
func (e *httpEnv) doMap(t *testing.T, method, path string, ck *http.Cookie, body any) (int, map[string]any) {
	t.Helper()
	code, data := e.do(t, method, path, ck, body)
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%s %s 响应非 JSON 对象: code=%d body=%s", method, path, code, data)
	}
	return code, m
}

// doList 发请求并把响应体解析为 JSON 数组。
func (e *httpEnv) doList(t *testing.T, method, path string, ck *http.Cookie) (int, []map[string]any) {
	t.Helper()
	code, data := e.do(t, method, path, ck, nil)
	var arr []map[string]any
	if err := json.Unmarshal(data, &arr); err != nil {
		t.Fatalf("%s %s 响应非 JSON 数组: code=%d body=%s", method, path, code, data)
	}
	return code, arr
}

// wantErr 断言状态码与错误文案（真实响应体断言）。
func wantErr(t *testing.T, code int, m map[string]any, wantCode int, wantMsg string) {
	t.Helper()
	if code != wantCode {
		t.Fatalf("状态码 = %d，期望 %d（body=%v）", code, wantCode, m)
	}
	if got := m["error"]; got != wantMsg {
		t.Fatalf("error = %v，期望 %q", got, wantMsg)
	}
}

// ---------- ① 未登录 ----------

func TestUnauthenticated401(t *testing.T) {
	env := newHTTPEnv(t)

	// 健康检查免认证（对照组）
	code, m := env.doMap(t, "GET", "/api/health", nil, nil)
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("health = %d %v，期望 200 ok", code, m)
	}

	// 读端点未登录
	code, m = env.doMap(t, "GET", "/api/libraries", nil, nil)
	wantErr(t, code, m, 401, "未登录或凭证无效")

	// 写端点未登录（先于一切业务校验）
	code, m = env.doMap(t, "PUT", "/api/findings/"+env.findA+"/dev-confirm", nil,
		map[string]string{"verdict": "是问题"})
	wantErr(t, code, m, 401, "未登录或凭证无效")

	// me 未登录
	code, m = env.doMap(t, "GET", "/api/auth/me", nil, nil)
	wantErr(t, code, m, 401, "未登录或凭证无效")

	// 伪造 cookie
	fake := &http.Cookie{Name: auth.CookieName, Value: "no-such-session"}
	code, m = env.doMap(t, "GET", "/api/libraries", fake, nil)
	wantErr(t, code, m, 401, "未登录或凭证无效")

	// 错误口令登录
	code, m = env.doMap(t, "POST", "/api/auth/login", nil,
		map[string]string{"username": "dev1", "password": "wrong-password"})
	wantErr(t, code, m, 401, "用户名或密码错误")
}

// ---------- ② viewer 只读 ----------

func TestViewerReadOnly(t *testing.T) {
	env := newHTTPEnv(t)
	ck := env.as(t, "viewer1")

	// 读放行：库列表（我方 viewer 可见全量 3 库）
	code, list := env.doList(t, "GET", "/api/libraries", ck)
	if code != 200 || len(list) != 3 {
		t.Fatalf("viewer 库列表 = %d 条/%d，期望 200/3", len(list), code)
	}
	// 读放行：库详情
	code, m := env.doMap(t, "GET", "/api/libraries/"+env.libA, ck, nil)
	if code != 200 || m["id"] != env.libA {
		t.Fatalf("viewer 读库详情 = %d %v", code, m)
	}
	// 读放行：adminOrViewer 平台级只读（审计/账号/申请总览）
	for _, p := range []string{"/api/admin/audit-log", "/api/admin/audit-archives", "/api/admin/users", "/api/admin/account-requests", "/api/admin/vendors"} {
		code, data := env.do(t, "GET", p, ck, nil)
		if code != 200 {
			t.Fatalf("viewer 读 %s = %d，期望 200（body=%s）", p, code, data)
		}
	}

	// 写全拒：adminOnly 端点
	code, m = env.doMap(t, "POST", "/api/libraries", ck, map[string]string{"name": "x"})
	wantErr(t, code, m, 403, "需要管理员权限")
	// 写全拒：确认列（角色门在库门之前，先报角色）
	code, m = env.doMap(t, "PUT", "/api/findings/"+env.findOwn+"/dev-confirm", ck,
		map[string]string{"verdict": "是问题"})
	wantErr(t, code, m, 403, "需要开发角色")
	code, m = env.doMap(t, "PUT", "/api/cases/demo/"+env.demoOwn+"/test-confirm", ck,
		map[string]string{"result": "通过"})
	wantErr(t, code, m, 403, "需要测试角色")
	// 写全拒：用例转问题（viewer 显式拒绝）
	code, m = env.doMap(t, "POST", "/api/cases/demo/"+env.demoOwn+"/to-issue", ck, map[string]string{})
	wantErr(t, code, m, 403, "只读角色不能执行写操作")
	// 写全拒：别名自助通道（viewer 不是 dev/test）
	code, m = env.doMap(t, "POST", "/api/user-aliases", ck,
		map[string]string{"platform_username": "viewer1", "gitcode_login": "viewer1-gc"})
	wantErr(t, code, m, 403, "需要管理员或供应商管理员权限")

	// 审计归档：手动触发归档仅 admin 可执行，viewer 写仍 403
	code, m = env.doMap(t, "POST", "/api/admin/audit-archives/run", ck, nil)
	wantErr(t, code, m, 403, "需要管理员权限")
	ack := env.as(t, "admin")
	env.st.SetAuditArchive(t.TempDir(), 30, false)
	code, m = env.doMap(t, "POST", "/api/admin/audit-archives/run", ack, nil)
	if code != 202 {
		t.Fatalf("admin 手动触发异步审计归档 = %d，期望 202（body=%v）", code, m)
	}
	// 重复点击冲突应 409（若极快已完成则允许再次 202），并等本轮异步结束
	if env.st.AuditArchiveRunning() {
		code2, _ := env.doMap(t, "POST", "/api/admin/audit-archives/run", ack, nil)
		if code2 != 409 && code2 != 202 {
			t.Fatalf("并发触发归档应 409 或已完成 202，实际 %d", code2)
		}
	}
	for i := 0; i < 200 && env.st.AuditArchiveRunning(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if env.st.AuditArchiveRunning() {
		t.Fatal("异步归档 2s 内未完成")
	}
	code, _ = env.do(t, "GET", "/api/admin/audit-archives", ck, nil)
	if code != 200 {
		t.Fatalf("viewer 读归档清单 = %d，期望 200", code)
	}
}

// ---------- ③④ 供应商跨库守卫 + vendor_admin 本方可写 ----------

func TestVendorCrossLibraryGuards(t *testing.T) {
	env := newHTTPEnv(t)
	ck := env.as(t, "vadev")

	// 集合过滤：库列表只剩本方库
	code, list := env.doList(t, "GET", "/api/libraries", ck)
	if code != 200 || len(list) != 1 || list[0]["id"] != env.libA {
		t.Fatalf("供应商库列表 = %d %v，期望仅本方库", code, list)
	}
	// 集合过滤：跨库批次列表只剩本方库批次
	code, list = env.doList(t, "GET", "/api/batches", ck)
	if code != 200 || len(list) != 1 || list[0]["library_id"] != env.libA {
		t.Fatalf("供应商批次列表 = %d %v，期望仅本方库批次", code, list)
	}

	// 详情读别家库 → 404（不泄露存在性）；未分配直管库对供应商同样不可见
	for _, p := range []string{
		"/api/libraries/" + env.libB,
		"/api/batches/" + env.batchB,
		"/api/issues/" + env.findB,
		"/api/cases/demo/" + env.demoB,
		"/api/libraries/" + env.libOwn,
		"/api/batches/" + env.batchOwn,
		"/api/issues/" + env.findOwn,
	} {
		code, m := env.doMap(t, "GET", p, ck, nil)
		wantErr(t, code, m, 404, "资源不存在")
	}

	// 读本方库放行
	code, m := env.doMap(t, "GET", "/api/libraries/"+env.libA, ck, nil)
	if code != 200 || m["id"] != env.libA {
		t.Fatalf("供应商读本方库 = %d %v", code, m)
	}

	// 写别家库 → 403（写门在角色门之后：供应商 dev 角色门可过，被库门挡）
	code, m = env.doMap(t, "PUT", "/api/findings/"+env.findB+"/dev-confirm", ck,
		map[string]string{"verdict": "是问题"})
	wantErr(t, code, m, 403, "无权操作该库的数据")
	// 写未分配直管库 → 403
	code, m = env.doMap(t, "PUT", "/api/findings/"+env.findOwn+"/dev-confirm", ck,
		map[string]string{"verdict": "是问题"})
	wantErr(t, code, m, 403, "无权操作该库的数据")

	// 写本方库 → 200 且真实落库
	code, m = env.doMap(t, "PUT", "/api/findings/"+env.findA+"/dev-confirm", ck,
		map[string]string{"verdict": "是问题", "severity": "L1"})
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("供应商写本方库 = %d %v", code, m)
	}
	var verdict, by string
	if err := env.st.DB.QueryRowContext(context.Background(),
		`SELECT dev_verdict, COALESCE(dev_confirmed_by,'') FROM whitebox_findings WHERE id=?`, env.findA).
		Scan(&verdict, &by); err != nil {
		t.Fatalf("回查问题失败: %v", err)
	}
	if verdict != "是问题" || by != "vadev" {
		t.Fatalf("落库 = (%q,%q)，期望 (是问题,vadev)", verdict, by)
	}
}

// vendor_admin 三合一：本方库 dev/test 双列均可写；别家库照旧 403/404。
func TestVendorAdminOwnLibraryDualRole(t *testing.T) {
	env := newHTTPEnv(t)
	ck := env.as(t, "vadmin")

	// 本方库开发确认
	code, m := env.doMap(t, "PUT", "/api/findings/"+env.findA+"/dev-confirm", ck,
		map[string]string{"verdict": "是问题"})
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("vendor_admin dev-confirm 本方 = %d %v", code, m)
	}
	// 本方库测试确认（双修）
	code, m = env.doMap(t, "PUT", "/api/cases/demo/"+env.demoA+"/test-confirm", ck,
		map[string]string{"result": "通过"})
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("vendor_admin test-confirm 本方 = %d %v", code, m)
	}
	var result, by string
	if err := env.st.DB.QueryRowContext(context.Background(),
		`SELECT test_result, COALESCE(test_by,'') FROM whitebox_demos WHERE id=?`, env.demoA).
		Scan(&result, &by); err != nil {
		t.Fatalf("回查用例失败: %v", err)
	}
	if result != "通过" || by != "vadmin" {
		t.Fatalf("落库 = (%q,%q)，期望 (通过,vadmin)", result, by)
	}

	// 别家库：写 403、读 404（vendor_admin 不破库边界）
	code, m = env.doMap(t, "PUT", "/api/cases/demo/"+env.demoB+"/test-confirm", ck,
		map[string]string{"result": "通过"})
	wantErr(t, code, m, 403, "无权操作该库的数据")
	code, m = env.doMap(t, "GET", "/api/libraries/"+env.libB, ck, nil)
	wantErr(t, code, m, 404, "资源不存在")
}

// ---------- ⑤ dev/test 确认列角色门互换 ----------

func TestDevTestRoleGates(t *testing.T) {
	env := newHTTPEnv(t)
	dev := env.as(t, "dev1")
	test := env.as(t, "test1")

	// test 角色走开发确认列 → 403
	code, m := env.doMap(t, "PUT", "/api/findings/"+env.findOwn+"/dev-confirm", test,
		map[string]string{"verdict": "是问题"})
	wantErr(t, code, m, 403, "需要开发角色")
	code, m = env.doMap(t, "PUT", "/api/cases/demo/"+env.demoOwn+"/dev-confirm", test,
		map[string]string{"result": "通过"})
	wantErr(t, code, m, 403, "需要开发角色")

	// dev 角色走测试确认列 → 403
	code, m = env.doMap(t, "PUT", "/api/cases/demo/"+env.demoOwn+"/test-confirm", dev,
		map[string]string{"result": "通过"})
	wantErr(t, code, m, 403, "需要测试角色")

	// 正向：dev 开发确认落库
	code, m = env.doMap(t, "PUT", "/api/findings/"+env.findOwn+"/dev-confirm", dev,
		map[string]string{"verdict": "非问题", "note": "误报"})
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("dev dev-confirm = %d %v", code, m)
	}
	var verdict string
	if err := env.st.DB.QueryRowContext(context.Background(),
		`SELECT dev_verdict FROM whitebox_findings WHERE id=?`, env.findOwn).Scan(&verdict); err != nil {
		t.Fatalf("回查问题失败: %v", err)
	}
	if verdict != "非问题" {
		t.Fatalf("dev_verdict = %q，期望 非问题", verdict)
	}

	// 正向：test 测试确认落库
	code, m = env.doMap(t, "PUT", "/api/cases/demo/"+env.demoOwn+"/test-confirm", test,
		map[string]string{"result": "不通过", "note": "复现"})
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("test test-confirm = %d %v", code, m)
	}
	var result, by string
	if err := env.st.DB.QueryRowContext(context.Background(),
		`SELECT test_result, COALESCE(test_by,'') FROM whitebox_demos WHERE id=?`, env.demoOwn).
		Scan(&result, &by); err != nil {
		t.Fatalf("回查用例失败: %v", err)
	}
	if result != "不通过" || by != "test1" {
		t.Fatalf("落库 = (%q,%q)，期望 (不通过,test1)", result, by)
	}
}

// ---------- ⑥ 人员别名自助通道（dev/test 只能填自己） ----------

func TestSelfServiceAlias(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	dev := env.as(t, "dev1")
	vadev := env.as(t, "vadev")
	vadmin := env.as(t, "vadmin")

	// 我方 dev 自助建本人映射：归属强制本阵营（body 里塞 vendor 归属也不生效）
	code, m := env.doMap(t, "POST", "/api/user-aliases", dev,
		map[string]string{"platform_username": "dev1", "gitcode_login": "dev1-gc", "org": "vendor", "vendor_id": env.vendBID})
	if code != 200 || m["id"] == nil {
		t.Fatalf("dev 自助建映射 = %d %v", code, m)
	}
	aliasID, _ := m["id"].(string)
	got, err := env.st.GetUserAlias(ctx, aliasID)
	if err != nil || got == nil {
		t.Fatalf("回查映射失败: %v", err)
	}
	if got.Org != "ours" || got.VendorID != "" {
		t.Fatalf("自助映射归属 = (%q,%q)，期望 (ours,)", got.Org, got.VendorID)
	}

	// 填别人的用户名 → 403
	code, m = env.doMap(t, "POST", "/api/user-aliases", dev,
		map[string]string{"platform_username": "test1", "gitcode_login": "test1-gc"})
	wantErr(t, code, m, 403, "只能填写本人的映射（平台用户名须为本人用户名）")

	// 自助改自己的行 → 200；改别人的行 → 404（不泄露存在性）
	adminCk := env.as(t, "admin")
	code, m = env.doMap(t, "POST", "/api/user-aliases", adminCk,
		map[string]string{"platform_username": "test1", "gitcode_login": "test1-gc"})
	if code != 200 {
		t.Fatalf("admin 建映射 = %d %v", code, m)
	}
	otherID, _ := m["id"].(string)
	code, m = env.doMap(t, "PUT", "/api/user-aliases/"+aliasID, dev,
		map[string]string{"platform_username": "dev1", "gitcode_login": "dev1-gc-2"})
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("自助改本人映射 = %d %v", code, m)
	}
	code, m = env.doMap(t, "PUT", "/api/user-aliases/"+otherID, dev,
		map[string]string{"platform_username": "dev1", "gitcode_login": "hijack"})
	wantErr(t, code, m, 404, "映射不存在")
	// 改本人行但试图换用户名 → 403
	code, m = env.doMap(t, "PUT", "/api/user-aliases/"+aliasID, dev,
		map[string]string{"platform_username": "admin", "gitcode_login": "dev1-gc-2"})
	wantErr(t, code, m, 403, "平台用户名不可更改（须为本人用户名）")

	// 供应商 dev 自助：归属强制本方供应商
	code, m = env.doMap(t, "POST", "/api/user-aliases", vadev,
		map[string]string{"platform_username": "vadev", "gitcode_login": "vadev-gc"})
	if code != 200 {
		t.Fatalf("供应商 dev 自助建映射 = %d %v", code, m)
	}
	got, err = env.st.GetUserAlias(ctx, m["id"].(string))
	if err != nil || got == nil {
		t.Fatalf("回查映射失败: %v", err)
	}
	if got.Org != "vendor" || got.VendorID != env.vendAID {
		t.Fatalf("供应商自助映射归属 = (%q,%q)，期望 (vendor,%s)", got.Org, got.VendorID, env.vendAID)
	}

	// vendor_admin 可建本方任意人员映射（强制本方归属，不受 body 影响）
	code, m = env.doMap(t, "POST", "/api/user-aliases", vadmin,
		map[string]string{"platform_username": "供应商同事", "gitcode_login": "colleague-gc", "vendor_id": env.vendBID})
	if code != 200 {
		t.Fatalf("vendor_admin 建映射 = %d %v", code, m)
	}
	got, err = env.st.GetUserAlias(ctx, m["id"].(string))
	if err != nil || got == nil {
		t.Fatalf("回查映射失败: %v", err)
	}
	if got.Org != "vendor" || got.VendorID != env.vendAID {
		t.Fatalf("vendor_admin 建映射归属 = (%q,%q)，期望 (vendor,%s)", got.Org, got.VendorID, env.vendAID)
	}

	// vendor_admin 改别家（vendor B）行 → 404
	code, m = env.doMap(t, "POST", "/api/user-aliases", adminCk,
		map[string]string{"platform_username": "vbdev", "gitcode_login": "vbdev-gc", "org": "vendor", "vendor_id": env.vendBID})
	if code != 200 {
		t.Fatalf("admin 建 vendorB 映射 = %d %v", code, m)
	}
	vbAliasID, _ := m["id"].(string)
	code, m = env.doMap(t, "PUT", "/api/user-aliases/"+vbAliasID, vadmin,
		map[string]string{"platform_username": "vbdev", "gitcode_login": "hijack"})
	wantErr(t, code, m, 404, "映射不存在")
	code, m = env.doMap(t, "DELETE", "/api/user-aliases/"+vbAliasID, vadmin, nil)
	wantErr(t, code, m, 404, "映射不存在")

	// 读取口径：供应商读「我方 ∪ 本方」，别家不可见
	code, list := env.doList(t, "GET", "/api/user-aliases", vadev)
	if code != 200 {
		t.Fatalf("供应商读映射 = %d", code)
	}
	for _, a := range list {
		if a["vendor_id"] == env.vendBID {
			t.Fatalf("供应商读到了别家映射: %v", a)
		}
	}
}

// ---------- ⑦ 账号申请/审批流 ----------

func TestAccountApplyApproveFlow(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	admin := env.as(t, "admin")
	vadmin := env.as(t, "vadmin")
	dev := env.as(t, "dev1")

	// 无效组织 ID：模糊拒绝不回显
	code, m := env.doMap(t, "POST", "/api/auth/apply", nil,
		map[string]string{"username": "ghost", "org_id": "9999", "role": "dev", "password": "pass123456"})
	wantErr(t, code, m, 400, "申请未受理：请核对组织 ID 与申请信息")

	// 我方申请（org_id=0）→ pending + 查询码仅此一次返回
	code, m = env.doMap(t, "POST", "/api/auth/apply", nil,
		map[string]string{"username": "newbie", "org_id": "0", "role": "dev", "reason": "参与修复", "password": "pass123456"})
	if code != 201 || m["status"] != "pending" || m["query_code"] == "" {
		t.Fatalf("申请响应 = %d %v，期望 201 pending+query_code", code, m)
	}
	queryCode, _ := m["query_code"].(string)

	// 审批前不可登录
	code, m = env.doMap(t, "POST", "/api/auth/login", nil,
		map[string]string{"username": "newbie", "password": "pass123456"})
	wantErr(t, code, m, 401, "用户名或密码错误")

	// 申请人自助查状态（免登录）：pending
	code, m = env.doMap(t, "GET", "/api/auth/apply/status?username=newbie&code="+queryCode, nil, nil)
	if code != 200 || m["status"] != "pending" {
		t.Fatalf("查申请状态 = %d %v，期望 200 pending", code, m)
	}

	// 非 admin 审批 → 403（adminOnly 端点）
	var reqID string
	if err := env.st.DB.QueryRowContext(ctx,
		`SELECT id FROM account_requests WHERE username='newbie'`).Scan(&reqID); err != nil {
		t.Fatalf("查申请 id 失败: %v", err)
	}
	code, m = env.doMap(t, "POST", "/api/admin/account-requests/"+reqID+"/approve", dev, nil)
	wantErr(t, code, m, 403, "需要管理员权限")

	// vendor_admin 走供应商通道审批我方申请 → 403
	code, m = env.doMap(t, "POST", "/api/vendor/account-requests/"+reqID+"/approve", vadmin, nil)
	wantErr(t, code, m, 403, "无权审批该申请")

	// admin 审批通过 → 申请状态 approved + users 落账
	code, m = env.doMap(t, "POST", "/api/admin/account-requests/"+reqID+"/approve", admin, nil)
	if code != 200 || m["status"] != "approved" {
		t.Fatalf("admin 审批 = %d %v，期望 200 approved", code, m)
	}
	code, m = env.doMap(t, "GET", "/api/auth/apply/status?username=newbie&code="+queryCode, nil, nil)
	if code != 200 || m["status"] != "approved" {
		t.Fatalf("审批后查状态 = %d %v，期望 approved", code, m)
	}

	// 审批后可登录，身份为我方 dev
	code, m = env.doMap(t, "POST", "/api/auth/login", nil,
		map[string]string{"username": "newbie", "password": "pass123456"})
	if code != 200 || m["role"] != "dev" || m["org"] != "ours" || m["must_change_pw"] != false {
		t.Fatalf("新账号登录 = %d %v", code, m)
	}

	// 重复审批 → 400
	code, m = env.doMap(t, "POST", "/api/admin/account-requests/"+reqID+"/approve", admin, nil)
	wantErr(t, code, m, 400, "该申请已审批过")

	// 供应商申请（org_id=供应商 seq）：vendor_admin 本方通道审批通过 → 可登录
	code, m = env.doMap(t, "POST", "/api/auth/apply", nil,
		map[string]string{"username": "vnewbie", "org_id": strconv.Itoa(env.vendASeq), "role": "test", "password": "pass123456"})
	if code != 201 || m["query_code"] == "" {
		t.Fatalf("供应商申请 = %d %v", code, m)
	}
	var vReqID string
	if err := env.st.DB.QueryRowContext(ctx,
		`SELECT id FROM account_requests WHERE username='vnewbie'`).Scan(&vReqID); err != nil {
		t.Fatalf("查供应商申请 id 失败: %v", err)
	}
	// vendor_admin 列表只含本方申请
	code, list := env.doList(t, "GET", "/api/vendor/account-requests", vadmin)
	if code != 200 || len(list) != 1 || list[0]["username"] != "vnewbie" {
		t.Fatalf("vendor_admin 申请列表 = %d %v", code, list)
	}
	code, m = env.doMap(t, "POST", "/api/vendor/account-requests/"+vReqID+"/approve", vadmin, nil)
	if code != 200 || m["status"] != "approved" {
		t.Fatalf("vendor_admin 审批本方申请 = %d %v", code, m)
	}
	code, m = env.doMap(t, "POST", "/api/auth/login", nil,
		map[string]string{"username": "vnewbie", "password": "pass123456"})
	if code != 200 || m["role"] != "test" || m["org"] != "vendor" || m["vendor_id"] != env.vendAID {
		t.Fatalf("供应商新账号登录 = %d %v", code, m)
	}

	// 驳回路径：驳回需原因；驳回后不可登录、状态可查
	code, m = env.doMap(t, "POST", "/api/auth/apply", nil,
		map[string]string{"username": "rejectme", "org_id": "0", "role": "dev", "password": "pass123456"})
	if code != 201 {
		t.Fatalf("申请 = %d %v", code, m)
	}
	rCode, _ := m["query_code"].(string)
	var rReqID string
	if err := env.st.DB.QueryRowContext(ctx,
		`SELECT id FROM account_requests WHERE username='rejectme'`).Scan(&rReqID); err != nil {
		t.Fatalf("查申请 id 失败: %v", err)
	}
	code, m = env.doMap(t, "POST", "/api/admin/account-requests/"+rReqID+"/reject", admin, map[string]string{})
	wantErr(t, code, m, 400, "驳回需填写原因")
	code, m = env.doMap(t, "POST", "/api/admin/account-requests/"+rReqID+"/reject", admin,
		map[string]string{"reason": "信息不全"})
	if code != 200 || m["status"] != "rejected" {
		t.Fatalf("驳回 = %d %v", code, m)
	}
	code, m = env.doMap(t, "GET", "/api/auth/apply/status?username=rejectme&code="+rCode, nil, nil)
	if code != 200 || m["status"] != "rejected" || m["reject_reason"] != "信息不全" {
		t.Fatalf("驳回后查状态 = %d %v", code, m)
	}
	code, m = env.doMap(t, "POST", "/api/auth/login", nil,
		map[string]string{"username": "rejectme", "password": "pass123456"})
	wantErr(t, code, m, 401, "用户名或密码错误")
}

// ---------- 会话生命周期补充：停用即时生效 ----------

// 会话每请求回查 DB：admin 停用账号后，旧会话立即 401（权限 G1 设计契约）。
func TestDisabledUserSessionRevoked(t *testing.T) {
	env := newHTTPEnv(t)
	dev := env.as(t, "dev1")

	code, data := env.do(t, "GET", "/api/libraries", dev, nil)
	if code != 200 {
		t.Fatalf("停用前访问 = %d（body=%s）", code, data)
	}
	var uid string
	if err := env.st.DB.QueryRowContext(context.Background(),
		`SELECT id FROM users WHERE username='dev1'`).Scan(&uid); err != nil {
		t.Fatalf("查用户 id 失败: %v", err)
	}
	if _, err := env.st.SetUserDisabled(context.Background(), uid, true); err != nil {
		t.Fatalf("停用账号失败: %v", err)
	}
	code, m := env.doMap(t, "GET", "/api/libraries", dev, nil)
	wantErr(t, code, m, 401, "未登录或凭证无效")
}
