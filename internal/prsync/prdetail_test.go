package prsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestPRDetail 人工录入自动补全的字段解析（httptest 模拟 GitCode API；录入留空标题曾产生无标题组）。
func TestPRDetail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v5/repos/example-scan/demo/pulls/4" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"title":"fix: 标题","state":"open","user":{"login":"someone"},"base":{"ref":"master"}}`))
	}))
	defer srv.Close()

	c := New("token")
	c.base = srv.URL + "/api/v5"
	title, base, state, author, err := c.PRDetail(context.Background(), "example-scan", "demo", 4)
	if err != nil {
		t.Fatal(err)
	}
	if title != "fix: 标题" || base != "master" || state != "open" || author != "someone" {
		t.Fatalf("解析不符: %q %q %q %q", title, base, state, author)
	}
	// 404 → 报错（调用方降级保留用户手填值）
	if _, _, _, _, err := c.PRDetail(context.Background(), "example-scan", "demo", 999); err == nil {
		t.Fatal("不存在的 PR 应报错")
	}
}
