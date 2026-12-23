package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteErrBusyMapping(t *testing.T) {
	// 真实 modernc BUSY 文本 → 503 友好提示（即使调用方误传 400）。
	r := httptest.NewRecorder()
	writeErr(r, 400, "database is locked (5) (SQLITE_BUSY)")
	if r.Code != http.StatusServiceUnavailable {
		t.Fatalf("BUSY 应返回 503，实际 %d", r.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(r.Body.Bytes(), &body); err != nil || body["error"] != "数据库正忙，请稍后重试" {
		t.Fatalf("503 响应体不符: %v %v", body, err)
	}

	// SQLITE_LOCKED 变体文本 → 503。
	r2 := httptest.NewRecorder()
	writeErr(r2, 500, "database table is locked (6) (SQLITE_LOCKED)")
	if r2.Code != http.StatusServiceUnavailable {
		t.Fatalf("SQLITE_LOCKED 应返回 503，实际 %d", r2.Code)
	}

	// 用户输入恰好含 SQLITE_BUSY 字样的普通业务 400 → 保持 400 不误伤。
	r3 := httptest.NewRecorder()
	writeErr(r3, 400, "owner_type 非法: SQLITE_BUSY")
	if r3.Code != http.StatusBadRequest {
		t.Fatalf("普通 400 不应被误改为 503，实际 %d", r3.Code)
	}

	// 普通 500 保持原样。
	r4 := httptest.NewRecorder()
	writeErr(r4, 500, "boom")
	if r4.Code != http.StatusInternalServerError {
		t.Fatalf("普通 500 应保持 500，实际 %d", r4.Code)
	}
}
