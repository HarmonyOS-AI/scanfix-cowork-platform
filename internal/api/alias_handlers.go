// 人员别名映射 API（admin 写，登录即可读；方案见 todo/20260909.md）。
package api

import (
	"net/http"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// listUserAliases GET /api/user-aliases（登录即可；前端展示名解析用）。
func (s *Server) listUserAliases(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListUserAliases(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// createUserAlias POST /api/user-aliases（admin）。
func (s *Server) createUserAlias(w http.ResponseWriter, r *http.Request) {
	var in store.UserAlias
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	id, err := s.st.CreateUserAlias(r.Context(), in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "create_alias", "user_alias", id, in)
	writeJSON(w, 200, map[string]string{"id": id})
}

// updateUserAlias PUT /api/user-aliases/{id}（admin；空串=清空该列）。
func (s *Server) updateUserAlias(w http.ResponseWriter, r *http.Request) {
	var in store.UserAlias
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	in.ID = r.PathValue("id")
	ok, err := s.st.UpdateUserAlias(r.Context(), in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "映射不存在")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "update_alias", "user_alias", in.ID, in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// deleteUserAlias DELETE /api/user-aliases/{id}（admin，软删）。
func (s *Server) deleteUserAlias(w http.ResponseWriter, r *http.Request) {
	ok, err := s.st.DeleteUserAlias(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "映射不存在")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "delete_alias", "user_alias", r.PathValue("id"), nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// getProblemTypes GET /api/meta/problem-types（登录即可；确认面板/筛选用）。
func (s *Server) getProblemTypes(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.GetProblemTypes(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// putProblemTypes PUT /api/admin/problem-types（admin；body {types:[...]}，去空去重保序）。
func (s *Server) putProblemTypes(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Types []string `json:"types"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if err := s.st.SetProblemTypes(r.Context(), in.Types); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "set_problem_types", "app_settings", "dev_problem_types", in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// postProblemType POST /api/meta/problem-types（dev/admin；body {type}，确认面板快捷新增单个类型，追加去重）。
func (s *Server) postProblemType(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	var in struct {
		Type string `json:"type"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	types, added, err := s.st.AppendProblemType(r.Context(), in.Type)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if added {
		s.st.Audit(r.Context(), id.Username, "add_problem_type", "app_settings", "dev_problem_types", in)
	}
	writeJSON(w, 200, map[string]any{"types": types, "added": added})
}
