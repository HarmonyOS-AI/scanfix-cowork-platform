// 问题详情聚合 API + 统计漏斗 + 库进度。
package api

import (
	"net/http"
)

// getIssue GET /api/issues/{id}（问题详情：raw + 确认记录 + 修复链 + 验证链 + 时间线）。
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
	writeJSON(w, 200, d)
}

// statsFunnel GET /api/stats/funnel（三线漏斗 + 按库过程矩阵）。
func (s *Server) statsFunnel(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.StatsFunnel(r.Context())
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

// allLibraryProgress GET /api/libraries-progress（工作台一次拉全库进度）。
func (s *Server) allLibraryProgress(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.AllLibraryProgress(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// statsMembers GET /api/stats/members?from=&to=（按人产出统计）。
func (s *Server) statsMembers(w http.ResponseWriter, r *http.Request) {
	from := int64(intQuery(r, "from", 0))
	to := int64(intQuery(r, "to", 0))
	out, err := s.st.StatsMembers(r.Context(), from, to)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}
