// 问题详情聚合 API + 统计漏斗 + 库进度。
package api

import (
	"context"
	"fmt"
	"net/http"

	"scanfix/internal/auth"
)

// getIssue GET /api/issues/{id}（问题详情：raw + 确认记录 + 修复链 + 验证链 + 时间线；行级 writable 下发）。
func (s *Server) getIssue(w http.ResponseWriter, r *http.Request) {
	d, err := s.st.GetIssue(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if d == nil {
		writeErr(w, 404, "问题不存在")
		return
	}
	d.Writable = markWritable(auth.FromContext(r.Context()), d.VendorID)
	writeJSON(w, 200, d)
}

// statsFunnel GET /api/stats/funnel?vendor=&type=&tag=&dev_owner=&test_owner=（四线漏斗 + 按库过程矩阵；可见集 ∩ 库筛选）。
func (s *Server) statsFunnel(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	sc, err = s.narrowScopeByVendor(r.Context(), sc, q.Get("vendor"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sc, err = s.narrowScopeByLibraryFilter(r.Context(), sc, q.Get("type"), q.Get("tag"), q.Get("dev_owner"), q.Get("test_owner"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.cachedValue(r.Context(), "funnel:"+scopeCacheKey(sc), statsCacheTTL, func(loadCtx context.Context) (any, error) {
		return s.st.StatsFunnel(loadCtx, sc)
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// libraryProgress GET /api/libraries/{id}/progress（工作台库列表行的进度概览）。
func (s *Server) libraryProgress(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.LibraryProgress(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, p)
}

// allLibraryProgress GET /api/libraries-progress（工作台一次拉全库进度；可见集过滤）。
func (s *Server) allLibraryProgress(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.cachedValue(r.Context(), "progress:"+scopeCacheKey(sc), statsCacheTTL, func(loadCtx context.Context) (any, error) {
		return s.st.AllLibraryProgress(loadCtx, sc)
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// statsMembers GET /api/stats/members?from=&to=&vendor=&type=&tag=&dev_owner=&test_owner=（按人产出统计；可见集 ∩ 库筛选；
// 供应商视角不做别名归并——人名口径=原始 git id/登录名，权限设计 §10）。
func (s *Server) statsMembers(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	sc, err := s.visibleScope(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	sc, err = s.narrowScopeByVendor(r.Context(), sc, q.Get("vendor"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sc, err = s.narrowScopeByLibraryFilter(r.Context(), sc, q.Get("type"), q.Get("tag"), q.Get("dev_owner"), q.Get("test_owner"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	from := int64(intQuery(r, "from", 0))
	to := int64(intQuery(r, "to", 0))
	mergeAlias := !id.IsVendor()
	key := fmt.Sprintf("members:%s:%d:%d:%t", scopeCacheKey(sc), from, to, mergeAlias)
	out, err := s.cachedValue(r.Context(), key, statsCacheTTL, func(loadCtx context.Context) (any, error) {
		return s.st.StatsMembers(loadCtx, from, to, sc, mergeAlias)
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}
