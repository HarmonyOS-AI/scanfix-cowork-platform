// 验收反馈 HTTP 级测试：角色矩阵、库隔离、多轮状态、问题详情与审计。
package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"scanfix/internal/store"
)

func TestFeedbackAPIFlowAndPermissions(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	ckAdmin := env.as(t, "admin")
	ckTest := env.as(t, "test1")
	ckDev := env.as(t, "dev1")
	ckVDev := env.as(t, "vadev")
	ckVA := env.as(t, "vadmin")
	if _, err := env.st.DB.ExecContext(ctx, `UPDATE libraries SET dev_owner='vadev',test_owner='test1' WHERE id=?`, env.libA); err != nil {
		t.Fatal(err)
	}
	// 非责任人与另一供应商账号用于边界验证。
	for _, u := range []struct{ name, vendor string }{{"vaother", env.vendAID}, {"vbdev", env.vendBID}} {
		hash, err := store.HashPassword(testPassword(u.name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.st.CreateUser(ctx, store.DBUser{Username: u.name, Org: "vendor", VendorID: u.vendor, Role: "dev", PasswordHash: hash}, "seed"); err != nil {
			t.Fatal(err)
		}
	}
	ckOther := env.as(t, "vaother")
	ckCross := env.as(t, "vbdev")
	code, issue := env.doMap(t, "POST", "/api/libraries/"+env.libA+"/acceptance/issues", ckTest, map[string]string{"description": "验收问题详情"})
	if code != 201 {
		t.Fatalf("创建验收问题失败: %d", code)
	}
	issueID := issue["id"].(string)

	code, detail := env.doMap(t, "GET", "/api/acceptance/issues/"+issueID, ckVDev, nil)
	if code != 200 || detail["can_feedback"] != true || detail["can_review"] != false {
		t.Fatalf("供应商责任人应可读并反馈但不可复核: %d %v", code, detail)
	}
	if code, _ := env.do(t, "GET", "/api/acceptance/issues/"+issueID, ckCross, nil); code != 404 {
		t.Fatalf("跨供应商读问题详情应 404, got %d", code)
	}
	if code, _ := env.do(t, "POST", "/api/libraries/"+env.libA+"/feedback", ckDev, map[string]string{"body": "我方开发不应走供应商反馈"}); code != 403 {
		t.Fatalf("我方开发反馈应 403, got %d", code)
	}
	if code, _ := env.do(t, "POST", "/api/libraries/"+env.libA+"/feedback", ckOther, map[string]string{"body": "非责任人"}); code != 403 {
		t.Fatalf("非责任人反馈应 403, got %d", code)
	}

	code, th := env.doMap(t, "POST", "/api/libraries/"+env.libA+"/feedback", ckVDev, map[string]any{
		"body": "对验收结论有疑问", "acceptance_issue_id": issueID,
	})
	if code != 201 || th["status"] != "待复核" || th["can_reply"] != true || th["can_review"] != false {
		t.Fatalf("供应商创建反馈失败: %d %v", code, th)
	}
	threadID := th["id"].(string)
	// 反馈消息图片：责任人可上传，非责任人 403；平台测试可读附件列表。
	msgID := th["messages"].([]any)[0].(map[string]any)["id"].(string)
	oldUploadDir := store.UploadDir
	store.UploadDir = t.TempDir()
	t.Cleanup(func() { store.UploadDir = oldUploadDir })
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII=")
	upload := func(ck *http.Cookie) int {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, _ := mw.CreateFormFile("file", "evidence.png")
		_, _ = part.Write(png)
		_ = mw.Close()
		req, _ := http.NewRequest("POST", env.ts.URL+"/api/attachments?owner_type=feedback_message&owner_id="+msgID, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.AddCookie(ck)
		resp, err := env.cli.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if code := upload(ckVDev); code != 201 {
		t.Fatalf("责任人上传反馈图片应 201, got %d", code)
	}
	if code := upload(ckOther); code != 403 {
		t.Fatalf("非责任人上传反馈图片应 403, got %d", code)
	}
	if code, _ := env.do(t, "GET", "/api/attachments?owner_type=feedback_message&owner_id="+msgID, ckTest, nil); code != 200 {
		t.Fatalf("平台测试读反馈图片应 200, got %d", code)
	}
	if code, _ := env.do(t, "POST", "/api/feedback/"+threadID+"/replies", ckVDev, map[string]any{"body": "补充", "need_more": true}); code != 403 {
		t.Fatalf("供应商要求补充应 403, got %d", code)
	}
	code, th = env.doMap(t, "POST", "/api/feedback/"+threadID+"/replies", ckTest, map[string]any{"body": "请补充真机证据", "need_more": true})
	if code != 200 || th["status"] != "待供应商反馈" {
		t.Fatalf("平台要求补充失败: %d %v", code, th)
	}
	code, th = env.doMap(t, "POST", "/api/feedback/"+threadID+"/replies", ckVDev, map[string]string{"body": "已补充证据"})
	if code != 200 || th["status"] != "待复核" {
		t.Fatalf("供应商继续反馈失败: %d %v", code, th)
	}
	if code, _ := env.do(t, "POST", "/api/feedback/"+threadID+"/review", ckVA, map[string]string{"body": "供应商管理员不能复核"}); code != 403 {
		t.Fatalf("供应商管理员复核应 403, got %d", code)
	}
	code, th = env.doMap(t, "POST", "/api/feedback/"+threadID+"/review", ckTest, map[string]string{"body": "已复核，维持结论"})
	if code != 200 || th["status"] != "已复核" || th["reviewed_by"] != "test1" {
		t.Fatalf("平台完成复核失败: %d %v", code, th)
	}
	code, th = env.doMap(t, "POST", "/api/feedback/"+threadID+"/replies", ckVA, map[string]string{"body": "供应商管理员补充说明"})
	if code != 200 || th["status"] != "待复核" {
		t.Fatalf("供应商管理员应可回复并重开: %d %v", code, th)
	}
	code, rows := env.doList(t, "GET", "/api/acceptance/issues/"+issueID+"/feedback", ckTest)
	if code != 200 || len(rows) != 1 || len(rows[0]["messages"].([]any)) != 5 {
		t.Fatalf("问题反馈列表/消息数错误: %d %v", code, rows)
	}
	// 库级综合反馈列表不得混入问题关联主题。
	code, libRows := env.doList(t, "GET", "/api/libraries/"+env.libA+"/feedback", ckVDev)
	if code != 200 || len(libRows) != 0 {
		t.Fatalf("库级列表不应包含问题反馈: %d %v", code, libRows)
	}
	if code, _ := env.do(t, "GET", "/api/feedback/"+threadID, ckCross, nil); code != 404 {
		t.Fatalf("跨供应商读反馈应 404, got %d", code)
	}
	// 新建审计带正文和验收问题引用，能追溯创建时内容。
	var audit string
	if err := env.st.DB.QueryRowContext(ctx,
		`SELECT detail FROM audit_log WHERE action='create' AND entity_type='feedback_thread' AND entity_id=?`, threadID).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(audit, "对验收结论有疑问") || !strings.Contains(audit, issueID) {
		t.Fatalf("新建反馈审计详情不完整: %s", audit)
	}
	// admin 同样具备平台复核能力（角色矩阵不是只允许 test）。
	if code, _ := env.do(t, "POST", "/api/feedback/"+threadID+"/review", ckAdmin, map[string]string{"body": "管理员复核"}); code != 200 {
		t.Fatalf("admin 复核应 200, got %d", code)
	}
}
