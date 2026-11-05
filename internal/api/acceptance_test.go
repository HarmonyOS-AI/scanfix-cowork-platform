// 项目验收 HTTP 级测试（复用 handlers_test.go 的 httpEnv）：角色矩阵 + LibScope 过滤 + 状态置通过留痕。
package api

import (
	"net/http"
	"net/url"
	"testing"
)

// TestAcceptanceRoleMatrix 验收角色矩阵（拍板 #4/#5）：
// admin/test1 可写；dev1/viewer1 只读；vendor_admin 读本方库写 403；供应商 dev 403（整页不可见）。
func TestAcceptanceRoleMatrix(t *testing.T) {
	env := newHTTPEnv(t)
	ckAdmin := env.as(t, "admin")
	ckTest := env.as(t, "test1")
	ckDev := env.as(t, "dev1")
	ckViewer := env.as(t, "viewer1")
	ckVA := env.as(t, "vadmin")
	ckVDev := env.as(t, "vadev")

	// 列表：我方四角色 + vendor_admin 可见；供应商 dev 403
	for username, ck := range map[string]*http.Cookie{
		"admin": ckAdmin, "test1": ckTest, "dev1": ckDev, "viewer1": ckViewer, "vadmin": ckVA,
	} {
		if code, _ := env.do(t, "GET", "/api/acceptance", ck, nil); code != 200 {
			t.Fatalf("%s 读列表应 200, got %d", username, code)
		}
	}
	if code, _ := env.do(t, "GET", "/api/acceptance", ckVDev, nil); code != 403 {
		t.Fatalf("供应商 dev 读列表应 403, got %d", code)
	}
	if code, _ := env.do(t, "GET", "/api/acceptance/export", ckVDev, nil); code != 403 {
		t.Fatalf("供应商 dev 导出应 403, got %d", code)
	}

	// 写门：dev/viewer/vendor_admin/供应商 dev 全 403；admin/test 通过
	for username, ck := range map[string]*http.Cookie{
		"dev1": ckDev, "viewer1": ckViewer, "vadmin": ckVA, "vadev": ckVDev,
	} {
		if code, _ := env.do(t, "PUT", "/api/libraries/"+env.libOwn+"/acceptance", ck, map[string]string{"status": "通过"}); code != 403 {
			t.Fatalf("%s 改状态应 403, got %d", username, code)
		}
		if code, _ := env.do(t, "POST", "/api/libraries/"+env.libOwn+"/acceptance/issues", ck, map[string]string{"description": "x"}); code != 403 {
			t.Fatalf("%s 建问题应 403, got %d", username, code)
		}
	}
	for username, ck := range map[string]*http.Cookie{"admin": ckAdmin, "test1": ckTest} {
		if code, m := env.doMap(t, "PUT", "/api/libraries/"+env.libOwn+"/acceptance", ck, map[string]string{"status": "通过"}); code != 200 || m["status"] != "通过" {
			t.Fatalf("%s 置通过失败: %d %v", username, code, m)
		}
	}

	// 非法状态 400
	if code, _ := env.do(t, "PUT", "/api/libraries/"+env.libOwn+"/acceptance", ckAdmin, map[string]string{"status": "待定"}); code != 400 {
		t.Fatalf("非法状态应 400, got %d", code)
	}

	// 问题 CRUD + 闭环（test 操作，admin 删）
	code, issue := env.doMap(t, "POST", "/api/libraries/"+env.libOwn+"/acceptance/issues", ckTest, map[string]string{"description": "偶现白屏"})
	if code != 201 || issue["description"] != "偶现白屏" || issue["closed"] != false {
		t.Fatalf("建问题失败: %d %v", code, issue)
	}
	issueID := issue["id"].(string)
	code, up := env.doMap(t, "PUT", "/api/acceptance/issues/"+issueID, ckTest, map[string]any{"closed": true})
	if code != 200 || up["closed"] != true {
		t.Fatalf("闭环失败: %d %v", code, up)
	}
	if code, _ := env.do(t, "DELETE", "/api/acceptance/issues/"+issueID, ckAdmin, nil); code != 200 {
		t.Fatalf("删问题应 200, got %d", code)
	}
	if code, _ := env.do(t, "PUT", "/api/acceptance/issues/"+issueID, ckAdmin, map[string]any{"closed": false}); code != 404 {
		t.Fatalf("软删后更新应 404, got %d", code)
	}

	// 状态置通过后：验收人=操作人、验收通过时间非 0；改回未验收清空
	_, st1 := env.doMap(t, "PUT", "/api/libraries/"+env.libOwn+"/acceptance", ckTest, map[string]string{"status": "通过"})
	if st1["accepted_by"] != "test1" {
		t.Fatalf("验收人应为操作人: %v", st1)
	}
	if st1["accepted_at"].(float64) <= 0 {
		t.Fatalf("通过时间应非 0: %v", st1)
	}
	_, st2 := env.doMap(t, "PUT", "/api/libraries/"+env.libOwn+"/acceptance", ckAdmin, map[string]string{"status": "未验收"})
	if st2["accepted_by"] != "" || st2["accepted_at"].(float64) != 0 {
		t.Fatalf("改回未验收应清空验收人/时间: %v", st2)
	}
}

