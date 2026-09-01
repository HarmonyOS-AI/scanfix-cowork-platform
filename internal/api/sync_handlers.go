package api

import (
	"net/http"

	"scanfix/internal/auth"
)

// ---------- 同步 ----------

// syncRun 手动触发一轮全量同步（admin；异步执行，已在跑返回 409）。
func (s *Server) syncRun(w http.ResponseWriter, r *http.Request) {
	if s.sync == nil {
		writeErr(w, 503, "同步器未启用")
		return
	}
	if !s.sync.RunAsync() {
		writeErr(w, 409, "同步正在进行中")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "sync_run", "", "", nil)
	writeJSON(w, 202, map[string]string{"status": "started"})
}

// syncStatus 同步器状态（running/last_run_at/last_error）+ 各批次同步状态由批次接口提供。
func (s *Server) syncStatus(w http.ResponseWriter, r *http.Request) {
	if s.sync == nil {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	st := s.sync.Status()
	writeJSON(w, 200, map[string]any{
		"enabled":     true,
		"running":     st.Running,
		"interval":    st.Interval,
		"last_run_at": st.LastRunAt,
		"last_error":  st.LastError,
	})
}
