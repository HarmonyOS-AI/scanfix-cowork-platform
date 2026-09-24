// 用例三表（demo/blackbox/graybox）API：列表、详情、双角色确认、转问题/关联问题。
package api

import (
	"database/sql"
	"net/http"

	"scanfix/internal/auth"
)

// listCases 批次内用例列表：GET /api/batches/{id}/cases?tab=demo|blackbox|graybox
func (s *Server) listCases(w http.ResponseWriter, r *http.Request) {
	typ := r.URL.Query().Get("tab")
	out, err := s.st.ListCases(r.Context(), r.PathValue("id"), typ)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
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
	writeJSON(w, 200, c)
}

// caseConfirm 统一用例确认：PUT /api/cases/{type}/{id}/dev-confirm|test-confirm（role 由路径决定）。
func (s *Server) caseConfirm(role string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := auth.FromContext(r.Context())
		if role == "dev" && !id.CanConfirmAsDev() {
			writeErr(w, 403, "需要开发角色")
			return
		}
		if role == "test" && !id.CanConfirmAsTest() {
			writeErr(w, 403, "需要测试角色")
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
		}
		if err := decode(r, &in); err != nil {
			writeErr(w, 400, "请求体格式错误")
			return
		}
		ok, err := s.st.CaseConfirm(r.Context(), r.PathValue("type"), r.PathValue("id"), role, in.Result, in.Note, in.Ptype, in.Severity, in.RootCause, in.RefLinks,
			in.PtypeAnalysis, in.ImpactAnalysis, in.PriorityAnalysis, in.FixPlan, id.Username)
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

// caseToIssue 用例转问题/关联问题：POST /api/cases/{type}/{id}/to-issue（三角色均可）。
// body 带 finding_id=关联既有问题；不带=转出 case_found 新问题。
func (s *Server) caseToIssue(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	var in struct {
		FindingID string `json:"finding_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	fid, err := s.st.CaseToIssue(r.Context(), r.PathValue("type"), r.PathValue("id"), in.FindingID, id.Username)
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
