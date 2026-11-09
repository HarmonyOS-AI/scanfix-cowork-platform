// 待办中心端点（todo/20261027-todo-center.md）：count=侧栏/铃铛气泡；list=待办页+铃铛下拉；
// summary=分组聚合；run=admin 手动补算。所有读端点强制本人（username 取会话，不接受参数指定他人）。
package api

import (
	"log/slog"
	"net/http"
	"sync"
	"time"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// refreshErrLogAt 重算失败日志限流（每用户每分钟至多一条，防轮询刷屏）。
var refreshErrLogAt = map[string]time.Time{}
var refreshErrMu sync.Mutex

// refreshTodos 读时重算本人待办（5 秒短缓存）；失败降级读存量表（记日志不阻断）。
func (s *Server) refreshTodos(r *http.Request, username string) {
	if err := s.st.RefreshUserTodos(r.Context(), username); err != nil {
		refreshErrMu.Lock()
		if time.Since(refreshErrLogAt[username]) > time.Minute {
			slog.Error("待办实时重算失败，降级读物化表", "username", username, "err", err.Error())
			refreshErrLogAt[username] = time.Now()
		}
		refreshErrMu.Unlock()
	}
}

// todosCount GET /api/todos/count → {count, export_ready}；导出完成数独立，不混入业务待办。
func (s *Server) todosCount(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	s.refreshTodos(r, id.Username) // 读时实时重算（只 diff 本人）
	n, err := s.st.CountOpenTodos(r.Context(), id.Username)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	ready, err := s.st.CountReadyExportTasks(r.Context(), id.Username)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]int{"count": n, "export_ready": ready})
}

// todosList GET /api/todos?status=&type=&library_id=&from=&to=&page=&page_size=
// 默认 open、回退类优先、欠账时长降序；page_size=5 即铃铛下拉数据源。
func (s *Server) todosList(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	s.refreshTodos(r, id.Username)
	q := r.URL.Query()
	items, total, err := s.st.ListTodos(r.Context(), store.TodoFilter{
		Username:  id.Username,
		Status:    q.Get("status"),
		Type:      q.Get("type"),
		LibraryID: q.Get("library_id"),
		From:      int64(intQuery(r, "from", 0)),
		To:        int64(intQuery(r, "to", 0)),
		Page:      intQuery(r, "page", 1),
		PageSize:  intQuery(r, "page_size", 50),
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total})
}

// todosSummary GET /api/todos/summary?day_start=<浏览器本地零点Unix秒> → 按类型/按库聚合 + 类型中文名
func (s *Server) todosSummary(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	s.refreshTodos(r, id.Username)
	sm, err := s.st.TodoSummary(r.Context(), id.Username, int64(intQuery(r, "day_start", 0)))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"summary": sm, "type_names": store.TodoTypeNames})
}

// todosRun POST /api/admin/todos/run（admin）：手动补算一轮。
func (s *Server) todosRun(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	stats, err := s.st.ComputeTodos(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "todo_run", "todo", "", "手动补算待办")
	writeJSON(w, 200, stats)
}
