// 用例三表（demo/blackbox/graybox）API：列表、详情、双角色确认、转问题/关联问题。
package api

import (
	"database/sql"
	"net/http"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// listCases 批次内用例列表：GET /api/batches/{id}/cases?tab=demo|blackbox|graybox
func (s *Server) listCases(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	typ := r.URL.Query().Get("tab")
	out, err := s.st.ListCases(r.Context(), r.PathValue("id"), typ)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 同批次所有行同库：解析一次归属算 writable（G4 行级下发）
	if len(out) > 0 {
		if libID, err := s.st.BatchLibraryID(r.Context(), r.PathValue("id")); err == nil && libID != "" {
			if vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID); err == nil {
				for i := range out {
					out[i].Writable = markWritable(id, vendorID)
				}
			}
		}
	}
	writeJSON(w, 200, out)
}

// listReviewLedger 复核台账：GET /api/batches/{id}/review-ledger
func (s *Server) listReviewLedger(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListReviewLedger(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// listReports 批次报告清单：GET /api/batches/{id}/reports（不含正文）
func (s *Server) listReports(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListReports(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// getReport 单份报告正文：GET /api/batches/{id}/reports/{kind}
func (s *Server) getReport(w http.ResponseWriter, r *http.Request) {
	meta, content, err := s.st.GetReport(r.Context(), r.PathValue("id"), r.PathValue("kind"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if meta == nil {
		writeErr(w, 404, "报告不存在")
		return
	}
	writeJSON(w, 200, map[string]any{"kind": meta.Kind, "title": meta.Title, "content": content})
}

// getCase 用例详情：GET /api/cases/{type}/{id}
func (s *Server) getCase(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetCase(r.Context(), r.PathValue("type"), r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if c == nil {
		writeErr(w, 404, "用例不存在")
		return
	}
	if libID, err := s.st.BatchLibraryID(r.Context(), c.BatchID); err == nil && libID != "" {
		if vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID); err == nil {
			c.Writable = markWritable(auth.FromContext(r.Context()), vendorID)
		}
	}
	writeJSON(w, 200, c)
}

// caseConfirm 统一用例确认：PUT /api/cases/{type}/{id}/dev-confirm|test-confirm（role 由路径决定）。
func (s *Server) caseConfirm(role string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := auth.FromContext(r.Context())
		ok, err := s.roleGate(r.Context(), r, id, skCase, role)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !ok {
			if role == "dev" {
				writeErr(w, 403, "需要开发角色")
			} else {
				writeErr(w, 403, "需要测试角色")
			}
			return
		}
		if !s.libWriteGate(w, r, skCase) {
			return
		}
		var in struct {
			Result    string `json:"result"`
			Note      string `json:"note"`
			Ptype     string `json:"ptype"`      // dev：问题类型（对齐白盒问题确认）
			Severity  string `json:"severity"`   // dev：问题等级
			RootCause string `json:"root_cause"` // dev：根因分析
			RefLinks  string `json:"ref_links"`  // dev：相关资料
			// dev：分析字段（2026-09-23 新增，对齐白盒问题确认）
			PtypeAnalysis    string `json:"ptype_analysis"`
			ImpactAnalysis   string `json:"impact_analysis"`
			PriorityAnalysis string `json:"priority_analysis"`
			FixPlan          string `json:"fix_plan"`
			ConfirmType      string `json:"confirm_type"` // dev：确认类型 库问题/用例问题/非问题（M11，撤销时清空）
		}
		if err := decode(r, &in); err != nil {
			writeErr(w, 400, "请求体格式错误")
			return
		}
		ok, err = s.st.CaseConfirm(r.Context(), r.PathValue("type"), r.PathValue("id"), role, in.Result, in.Note, in.Ptype, in.Severity, in.RootCause, in.RefLinks,
			in.PtypeAnalysis, in.ImpactAnalysis, in.PriorityAnalysis, in.FixPlan, in.ConfirmType, id.Username)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if !ok {
			writeErr(w, 404, "用例不存在")
			return
		}
		s.st.Audit(r.Context(), id.Username, role+"_confirm", "case_"+r.PathValue("type"), r.PathValue("id"), in)
		writeJSON(w, 200, map[string]string{"status": "ok"})
	}
}

// caseToIssue 用例转问题/关联问题：POST /api/cases/{type}/{id}/to-issue（三角色均可，viewer 拒绝；G3 库写门）。
// body 带 finding_id=关联既有问题（写 role=related link）；不带=转出 case_found 新问题（P-NNN 编号 + role=source link）。
// M9：转出路径可带问题字段当场编辑（title/description/verdict/类型/等级/根因/资料/4 分析字段/confirm_type）。
// 权限口径：verdict 与 dev_* 问题字段仅 CanConfirmAsDev 生效——非 dev 操作判定强制「待确认」、dev 字段不预填
//（与确认接口的 CanConfirmAsDev/CanConfirmAsTest 分权风格一致，详见 store.CaseToIssue 注释）。
func (s *Server) caseToIssue(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id.IsViewer() {
		writeErr(w, 403, "只读角色不能执行写操作")
		return
	}
	if !s.libWriteGate(w, r, skCase) {
		return
	}
	var in store.CaseToIssueInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	// 关联既有问题：目标问题必须与用例同库（多对象同库规则；store 已校验同批次，此处显式挡跨库）
	if in.FindingID != "" {
		if !s.sameLibraryOrDeny(w, r, id, skCase, skFinding, in.FindingID) {
			return
		}
	}
	// 双责任人豁免：命中时 verdict 与 dev_* 字段按开发口径生效
	canDev, err := s.roleGate(r.Context(), r, id, skCase, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	fid, err := s.st.CaseToIssue(r.Context(), r.PathValue("type"), r.PathValue("id"), in, canDev, id.Username)
	if err == sql.ErrNoRows {
		writeErr(w, 404, "用例不存在")
		return
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "to_issue", "case_"+r.PathValue("type"), r.PathValue("id"), in)
	writeJSON(w, 200, map[string]string{"finding_id": fid})
}

// unlinkCaseIssue 解除用例与问题的关联：DELETE /api/cases/{type}/{id}/links/{findingId}（三角色均可，viewer 拒绝）。
// 响应 {remaining, case_found}：remaining=该问题剩余关联数；为零且 case_found 时前端提示可删除该问题。
func (s *Server) unlinkCaseIssue(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id.IsViewer() {
		writeErr(w, 403, "只读角色不能执行写操作")
		return
	}
	if !s.libWriteGate(w, r, skCase) {
		return
	}
	// 多对象同库规则：case + finding 必须同库（finding 侧走不过滤软删的变体：已下架问题的关联仍须可解除）
	if !s.sameLibraryOrDenyAnyFinding(w, r, id, skCase, r.PathValue("findingId")) {
		return
	}
	remaining, caseFound, err := s.st.UnlinkCaseIssue(r.Context(), r.PathValue("type"), r.PathValue("id"), r.PathValue("findingId"))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "unlink_issue", "case_"+r.PathValue("type"), r.PathValue("id"),
		map[string]string{"finding_id": r.PathValue("findingId")})
	writeJSON(w, 200, map[string]any{"remaining": remaining, "case_found": caseFound})
}

// deleteFinding 删除转出问题：DELETE /api/findings/{id}（三角色均可，viewer 拒绝；仅 case_found 可删，须已解除全部用例关联）。
func (s *Server) deleteFinding(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id.IsViewer() {
		writeErr(w, 403, "只读角色不能执行写操作")
		return
	}
	if !s.libWriteGate(w, r, skFinding) {
		return
	}
	ok, err := s.st.DeleteCaseFoundIssue(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "问题不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "delete_finding", "whitebox_finding", r.PathValue("id"), nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}
