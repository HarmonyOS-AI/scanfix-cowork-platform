// 项目验收：GET /api/acceptance 列表聚合、GET /api/acceptance/export 导出、
// 库验收状态与验收问题 CRUD。编辑门：admin 或我方 test（不走 CanWriteLibrary 库写门）；
// 读门全员放行（拍板 #19：供应商 dev/test 只读放开，原拍板 #4 整页 403 废弃），vendor 阵营经 LibScope 只见本方库。
package api

import (
	"context"
	"net/http"
	"strings"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// canManageAcceptance 验收编辑门（2026-11-04 拍板）：admin 或我方 test；供应商全阵营、dev/viewer 不可写。
// 注意不复用 canTest 语义（CanConfirmAsTest 含 vendor_admin）。
func canManageAcceptance(id *auth.Identity) bool {
	return id != nil && (id.IsAdmin() || (id.IsTest() && !id.IsVendor()))
}

// accWriteDeny 验收写门拒绝：403；供应商跨阵营记 authz_deny（对齐 libWriteGate 模式）。
func (s *Server) accWriteDeny(w http.ResponseWriter, r *http.Request, id *auth.Identity, libID string) {
	if id.IsVendor() {
		s.denyAudit(r, id, "write", libID, "acceptance", r.PathValue("id"))
	}
	writeErr(w, 403, "无权操作项目验收")
}

// listAcceptance GET /api/acceptance：可见库聚合（库信息+验收状态+问题+批次摘要），不分页。
// 读门全员放行（拍板 #19：供应商 dev/test 也可查看，本方库口径由 visibleScope 过滤）；写门走 canManageAcceptance。
func (s *Server) listAcceptance(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 与 /stats、漏斗同源 5s 短缓存 + single-flight：前端轮询/多人并发打开不再每次重算全库批次聚合；
	// 业务写后中间件统一失效（s.invalidateResponseCache），口径与统计接口一致。
	out, err := s.cachedValue(r.Context(), "acceptance:"+scopeCacheKey(sc), statsCacheTTL, func(loadCtx context.Context) (any, error) {
		return s.st.ListAcceptance(loadCtx, sc)
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// exportAcceptance GET /api/acceptance/export：Excel 导出（筛选参数同前端筛选条；可见集过滤；导出属于查看，供应商 dev/test 同样可用）。
func (s *Server) exportAcceptance(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	// 非法 status 参数 400（handler 预校验，避免进 store 变 500；token 口径同前端多选逗号拼接）
	for _, s := range strings.Split(q.Get("status"), ",") {
		if s = strings.TrimSpace(s); s != "" && !store.ValidAccStatus(s) {
			writeErr(w, 400, "status 非法，应为 未验收|通过|不通过")
			return
		}
	}
	rows, err := s.st.ExportAcceptanceRows(r.Context(), store.AccExportFilter{
		Type:     q.Get("type"),
		Tags:     q.Get("tags"),
		DevOwner: q.Get("dev_owner"),
		AccBy:    q.Get("acc_by"),
		Status:   q.Get("status"),
		Closed:   q.Get("closed"),
		Verdict:  q.Get("verdict"),
		Q:        q.Get("q"),
	}, sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.writeXLSX(w, "项目验收", "acceptance", store.AccExportHeaders, rows)
}

// assignAcceptance POST /api/acceptance/assign：批量指派测试验收人（仅 admin；参考工作台 assign-owners）。
// body {library_ids, assignee}；assignee 空串=清除指派；未验收库预指派（建未验收行）。
func (s *Server) assignAcceptance(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.IsAdmin() {
		writeErr(w, 403, "测试验收人仅平台方管理员可指派")
		return
	}
	var in struct {
		LibraryIDs []string `json:"library_ids"`
		Assignee   string   `json:"assignee"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if len(in.LibraryIDs) == 0 {
		writeErr(w, 400, "library_ids 不能为空")
		return
	}
	n, err := s.st.BulkAssignAcceptance(r.Context(), in.LibraryIDs, strings.TrimSpace(in.Assignee), id.Username)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "assign_acc", "library", "", in)
	writeJSON(w, 200, map[string]int{"assigned": n})
}

// setAcceptance PUT /api/libraries/{id}/acceptance：更新库验收状态 {status}。
func (s *Server) setAcceptance(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !canManageAcceptance(id) {
		s.accWriteDeny(w, r, id, r.PathValue("id"))
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	a, err := s.st.SetAcceptance(r.Context(), r.PathValue("id"), in.Status, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if a == nil {
		writeErr(w, 404, "库不存在")
		return
	}
	s.st.AuditLib(r.Context(), id.Username, "update", "acceptance", a.ID, a.LibraryID,
		map[string]string{"status": a.Status})
	writeJSON(w, 200, a)
}

// createAcceptanceIssue POST /api/libraries/{id}/acceptance/issues：新建验收问题（描述、类型及用例关联字段）。
func (s *Server) createAcceptanceIssue(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !canManageAcceptance(id) {
		s.accWriteDeny(w, r, id, r.PathValue("id"))
		return
	}
	var in struct {
		Description string `json:"description"`
		IssueType   string `json:"issue_type"`
		Branch      string `json:"branch"`
		Demo        string `json:"demo"`
		CaseNo      string `json:"case_no"`
		Verdict     string `json:"verdict"`
		VerdictNote string `json:"verdict_note"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	issue, err := s.st.CreateAcceptanceIssue(r.Context(), r.PathValue("id"), store.AccIssueInput{
		Description: in.Description,
		IssueType:   in.IssueType,
		Branch:      in.Branch,
		Demo:        in.Demo,
		CaseNo:      in.CaseNo,
		Verdict:     in.Verdict,
		VerdictNote: in.VerdictNote,
	}, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if issue == nil {
		writeErr(w, 404, "库不存在")
		return
	}
	s.st.AuditLib(r.Context(), id.Username, "create", "acceptance_issue", issue.ID, issue.LibraryID, map[string]string{
		"description": issue.Description, "issue_type": issue.IssueType,
		"branch": issue.Branch, "demo": issue.Demo, "case_no": issue.CaseNo,
		"verdict": issue.Verdict, "verdict_note": issue.VerdictNote,
	})
	writeJSON(w, 201, issue)
}

// updateAcceptanceIssue PUT /api/acceptance/issues/{id}：可选更新描述、类型、用例关联字段与闭环状态。
func (s *Server) updateAcceptanceIssue(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !canManageAcceptance(id) {
		s.accWriteDeny(w, r, id, s.issueLibAuditID(r, r.PathValue("id")))
		return
	}
	var in struct {
		Description *string `json:"description"`
		IssueType   *string `json:"issue_type"`
		Branch      *string `json:"branch"`
		Demo        *string `json:"demo"`
		CaseNo      *string `json:"case_no"`
		Verdict     *string `json:"verdict"`
		VerdictNote *string `json:"verdict_note"`
		Closed      *bool   `json:"closed"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	issue, err := s.st.UpdateAcceptanceIssue(r.Context(), r.PathValue("id"), store.AccIssueUpdate{
		Description: in.Description,
		IssueType:   in.IssueType,
		Branch:      in.Branch,
		Demo:        in.Demo,
		CaseNo:      in.CaseNo,
		Verdict:     in.Verdict,
		VerdictNote: in.VerdictNote,
		Closed:      in.Closed,
	}, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if issue == nil {
		writeErr(w, 404, "验收问题不存在")
		return
	}
	s.st.AuditLib(r.Context(), id.Username, "update", "acceptance_issue", issue.ID, issue.LibraryID, in)
	writeJSON(w, 200, issue)
}

// deleteAcceptanceIssue DELETE /api/acceptance/issues/{id}：软删。
func (s *Server) deleteAcceptanceIssue(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !canManageAcceptance(id) {
		s.accWriteDeny(w, r, id, s.issueLibAuditID(r, r.PathValue("id")))
		return
	}
	libID, err := s.st.IssueLibraryID(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	ok, err := s.st.DeleteAcceptanceIssue(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "验收问题不存在")
		return
	}
	s.st.AuditLib(r.Context(), id.Username, "delete", "acceptance_issue", r.PathValue("id"), libID, nil)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// issueLibAuditID 写门拒绝时的库归属（拿不到=对象不存在，审计 library_id 留空）。
func (s *Server) issueLibAuditID(r *http.Request, issueID string) string {
	libID, err := s.st.IssueLibraryID(r.Context(), issueID)
	if err != nil {
		return ""
	}
	return libID
}
