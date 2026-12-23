// 项目验收 HTTP 级测试（复用 handlers_test.go 的 httpEnv）：角色矩阵 + LibScope 过滤 + 状态置通过留痕。
package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

// TestAcceptanceRoleMatrix 验收角色矩阵（拍板 #4/#5/#19）：
// admin/test1 可写；dev1/viewer1/vendor 阵营只读（供应商 dev/test 可看本方库、写 403；原拍板 #4 整页 403 已废弃）。
func TestAcceptanceRoleMatrix(t *testing.T) {
	env := newHTTPEnv(t)
	ckAdmin := env.as(t, "admin")
	ckTest := env.as(t, "test1")
	ckDev := env.as(t, "dev1")
	ckViewer := env.as(t, "viewer1")
	ckVA := env.as(t, "vadmin")
	ckVDev := env.as(t, "vadev")

	// 列表：全员可读（含供应商 dev）；导出同口径（可见集以内）
	for username, ck := range map[string]*http.Cookie{
		"admin": ckAdmin, "test1": ckTest, "dev1": ckDev, "viewer1": ckViewer, "vadmin": ckVA, "vadev": ckVDev,
	} {
		if code, _ := env.do(t, "GET", "/api/acceptance", ck, nil); code != 200 {
			t.Fatalf("%s 读列表应 200, got %d", username, code)
		}
	}
	if code, _ := env.do(t, "GET", "/api/acceptance/export", ckVDev, nil); code != 200 {
		t.Fatalf("供应商 dev 导出应 200, got %d", code)
	}
	// 供应商 dev 可见集=本方库（只见 libA，不见我方库）
	code, rows := env.doList(t, "GET", "/api/acceptance", ckVDev)
	if code != 200 {
		t.Fatalf("供应商 dev 读列表应 200, got %d", code)
	}
	for _, r := range rows {
		if r["id"] != env.libA {
			t.Fatalf("供应商 dev 只应见本方库 libA, got %v", r["id"])
		}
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
	// 默认交付件问题；新字段透传（用例问题带分支/demo/用例编号）
	if issue["issue_type"] != "交付件问题" {
		t.Fatalf("默认问题类型应为交付件问题: %v", issue["issue_type"])
	}
	code, ci := env.doMap(t, "POST", "/api/libraries/"+env.libOwn+"/acceptance/issues", ckTest, map[string]string{
		"description": "滑动卡顿", "issue_type": "用例问题", "branch": "br_0.72_0824", "demo": "灰盒", "case_no": "C01-003",
	})
	if code != 201 || ci["issue_type"] != "用例问题" || ci["demo"] != "灰盒" || ci["case_no"] != "C01-003" {
		t.Fatalf("用例问题建失败: %d %v", code, ci)
	}
	// 新建审计必须保存实际入库字段，便于追溯创建时的问题类型与用例上下文。
	var auditDetail string
	if err := env.st.DB.QueryRow(
		`SELECT detail FROM audit_log WHERE action='create' AND entity_type='acceptance_issue' AND entity_id=?`, ci["id"]).Scan(&auditDetail); err != nil {
		t.Fatalf("查新建审计失败: %v", err)
	}
	var auditFields map[string]any
	if err := json.Unmarshal([]byte(auditDetail), &auditFields); err != nil {
		t.Fatalf("新建审计详情应为 JSON: %q, %v", auditDetail, err)
	}
	for k, want := range map[string]any{
		"description": "滑动卡顿", "issue_type": "用例问题", "branch": "br_0.72_0824", "demo": "灰盒", "case_no": "C01-003",
	} {
		if auditFields[k] != want {
			t.Fatalf("新建审计字段 %s = %v，期望 %v；detail=%s", k, auditFields[k], want, auditDetail)
		}
	}
	if code, _ := env.do(t, "POST", "/api/libraries/"+env.libOwn+"/acceptance/issues", ckTest, map[string]string{"description": "x", "issue_type": "其他"}); code != 400 {
		t.Fatalf("非法 issue_type 应 400, got %d", code)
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

// TestAcceptanceAssignAPI 批量指派测试验收人（拍板 #18）：仅 admin；空 library_ids 400；指派落 acc_assignee。
func TestAcceptanceAssignAPI(t *testing.T) {
	env := newHTTPEnv(t)
	ckAdmin := env.as(t, "admin")
	ckTest := env.as(t, "test1")

	// 非 admin 403（test1 是验收编辑角色，但指派是平台方管理动作）
	if code, _ := env.do(t, "POST", "/api/acceptance/assign", ckTest, map[string]any{"library_ids": []string{env.libOwn}, "assignee": "test1"}); code != 403 {
		t.Fatalf("test1 指派应 403, got %d", code)
	}
	// 空 library_ids 400
	if code, _ := env.do(t, "POST", "/api/acceptance/assign", ckAdmin, map[string]any{"library_ids": []string{}, "assignee": "test1"}); code != 400 {
		t.Fatalf("空 library_ids 应 400, got %d", code)
	}
	// admin 指派成功；未验收库预指派（acc_assignee 有值、acc_status 未验收）
	code, m := env.doMap(t, "POST", "/api/acceptance/assign", ckAdmin, map[string]any{"library_ids": []string{env.libOwn}, "assignee": "test1"})
	if code != 200 || m["assigned"].(float64) != 1 {
		t.Fatalf("指派失败: %d %v", code, m)
	}
	code, rows := env.doList(t, "GET", "/api/acceptance", ckAdmin)
	if code != 200 {
		t.Fatalf("读列表应 200, got %d", code)
	}
	var hit map[string]any
	for _, r := range rows {
		if r["id"] == env.libOwn {
			hit = r
		}
	}
	if hit == nil || hit["acc_assignee"] != "test1" || hit["acc_by"] != "test1" {
		t.Fatalf("列表应带出指派: %v", hit)
	}
	// 清除指派（空串）回退口径
	if code, m := env.doMap(t, "POST", "/api/acceptance/assign", ckAdmin, map[string]any{"library_ids": []string{env.libOwn}, "assignee": ""}); code != 200 || m["assigned"].(float64) != 1 {
		t.Fatalf("清除指派失败: %d %v", code, m)
	}
	if _, rows := env.doList(t, "GET", "/api/acceptance", ckAdmin); true {
		for _, r := range rows {
			if r["id"] == env.libOwn && r["acc_assignee"] != "" {
				t.Fatalf("清除后 acc_assignee 应为空: %v", r["acc_assignee"])
			}
		}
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

// TestAcceptanceIssueVerdictAPI 验收问题判定 API：默认是问题、非问题理由必填、改回自动重开，角色门不变。
func TestAcceptanceIssueVerdictAPI(t *testing.T) {
	env := newHTTPEnv(t)
	ckTest := env.as(t, "test1")
	ckVDev := env.as(t, "vadev")
	code, issue := env.doMap(t, "POST", "/api/libraries/"+env.libOwn+"/acceptance/issues", ckTest, map[string]string{
		"description": "与开发复核疑似问题",
	})
	if code != 201 || issue["verdict"] != "是问题" || issue["verdict_note"] != "" || issue["closed"] != false {
		t.Fatalf("默认判定不符: %d %v", code, issue)
	}
	if code, _ := env.do(t, "POST", "/api/libraries/"+env.libOwn+"/acceptance/issues", ckTest, map[string]string{
		"description": "无理由非问题", "verdict": "非问题",
	}); code != 400 {
		t.Fatalf("非问题缺理由应 400: %d", code)
	}
	issueID := issue["id"].(string)
	code, up := env.doMap(t, "PUT", "/api/acceptance/issues/"+issueID, ckTest, map[string]any{
		"verdict": "非问题", "verdict_note": "与开发确认是预期行为",
	})
	if code != 200 || up["verdict"] != "非问题" || up["closed"] != true || up["updated_by"] != "test1" {
		t.Fatalf("非问题更新失败: %d %v", code, up)
	}
	code, up = env.doMap(t, "PUT", "/api/acceptance/issues/"+issueID, ckTest, map[string]any{
		"verdict": "是问题",
	})
	if code != 200 || up["verdict"] != "是问题" || up["closed"] != false {
		t.Fatalf("改回是问题应重开: %d %v", code, up)
	}
	if code, _ := env.do(t, "PUT", "/api/acceptance/issues/"+issueID, ckVDev, map[string]any{
		"verdict": "非问题", "verdict_note": "越权",
	}); code != 403 {
		t.Fatalf("供应商写仍应 403: %d", code)
	}
}