// TestAcceptanceVendorScope vendor_admin 只见本方库（LibScope）；写仍 403。
func TestAcceptanceVendorScope(t *testing.T) {
	env := newHTTPEnv(t)
	ckVA := env.as(t, "vadmin")
	code, rows := env.doList(t, "GET", "/api/acceptance", ckVA)
	if code != 200 {
		t.Fatalf("vendor_admin 读列表应 200, got %d", code)
	}
	for _, r := range rows {
		if r["id"] != env.libA {
			t.Fatalf("vendor_admin 只应见本方库 libA, got %v", r["id"])
		}
	}
	if code, _ := env.do(t, "PUT", "/api/libraries/"+env.libA+"/acceptance", ckVA, map[string]string{"status": "通过"}); code != 403 {
		t.Fatalf("vendor_admin 写应 403, got %d", code)
	}
	// 越权：对本方库建问题也 403（写门角色拒绝优先）
	if code, _ := env.do(t, "POST", "/api/libraries/"+env.libA+"/acceptance/issues", ckVA, map[string]string{"description": "x"}); code != 403 {
		t.Fatalf("vendor_admin 建问题应 403, got %d", code)
	}
	// 跨阵营写拒记 authz_deny（audit_log）
	var deny int
	if err := env.st.DB.QueryRow(
		`SELECT COUNT(*) FROM audit_log WHERE action='authz_deny' AND username='vadmin' AND entity_type='acceptance'`).Scan(&deny); err != nil {
		t.Fatal(err)
	}
	if deny == 0 {
		t.Fatal("vendor 写拒应留 authz_deny 审计")
	}
}

// TestAcceptanceExport 供应商 dev 之外登录即可导出；筛选参数进 store 口径（status 只出命中库）。
func TestAcceptanceExport(t *testing.T) {
	env := newHTTPEnv(t)
	ckAdmin := env.as(t, "admin")
	if _, err := env.st.SetAcceptance(t.Context(), env.libOwn, "通过", "admin"); err != nil {
		t.Fatal(err)
	}
	code, data := env.do(t, "GET", "/api/acceptance/export?status=通过", ckAdmin, nil)
	if code != 200 {
		t.Fatalf("导出应 200, got %d", code)
	}
	// xlsx 头魔数（PK）
	if len(data) < 2 || data[0] != 'P' || data[1] != 'K' {
		t.Fatalf("响应应为 xlsx 文件: %x", data[:min(4, len(data))])
	}
	// 非法 status 参数 400（handler 预校验；多选合法值仍 200）
	if code, _ := env.do(t, "GET", "/api/acceptance/export?status=待定", ckAdmin, nil); code != 400 {
		t.Fatalf("非法 status 应 400, got %d", code)
	}
	if code, _ := env.do(t, "GET", "/api/acceptance/export?status="+url.QueryEscape("通过,未验收"), ckAdmin, nil); code != 200 {
		t.Fatalf("合法多选 status 应 200, got %d", code)
	}
}
