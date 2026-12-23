package api

import (
	"context"
	"testing"

	"scanfix/internal/store"
)

// TestTodoHTTPJourney 走真实 HTTP 路由验证读时重算：D2 出现 → 登记轮次后 D2 消、T2 出现 → 复核后 T2 消。
func TestTodoHTTPJourney(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	name := "todo-http"
	privateURL := "https://gitcode.test/example-scan/todo-http.git"
	upstreamURL := "https://gitcode.test/EXAMPLE-RN/todo-http.git"
	devOwner, testOwner := "dev1", "test1"
	lib, err := env.st.CreateLibrary(ctx, store.LibraryInput{
		Name: &name, PrivateRepoURL: &privateURL, UpstreamRepoURL: &upstreamURL,
		DevOwner: &devOwner, TestOwner: &testOwner,
	}, "seed")
	if err != nil {
		t.Fatalf("建待办测试库失败: %v", err)
	}
	branch := "br_todo_http"
	batch, err := env.st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &branch}, "seed")
	if err != nil {
		t.Fatalf("建待办测试批次失败: %v", err)
	}
	findingID := "find-todo-http"
	if _, err := env.st.DB.ExecContext(ctx,
		`INSERT INTO whitebox_findings(id,batch_id,finding_key,title) VALUES(?,?,?,?)`,
		findingID, batch.ID, "C01-TODO", "待办 HTTP 旅程问题"); err != nil {
		t.Fatalf("造待办测试问题失败: %v", err)
	}

	devCookie := env.as(t, "dev1")
	testCookie := env.as(t, "test1")
	code, body := env.doMap(t, "PUT", "/api/findings/"+findingID+"/dev-confirm", devCookie,
		map[string]string{"verdict": "是问题", "severity": "L1"})
	if code != 200 || body["status"] != "ok" {
		t.Fatalf("开发确认问题 = %d %v，期望 200 ok", code, body)
	}

	listTodo := func(cookieName, typ string) (map[string]any, []any) {
		t.Helper()
		cookie := devCookie
		if cookieName == "test" {
			cookie = testCookie
		}
		code, response := env.doMap(t, "GET", "/api/todos?type="+typ+"&page_size=50", cookie, nil)
		if code != 200 {
			t.Fatalf("%s 读取 %s 待办 = %d %v，期望 200", cookieName, typ, code, response)
		}
		items, ok := response["items"].([]any)
		if !ok {
			t.Fatalf("%s 读取 %s 待办 items 类型异常: %v", cookieName, typ, response)
		}
		return response, items
	}
	countTodo := func(cookieName string) float64 {
		t.Helper()
		cookie := devCookie
		if cookieName == "test" {
			cookie = testCookie
		}
		code, response := env.doMap(t, "GET", "/api/todos/count", cookie, nil)
		if code != 200 {
			t.Fatalf("%s 读取待办数 = %d %v，期望 200", cookieName, code, response)
		}
		count, ok := response["count"].(float64)
		if !ok {
			t.Fatalf("%s 待办数类型异常: %v", cookieName, response)
		}
		return count
	}

	response, items := listTodo("dev", "D2")
	if response["total"] != float64(1) || len(items) != 1 {
		t.Fatalf("确认后 D2 = total %v/items %d，期望 1/1", response["total"], len(items))
	}
	d2, ok := items[0].(map[string]any)
	if !ok || d2["object_id"] != findingID || d2["link"] != "#/issue/"+findingID+"/fix" {
		t.Fatalf("D2 条目或直达链接异常: %v", items[0])
	}
	if got := countTodo("dev"); got != 1 {
		t.Fatalf("确认后开发待办数 = %v，期望 1", got)
	}

	code, body = env.doMap(t, "POST", "/api/rounds", devCookie, map[string]string{
		"owner_type": "whitebox_finding", "owner_id": findingID,
		"fix_type": "lib", "fix_plan": "修复崩溃", "fix_result": "已修复",
	})
	if code != 200 || body["id"] == "" {
		t.Fatalf("登记修复轮次 = %d %v，期望 200 且返回 id", code, body)
	}
	roundID := body["id"].(string)

	// 不调 /api/admin/todos/run，读取本人列表即应完成实时 diff。
	response, items = listTodo("dev", "D2")
	if response["total"] != float64(0) || len(items) != 0 {
		t.Fatalf("登记轮次后 D2 未实时消除: total=%v items=%v", response["total"], items)
	}
	if got := countTodo("dev"); got != 0 {
		t.Fatalf("登记轮次后开发待办数 = %v，期望 0", got)
	}
	response, items = listTodo("test", "T2")
	if response["total"] != float64(1) || len(items) != 1 {
		t.Fatalf("登记轮次后 T2 = total %v/items %d，期望 1/1", response["total"], len(items))
	}
	t2, ok := items[0].(map[string]any)
	if !ok || t2["object_id"] != findingID || t2["link"] != "#/issue/"+findingID+"/fix" {
		t.Fatalf("T2 条目或直达链接异常: %v", items[0])
	}
	if got := countTodo("test"); got != 1 {
		t.Fatalf("登记轮次后测试待办数 = %v，期望 1", got)
	}

	code, body = env.doMap(t, "POST", "/api/rounds/"+roundID+"/review", testCookie,
		map[string]string{"status": "修复成功", "note": "复核通过"})
	if code != 200 || body["status"] != "ok" {
		t.Fatalf("测试复核轮次 = %d %v，期望 200 ok", code, body)
	}
	response, items = listTodo("test", "T2")
	if response["total"] != float64(0) || len(items) != 0 {
		t.Fatalf("复核成功后 T2 未实时消除: total=%v items=%v", response["total"], items)
	}
	if got := countTodo("test"); got != 0 {
		t.Fatalf("复核成功后测试待办数 = %v，期望 0", got)
	}
}

// TestTodoHTTPSummaryAndRun 聚合端点与 admin 全量补算端点（此前 0% 覆盖）。
func TestTodoHTTPSummaryAndRun(t *testing.T) {
	env := newHTTPEnv(t)
	admin := env.as(t, "admin")
	// summary：带 day_start 与不带均应 200，结构含 by_type/type_names/open_total
	for _, path := range []string{"/api/todos/summary", "/api/todos/summary?day_start=1"} {
		code, body := env.doMap(t, "GET", path, admin, nil)
		if code != 200 {
			t.Fatalf("GET %s = %d %v，期望 200", path, code, body)
		}
		sm, ok := body["summary"].(map[string]any)
		if !ok {
			t.Fatalf("%s summary 结构异常: %v", path, body)
		}
		if _, ok := sm["by_type"]; !ok {
			t.Fatalf("%s 缺 by_type: %v", path, sm)
		}
		if _, ok := sm["open_total"]; !ok {
			t.Fatalf("%s 缺 open_total: %v", path, sm)
		}
		if _, ok := body["type_names"]; !ok {
			t.Fatalf("%s 缺 type_names: %v", path, body)
		}
	}
	// admin 全量补算：200 且返回各类型 [新增,本次更新,消除] 计数
	code, stats := env.doMap(t, "POST", "/api/admin/todos/run", admin, nil)
	if code != 200 {
		t.Fatalf("POST run = %d %v，期望 200", code, stats)
	}
	if _, ok := stats["D2"]; !ok {
		t.Fatalf("补算结果缺 D2 类型计数: %v", stats)
	}
	// 非 admin 不得调用（dev1 应 403）
	code, body := env.doMap(t, "POST", "/api/admin/todos/run", env.as(t, "dev1"), nil)
	if code != 403 {
		t.Fatalf("dev 调 run = %d %v，期望 403", code, body)
	}
}
