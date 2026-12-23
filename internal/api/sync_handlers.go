package api

import (
	"log/slog"
	"net/http"
	"strings"

	"scanfix/internal/auth"
	"scanfix/internal/store"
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
// 供应商收口（权限 G4）：只给 enabled/running，不给 last_error/interval 等平台运维详情。
func (s *Server) syncStatus(w http.ResponseWriter, r *http.Request) {
	if s.sync == nil {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	st := s.sync.Status()
	if auth.FromContext(r.Context()).IsVendor() {
		writeJSON(w, 200, map[string]any{"enabled": true, "running": st.Running})
		return
	}
	writeJSON(w, 200, map[string]any{
		"enabled":       true,
		"running":       st.Running,
		"interval":      st.Interval,
		"last_run_at":   st.LastRunAt,
		"last_error":    st.LastError,
		"library_batch": s.sync.LibraryBatchStatus(),
	})
}

// reaggregate 手动重聚修复组（admin）：把「待确认且无关联无确认」的朴素组按聚合规则重新归组。
// 返回每库的 解散组数/新组数/移动 commit 数。
func (s *Server) reaggregate(w http.ResponseWriter, r *http.Request) {
	if s.agg == nil {
		writeErr(w, 503, "聚合器未启用")
		return
	}
	libs, err := s.st.ListLibraries(r.Context(), store.LibScope{})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	type res struct {
		Library   string `json:"library"`
		Dissolved int    `json:"dissolved"`
		Created   int    `json:"created"`
		Moved     int    `json:"moved"`
	}
	out := []res{}
	for _, lib := range libs {
		d, c, m, err := s.agg.Reaggregate(r.Context(), lib.ID)
		if err != nil {
			writeErr(w, 500, lib.Name+": "+err.Error())
			return
		}
		if d > 0 || m > 0 {
			out = append(out, res{Library: lib.Name, Dissolved: d, Created: c, Moved: m})
		}
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "reaggregate", "", "", out)
	writeJSON(w, 200, out)
}

// resetBaseline POST /api/batches/{id}/reset-baseline（admin）：
// force push / 分支重建导致基线不在历史中后，清空基线与 head，下次同步重新定位产物基线。
func (s *Server) resetBaseline(w http.ResponseWriter, r *http.Request) {
	ok, err := s.st.ResetBatchBaseline(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "批次不存在")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "reset_baseline", "scan_batch", r.PathValue("id"), nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// syncLibrary POST /api/libraries/{id}/sync（admin）：异步单库同步（mirror 拉取 + 逐批次解析，不等全量）。
func (s *Server) syncLibrary(w http.ResponseWriter, r *http.Request) {
	if s.sync == nil {
		writeErr(w, 503, "同步器未启用")
		return
	}
	lib, err := s.st.GetLibrary(r.Context(), r.PathValue("id"))
	if err != nil || lib == nil {
		writeErr(w, 404, "库不存在")
		return
	}
	if !s.sync.RunLibraryAsync(*lib) {
		writeErr(w, 409, "全量或其他单库/批量同步正在进行中")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "sync_library", "library", lib.ID, nil)
	writeJSON(w, 202, map[string]string{"status": "started"})
}

// syncLibraries POST /api/libraries/sync（admin）：多选库批量同步，单任务内逐库串行。
// 与全量、单库和其他批量任务互斥；单库失败不中断后续，进度经 /api/sync/status 查询。
func (s *Server) syncLibraries(w http.ResponseWriter, r *http.Request) {
	if s.sync == nil {
		writeErr(w, 503, "同步器未启用")
		return
	}
	var in struct {
		LibraryIDs []string `json:"library_ids"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求 JSON 无效")
		return
	}
	ids := make([]string, 0, len(in.LibraryIDs))
	seen := map[string]bool{}
	for _, id := range in.LibraryIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		writeErr(w, 400, "请选择要同步的库")
		return
	}
	libs := make([]store.Library, 0, len(ids))
	for _, id := range ids {
		lib, err := s.st.GetLibrary(r.Context(), id)
		if err != nil || lib == nil {
			writeErr(w, 404, "库不存在: "+id)
			return
		}
		libs = append(libs, *lib)
	}
	if !s.sync.RunLibrariesAsync(libs) {
		writeErr(w, 409, "全量或其他单库/批量同步正在进行中")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "sync_libraries", "library", "", map[string]any{"library_ids": ids})
	writeJSON(w, 202, map[string]any{"status": "started", "total": len(libs)})
}

// aiMergeGroups POST /api/admin/ai-merge-groups（admin）：异步跑一轮 AI 同修复并组（PR 组语义合并）。
// 与定时同步末尾的自动并组同逻辑，这里提供人工触发入口（重排验证/紧急收敛）。
// 手动/自动共用 mergeMu 全局互斥：撞锁直接返回 409，不排队（重跑无副作用，等下轮即可）。
func (s *Server) aiMergeGroups(w http.ResponseWriter, r *http.Request) {
	if s.pc == nil {
		writeErr(w, 503, "预审器未启用")
		return
	}
	by := auth.FromContext(r.Context()).Username
	if !s.pc.TryAIMergeGroups(by, func(n int, err error) {
		if err != nil {
			slog.Error("手动 AI 并组失败", "err", err.Error())
			return
		}
		slog.Info("手动 AI 并组完成", "by", by, "merged", n)
	}) {
		writeErr(w, 409, "已有并组任务进行中")
		return
	}
	writeJSON(w, 202, map[string]string{"status": "started"})
}

// precheckRetryFailed POST /api/admin/precheck-retry-failed（admin）：
// 批量重试全部「预审失败或从未预审」的非空修复组（全局串行队列逐个执行）。
func (s *Server) precheckRetryFailed(w http.ResponseWriter, r *http.Request) {
	if s.pc == nil {
		writeErr(w, 503, "预审器未启用")
		return
	}
	groups, err := s.st.ListPrecheckRetryable(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	n := 0
	for _, g := range groups {
		lib, err := s.st.GetLibrary(r.Context(), g.LibraryID)
		if err != nil || lib == nil || (len(g.Commits) == 0 && g.Source != "pr") {
			continue
		}
		batchID := ""
		if len(g.Commits) > 0 {
			batchID = g.Commits[0].BatchID
		}
		s.pc.EnqueueNow(*lib, batchID, g.ID)
		n++
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "precheck_retry_all", "fix_group", "",
		map[string]int{"count": n})
	writeJSON(w, 202, map[string]any{"status": "started", "count": n})
}
