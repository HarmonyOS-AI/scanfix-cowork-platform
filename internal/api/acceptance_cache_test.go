package api

import (
	"strings"
	"testing"
)

// TestAcceptanceListShortCache 验收主列表走 5s 短缓存：直改库（未经 API）5s 内复用旧缓存；
// 经 API 写请求后中间件清空缓存，下一次读立即看到新数据。
func TestAcceptanceListShortCache(t *testing.T) {
	env := newHTTPEnv(t)
	ck := env.as(t, "admin")

	code, body1 := env.do(t, "GET", "/api/acceptance", ck, nil)
	if code != 200 {
		t.Fatalf("首次 GET /api/acceptance 状态=%d body=%s", code, body1)
	}

	// 直接落库一个新验收问题（绕过 API，不清缓存）：5s 内列表仍返回缓存快照。
	if _, err := env.st.DB.Exec(`INSERT INTO acceptance_issues(id,library_id,description,issue_type,verdict,created_by,updated_by)
		VALUES('acc-cache-direct-1',?,'缓存外直插标记问题XYZ','交付件问题','是问题','test','test')`, env.libOwn); err != nil {
		t.Fatal(err)
	}
	code, body2 := env.do(t, "GET", "/api/acceptance", ck, nil)
	if code != 200 || string(body2) != string(body1) {
		t.Fatalf("5s 缓存窗口内两次 GET 应返回一致缓存内容: code=%d 相同=%v", code, string(body2) == string(body1))
	}

	// 经 API 写一个新验收问题 → 触发中间件失效缓存 → 下一次 GET 立即看到新旧两条数据。
	code, wbody := env.do(t, "POST", "/api/libraries/"+env.libOwn+"/acceptance/issues", ck, map[string]any{
		"description": "HTTP新建标记问题ABC",
	})
	if code != 201 && code != 200 {
		t.Fatalf("HTTP 新建验收问题失败: %d %s", code, wbody)
	}
	code, body3 := env.do(t, "GET", "/api/acceptance", ck, nil)
	if code != 200 {
		t.Fatalf("第三次 GET 失败: %d", code)
	}
	s3 := string(body3)
	if !strings.Contains(s3, "缓存外直插标记问题XYZ") || !strings.Contains(s3, "HTTP新建标记问题ABC") {
		t.Fatalf("API 写后缓存失效，应同时读到新旧两条验收问题")
	}
}
