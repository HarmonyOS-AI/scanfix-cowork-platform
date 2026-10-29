package api

import (
	"net/http"
	"testing"
)

// TestStatsCacheWriteInvalidation 统计短缓存允许 5 秒内的后台直写延迟，但业务写后必须立即失效。
func TestStatsCacheWriteInvalidation(t *testing.T) {
	env := newHTTPEnv(t)
	admin := env.as(t, "admin")
	total := func() float64 {
		code, body := env.doMap(t, http.MethodGet, "/api/libraries-progress", admin, nil)
		if code != 200 {
			t.Fatalf("读取进度=%d %v", code, body)
		}
		row := body[env.libA].(map[string]any)
		return row["findings_total"].(float64)
	}
	if got := total(); got != 1 {
		t.Fatalf("初始问题数=%v，期望 1", got)
	}
	if _, err := env.st.DB.Exec(`INSERT INTO whitebox_findings(id,batch_id,finding_key,title) VALUES('cache-new',?,'CACHE-NEW','缓存失效')`, env.batchA); err != nil {
		t.Fatal(err)
	}
	if got := total(); got != 1 {
		t.Fatalf("短窗口内应复用缓存，问题数=%v", got)
	}
	code, body := env.doMap(t, http.MethodPost, "/api/meta/problem-types", admin, map[string]string{"type": "缓存失效测试类型"})
	if code != 200 {
		t.Fatalf("写入业务数据=%d %v", code, body)
	}
	if got := total(); got != 2 {
		t.Fatalf("业务写后统计缓存必须立即失效，问题数=%v，期望 2", got)
	}
}
