// 人员别名映射 API（权限设计 §10 归属口径：登录可读按归属过滤——我方读全表、供应商读「我方 ∪ 本方」；
// admin 全表写；vendor_admin 本方人员 CRUD）。
package api

import (
	"net/http"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// listUserAliases GET /api/user-aliases（登录即可；前端展示名解析用；按归属过滤）。
func (s *Server) listUserAliases(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	scopeVendor := ""
	if id.IsVendor() {
		scopeVendor = id.VendorID // 供应商：我方人员 ∪ 本方人员（别家不可见）
	}
	out, err := s.st.ListUserAliasesScoped(r.Context(), scopeVendor)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// aliasWriteScope 别名写权限：admin 全表（返回 ""）；vendor_admin 仅本方人员（返回自己 VendorID）；其余 nil=拒绝。
func aliasWriteScope(id *auth.Identity) *string {
	if id.IsAdmin() {
		s := ""
		return &s
	}
	if id.IsVendorAdmin() {
		return &id.VendorID
	}
	return nil
}

// createUserAlias POST /api/user-aliases（admin 建任意归属；vendor_admin 强制本方人员；
// dev/test 自助：仅能建 platform_username=自己用户名的映射，归属强制本阵营——2026-10-20 用户定）。
func (s *Server) createUserAlias(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	scope := aliasWriteScope(id)
	var in store.UserAlias
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if scope == nil {
		// 自助通道：dev/test 填自己的映射（不能填别人的）
		if !id.IsDev() && !id.IsTest() {
			writeErr(w, 403, "需要管理员或供应商管理员权限")
			return
		}
		if in.PlatformUsername != id.Username {
			writeErr(w, 403, "只能填写本人的映射（平台用户名须为本人用户名）")
			return
		}
		in.Org, in.VendorID = ownOrg(id)
	} else if *scope != "" {
		in.Org, in.VendorID = "vendor", *scope // vendor_admin 强制本方
	}
	aid, err := s.st.CreateUserAlias(r.Context(), in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "create_alias", "user_alias", aid, in)
	writeJSON(w, 200, map[string]string{"id": aid})
}

// ownOrg 身份的归属（org, vendorID）：我方人员=ours/空；供应商人员=vendor/自己公司。
func ownOrg(id *auth.Identity) (string, string) {
	if id.IsVendor() {
		return "vendor", id.VendorID
	}
	return "ours", ""
}

// updateUserAlias PUT /api/user-aliases/{id}（admin 任意行；vendor_admin 仅本方行；
// dev/test 仅 platform_username=自己的行；空串=清空该列）。
func (s *Server) updateUserAlias(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	scope := aliasWriteScope(id)
	var in store.UserAlias
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	in.ID = r.PathValue("id")
	if scope == nil {
		// 自助通道：dev/test 只能改自己的行（行用户名=本人 且 归属本阵营；用户名不可改）
		if !id.IsDev() && !id.IsTest() {
			writeErr(w, 403, "需要管理员或供应商管理员权限")
			return
		}
		cur, err := s.st.GetUserAlias(r.Context(), in.ID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		org, vid := ownOrg(id)
		if cur == nil || cur.PlatformUsername != id.Username || cur.Org != org || cur.VendorID != vid {
			writeErr(w, 404, "映射不存在")
			return
		}
		if in.PlatformUsername != id.Username {
			writeErr(w, 403, "平台用户名不可更改（须为本人用户名）")
			return
		}
		in.Org, in.VendorID = org, vid
	} else if *scope != "" {
		cur, err := s.st.GetUserAlias(r.Context(), in.ID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if cur == nil || cur.VendorID != *scope {
			writeErr(w, 404, "映射不存在")
			return
		}
		in.Org, in.VendorID = "vendor", *scope // 不可改归属
	}
	ok, err := s.st.UpdateUserAlias(r.Context(), in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "映射不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "update_alias", "user_alias", in.ID, in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// deleteUserAlias DELETE /api/user-aliases/{id}（admin 任意行；vendor_admin 仅本方行；软删）。
func (s *Server) deleteUserAlias(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	scope := aliasWriteScope(id)
	if scope == nil {
		writeErr(w, 403, "需要管理员或供应商管理员权限")
		return
	}
	if *scope != "" {
		cur, err := s.st.GetUserAlias(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if cur == nil || cur.VendorID != *scope {
			writeErr(w, 404, "映射不存在")
			return
		}
	}
	ok, err := s.st.DeleteUserAlias(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "映射不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "delete_alias", "user_alias", r.PathValue("id"), nil)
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
