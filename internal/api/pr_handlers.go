// 原库 PR API：人工录入（dev/admin）、状态更新（dev/admin）、原库测试结果录入（三角色）。
package api

import (
	"net/http"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// listPRs GET /api/upstream-prs?library_id=
func (s *Server) listPRs(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListPRs(r.Context(), r.URL.Query().Get("library_id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// createPR POST /api/upstream-prs（dev/admin）。
func (s *Server) createPR(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	var in store.PRInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	p, err := s.st.CreatePR(r.Context(), in, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "create", "upstream_pr", p.ID, in)
	writeJSON(w, 201, p)
}

// updatePR PUT /api/upstream-prs/{id}：状态/标题等字段 dev/admin；原库测试结果三角色均可。
func (s *Server) updatePR(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	var in store.PRInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	// 非开发角色只允许更新原库测试结果字段
	if !id.CanConfirmAsDev() &&
		(in.Status != nil || in.PRTitle != nil || in.TargetBranch != nil || in.FixGroupID != nil || in.PRURL != nil) {
		writeErr(w, 403, "PR 状态更新需要开发角色（原库测试结果录入不限角色）")
		return
	}
	p, err := s.st.UpdatePR(r.Context(), r.PathValue("id"), in, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if p == nil {
		writeErr(w, 404, "PR 不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "update", "upstream_pr", p.ID, in)
	writeJSON(w, 200, p)
}

// deletePR DELETE /api/upstream-prs/{id}（dev/admin；人工录入错误的 PR 删除）。
func (s *Server) deletePR(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	ok, err := s.st.DeletePR(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "PR 不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "delete", "upstream_pr", r.PathValue("id"), nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}
