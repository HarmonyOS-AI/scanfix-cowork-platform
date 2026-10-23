// 权限门矩阵测试（policy.go）：libWriteGate/scopeRead 的 kind × 身份 × 库归属全组合，
// dualOwnerGrant 双责任人豁免，authz_deny 审计留痕。
// 测试库为临时文件 SQLite（db.Open 全量 schema + 迁移），对象用裸 SQL 最小列插入。
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"scanfix/internal/auth"
	"scanfix/internal/db"
	"scanfix/internal/store"
)

// policyEnv 测试环境：内存级临时库 + 三种归属的库（供应商A/供应商B/未分配平台直管）+ 每库全套对象。
type policyEnv struct {
	srv *Server
	st  *store.Store
	// 每库的对象 id：key=库 key（libA/libB/libOurs），value=kind→对象 id
	libs map[string]string
	objs map[string]map[scopeKind]string
}

func newPolicyEnv(t *testing.T) *policyEnv {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "policy_test.db"), "")
	if err != nil {
		t.Fatalf("开库失败: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	st := store.New(d)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("种子数据失败: %v\nSQL: %s", err, q)
		}
	}
	exec(`INSERT INTO vendors(id,name,seq) VALUES('vend-a','供应商A',1),('vend-b','供应商B',2)`)
	env := &policyEnv{
		srv:  &Server{st: st},
		st:   st,
		libs: map[string]string{"libA": "lib-a", "libB": "lib-b", "libOurs": "lib-ours"},
		objs: map[string]map[scopeKind]string{},
	}
	vendors := map[string]any{"lib-a": "vend-a", "lib-b": "vend-b", "lib-ours": nil}
	for key, libID := range env.libs {
		exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,vendor_id) VALUES(?,?,?,?,?)`,
			libID, "库"+libID, "https://gitcode.com/example-scan/"+libID, "https://gitcode.com/org/"+libID, vendors[libID])
		exec(`INSERT INTO scan_batches(id,library_id,branch_name) VALUES(?,?,?)`, "batch-"+libID, libID, "br_"+libID)
		exec(`INSERT INTO whitebox_findings(id,batch_id,finding_key,title) VALUES(?,?,?,?)`, "find-"+libID, "batch-"+libID, "C01-P01", "标题"+libID)
		exec(`INSERT INTO whitebox_demos(id,batch_id,case_key) VALUES(?,?,?)`, "demo-"+libID, "batch-"+libID, "BUG-DEMO-0001")
		exec(`INSERT INTO fix_groups(id,library_id,title) VALUES(?,?,?)`, "group-"+libID, libID, "组"+libID)
		exec(`INSERT INTO upstream_prs(id,library_id,pr_url) VALUES(?,?,?)`, "pr-"+libID, libID, "https://gitcode.com/org/"+libID+"/pulls/1")
		env.objs[key] = map[scopeKind]string{
			skLibrary: libID,
			skBatch:   "batch-" + libID,
			skFinding: "find-" + libID,
			skCase:    "demo-" + libID,
			skGroup:   "group-" + libID,
			skPR:      "pr-" + libID,
		}
	}
	return env
}

// 测试身份集。
var (
	idOursAdmin  = &auth.Identity{Username: "admin1", Role: "admin", Org: "ours"}
	idOursDev    = &auth.Identity{Username: "dev1", Role: "dev", Org: "ours"}
	idOursViewer = &auth.Identity{Username: "view1", Role: "viewer", Org: "ours"}
	idVendorADev = &auth.Identity{Username: "vadev", Role: "dev", Org: "vendor", VendorID: "vend-a"}
	idVendorBAdm = &auth.Identity{Username: "vbadmin", Role: "vendor_admin", Org: "vendor", VendorID: "vend-b"}
)

// newGateRequest 构造带身份与路径参数的请求（skCase 额外带 type=demo）。
func newGateRequest(ident *auth.Identity, kind scopeKind, objID string) *http.Request {
	r := httptest.NewRequest("POST", "/api/test/"+objID, nil)
	r = r.WithContext(auth.WithIdentity(r.Context(), ident))
	if kind == skCase {
		r.SetPathValue("type", "demo")
	}
	r.SetPathValue("id", objID)
	return r
}

// libKeys 三个库 key 的固定顺序（表驱动输出稳定）。
var libKeys = []string{"libA", "libB", "libOurs"}

func TestLibWriteGateMatrix(t *testing.T) {
	env := newPolicyEnv(t)
	// 身份 → 各库是否放行（CanWriteLibrary 语义：admin/我方 dev 全库，viewer 全拒，供应商仅本方库）
	identities := []struct {
		name  string
		id    *auth.Identity
		allow map[string]bool
	}{
		{"admin", idOursAdmin, map[string]bool{"libA": true, "libB": true, "libOurs": true}},
		{"ours_dev", idOursDev, map[string]bool{"libA": true, "libB": true, "libOurs": true}},
		{"viewer", idOursViewer, map[string]bool{"libA": false, "libB": false, "libOurs": false}},
		{"vendorA_dev", idVendorADev, map[string]bool{"libA": true, "libB": false, "libOurs": false}},
		{"vendorB_admin", idVendorBAdm, map[string]bool{"libA": false, "libB": true, "libOurs": false}},
	}
	kinds := []scopeKind{skLibrary, skBatch, skFinding, skCase, skGroup, skPR}
	for _, kind := range kinds {
		for _, idc := range identities {
			for _, libKey := range libKeys {
				t.Run(fmt.Sprintf("%s/%s/%s", scopeEntity(kind), idc.name, libKey), func(t *testing.T) {
					r := newGateRequest(idc.id, kind, env.objs[libKey][kind])
					w := httptest.NewRecorder()
					got := env.srv.libWriteGate(w, r, kind)
					want := idc.allow[libKey]
					if got != want {
						t.Fatalf("libWriteGate 返回 %v，期望 %v", got, want)
					}
					if !want && w.Code != 403 {
						t.Fatalf("拒绝时状态码 = %d，期望 403", w.Code)
					}
				})
			}
		}
	}
}

func TestScopeReadMatrix(t *testing.T) {
	env := newPolicyEnv(t)
	// 读守卫：我方（含 viewer）全可见；供应商仅本方库，其余 404（不泄露存在性）。
	identities := []struct {
		name  string
		id    *auth.Identity
		allow map[string]bool
	}{
		{"admin", idOursAdmin, map[string]bool{"libA": true, "libB": true, "libOurs": true}},
		{"ours_dev", idOursDev, map[string]bool{"libA": true, "libB": true, "libOurs": true}},
		{"viewer", idOursViewer, map[string]bool{"libA": true, "libB": true, "libOurs": true}},
		{"vendorA_dev", idVendorADev, map[string]bool{"libA": true, "libB": false, "libOurs": false}},
		{"vendorB_admin", idVendorBAdm, map[string]bool{"libA": false, "libB": true, "libOurs": false}},
	}
	kinds := []scopeKind{skLibrary, skBatch, skFinding, skCase, skGroup, skPR}
	for _, kind := range kinds {
		for _, idc := range identities {
			for _, libKey := range libKeys {
				t.Run(fmt.Sprintf("%s/%s/%s", scopeEntity(kind), idc.name, libKey), func(t *testing.T) {
					r := newGateRequest(idc.id, kind, env.objs[libKey][kind])
					w := httptest.NewRecorder()
					nextCalled := false
					env.srv.scopeRead(kind, func(w http.ResponseWriter, r *http.Request) {
						nextCalled = true
						w.WriteHeader(204)
					})(w, r)
					want := idc.allow[libKey]
					if want {
						if !nextCalled || w.Code != 204 {
							t.Fatalf("应放行：nextCalled=%v code=%d", nextCalled, w.Code)
						}
					} else {
						if nextCalled || w.Code != 404 {
							t.Fatalf("应 404：nextCalled=%v code=%d", nextCalled, w.Code)
						}
					}
				})
			}
		}
	}
}

// 对象不存在时两道门都放行（handler/store 404 语义兜底），viewer 也不例外。
func TestGatesPassThroughWhenObjectMissing(t *testing.T) {
	env := newPolicyEnv(t)
	kinds := []scopeKind{skLibrary, skBatch, skFinding, skCase, skGroup, skPR}
	for _, kind := range kinds {
		t.Run(scopeEntity(kind), func(t *testing.T) {
			r := newGateRequest(idOursViewer, kind, "no-such-id")
			w := httptest.NewRecorder()
			if !env.srv.libWriteGate(w, r, kind) {
				t.Fatalf("对象不存在应放行写门，code=%d", w.Code)
			}
			w2 := httptest.NewRecorder()
			called := false
			env.srv.scopeRead(kind, func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(204)
			})(w2, newGateRequest(idVendorADev, kind, "no-such-id"))
			if !called || w2.Code != 204 {
				t.Fatalf("对象不存在应放行读守卫：called=%v code=%d", called, w2.Code)
			}
		})
	}
}

func TestDualOwnerGrant(t *testing.T) {
	env := newPolicyEnv(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.st.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("种子数据失败: %v", err)
		}
	}
	exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,dev_owner,test_owner)
	      VALUES('lib-dual','双责任人','https://a/b','https://a/c',' 张三 ','张三')`) // 带空白也要 trim 命中
	exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,dev_owner,test_owner)
	      VALUES('lib-split','分工','https://a/d','https://a/e','张三','李四')`)
	exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url)
	      VALUES('lib-noowner','无责任人','https://a/f','https://a/g')`)
	exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,vendor_id,dev_owner,test_owner)
	      VALUES('lib-vdual','供应商双责任人','https://a/h','https://a/i','vend-a','vadev','vadev')`)

	cases := []struct {
		name  string
		id    *auth.Identity
		libID string
		want  bool
	}{
		{"姓名命中同人库", &auth.Identity{Username: "zhangsan", Name: "张三", Role: "dev", Org: "ours"}, "lib-dual", true},
		{"用户名命中同人库", &auth.Identity{Username: "张三", Role: "dev", Org: "ours"}, "lib-dual", true},
		{"非同人不命中", &auth.Identity{Username: "other", Name: "其他", Role: "dev", Org: "ours"}, "lib-dual", false},
		{"责任人不同人豁免", &auth.Identity{Username: "张三", Role: "dev", Org: "ours"}, "lib-split", false},
		{"空owner不命中", &auth.Identity{Username: "张三", Role: "dev", Org: "ours"}, "lib-noowner", false},
		{"空libID直接false", &auth.Identity{Username: "张三", Role: "dev", Org: "ours"}, "", false},
		{"库不存在不命中", &auth.Identity{Username: "张三", Role: "dev", Org: "ours"}, "lib-gone", false},
		{"供应商用户本方库内可命中", &auth.Identity{Username: "vadev", Role: "dev", Org: "vendor", VendorID: "vend-a"}, "lib-vdual", true},
		{"供应商别家库豁免也不命中owner", &auth.Identity{Username: "vbdev", Role: "dev", Org: "vendor", VendorID: "vend-b"}, "lib-vdual", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := env.srv.dualOwnerGrant(ctx, tc.id, tc.libID)
			if err != nil {
				t.Fatalf("dualOwnerGrant err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("dualOwnerGrant = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// authz_deny 审计：供应商被拒（403 写 / 404 读）留痕；我方 viewer 被拒不记（同阵营噪音）。
func TestDenyAudit(t *testing.T) {
	env := newPolicyEnv(t)
	countAudit := func(mode string) int {
		var n int
		if err := env.st.DB.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM audit_log WHERE action='authz_deny' AND detail LIKE ?`,
			`%"mode":"`+mode+`"%`).Scan(&n); err != nil {
			t.Fatalf("查审计失败: %v", err)
		}
		return n
	}
	// 供应商写别家库 → 403 + mode=write 审计
	w := httptest.NewRecorder()
	env.srv.libWriteGate(w, newGateRequest(idVendorADev, skFinding, env.objs["libB"][skFinding]), skFinding)
	if w.Code != 403 {
		t.Fatalf("供应商写别家库应 403，code=%d", w.Code)
	}
	if n := countAudit("write"); n != 1 {
		t.Fatalf("供应商写拒绝应记 1 条 authz_deny，实际 %d", n)
	}
	// viewer 写被拒 → 403 但不记审计（仅跨阵营留痕）
	w = httptest.NewRecorder()
	env.srv.libWriteGate(w, newGateRequest(idOursViewer, skFinding, env.objs["libA"][skFinding]), skFinding)
	if w.Code != 403 {
		t.Fatalf("viewer 写应 403，code=%d", w.Code)
	}
	if n := countAudit("write"); n != 1 {
		t.Fatalf("viewer 写拒绝不应新增审计，实际 %d", n)
	}
	// 供应商读别家库 → 404 + mode=read 审计
	w = httptest.NewRecorder()
	env.srv.scopeRead(skFinding, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })(
		w, newGateRequest(idVendorADev, skFinding, env.objs["libB"][skFinding]))
	if w.Code != 404 {
		t.Fatalf("供应商读别家库应 404，code=%d", w.Code)
	}
	if n := countAudit("read"); n != 1 {
		t.Fatalf("供应商读拒绝应记 1 条 authz_deny，实际 %d", n)
	}
	// 审计落库归属 library_id（admin 审计页按库过滤用）
	var libID string
	if err := env.st.DB.QueryRowContext(context.Background(),
		`SELECT library_id FROM audit_log WHERE action='authz_deny' LIMIT 1`).Scan(&libID); err != nil {
		t.Fatalf("查审计 library_id 失败: %v", err)
	}
	if libID != "lib-b" {
		t.Fatalf("authz_deny 归属库 = %q，期望 lib-b", libID)
	}
}
