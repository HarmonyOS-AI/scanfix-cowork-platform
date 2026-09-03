// 问题族 API：列表/建族/删族/挂族/摘族（写操作 dev/admin）。
package api

import (
	"net/http"

	"scanfix/internal/auth"
)

// listFamilies GET /api/libraries/{id}/families
func (s *Server) listFamilies(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListFamilies(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// createFamily POST /api/libraries/{id}/families（dev/admin）。
func (s *Server) createFamily(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	var in struct {
		Title string `json:"title"`
		Note  string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	fam, err := s.st.CreateFamily(r.Context(), r.PathValue("id"), in.Title, in.Note, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "create", "issue_family", fam.ID, in)
	writeJSON(w, 201, fam)
}

// deleteFamily DELETE /api/families/{id}（dev/admin；族内问题自动摘除）。
func (s *Server) deleteFamily(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	ok, err := s.st.DeleteFamily(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "问题族不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "delete", "issue_family", r.PathValue("id"), nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// attachFinding PUT /api/families/{id}/findings（dev/admin；body {finding_id}）。
func (s *Server) attachFinding(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	var in struct {
		FindingID string `json:"finding_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if in.FindingID == "" {
		writeErr(w, 400, "finding_id 不能为空")
		return
	}
	if err := s.st.AttachFinding(r.Context(), r.PathValue("id"), in.FindingID); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "attach", "issue_family", r.PathValue("id"), in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// detachFinding DELETE /api/families/{id}/findings/{findingId}（dev/admin）。
func (s *Server) detachFinding(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if err := s.st.DetachFinding(r.Context(), r.PathValue("findingId")); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "detach", "issue_family", r.PathValue("id"),
		map[string]string{"finding_id": r.PathValue("findingId")})
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// metaFilters GET /api/meta/filters：前端筛选器的候选值（枚举 + 数据内实际存在的版本/库）。
func (s *Server) metaFilters(w http.ResponseWriter, r *http.Request) {
	st, err := s.st.MetaFilters(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

// updateFamily PUT /api/families/{id}（dev/admin；改族标题/备注）。
func (s *Server) updateFamily(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	var in struct {
		Title string `json:"title"`
		Note  string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	ok, err := s.st.UpdateFamily(r.Context(), r.PathValue("id"), in.Title, in.Note)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "问题族不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "update", "issue_family", r.PathValue("id"), in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}
