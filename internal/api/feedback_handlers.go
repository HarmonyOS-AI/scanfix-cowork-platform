// 验收反馈与复核 API：库/验收问题反馈主题、只追加回复、平台完成复核。
// 读沿用库可见性；供应商写限本方库责任人/vendor_admin；平台 admin/我方 test 可回复与复核。
package api

import (
	"net/http"
	"strings"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// canFeedbackWrite 供应商责任人口径与 dualOwnerGrant 一致：username 或姓名精确匹配。
func canFeedbackWrite(id *auth.Identity, lib *store.Library) bool {
	if canManageAcceptance(id) {
		return true
	}
	if id == nil || lib == nil || !id.IsVendor() || lib.VendorID == "" || lib.VendorID != id.VendorID {
		return false
	}
	if id.IsVendorAdmin() {
		return true
	}
	if !id.IsDev() && !id.IsTest() {
		return false
	}
	owner := lib.DevOwner
	if id.IsTest() {
		owner = lib.TestOwner
	}
	owner = strings.TrimSpace(owner)
	return owner != "" && (owner == id.Username || (id.Name != "" && owner == strings.TrimSpace(id.Name)))
}

type feedbackThreadView struct {
	store.FeedbackThread
	CanReply  bool `json:"can_reply"`
	CanReview bool `json:"can_review"`
}

func feedbackView(t store.FeedbackThread, id *auth.Identity, lib *store.Library) feedbackThreadView {
	return feedbackThreadView{FeedbackThread: t, CanReply: canFeedbackWrite(id, lib), CanReview: canManageAcceptance(id)}
}

// feedbackReadLib 库级读守卫；跨供应商按 404 并留 authz_deny。
func (s *Server) feedbackReadLib(w http.ResponseWriter, r *http.Request, libID string) (*store.Library, bool) {
	id := auth.FromContext(r.Context())
	lib, err := s.st.GetLibrary(r.Context(), libID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return nil, false
	}
	if lib == nil {
		writeErr(w, 404, "库不存在")
		return nil, false
	}
	if !libVisible(id, lib.VendorID) {
		s.denyAudit(r, id, "read", libID, "feedback", r.PathValue("id"))
		writeErr(w, 404, "资源不存在")
		return nil, false
	}
	return lib, true
}

// feedbackWriteDeny 写拒统一 403 + 供应商跨阵营/越权留痕。
func (s *Server) feedbackWriteDeny(w http.ResponseWriter, r *http.Request, libID string) {
	id := auth.FromContext(r.Context())
	if id.IsVendor() {
		s.denyAudit(r, id, "write", libID, "feedback", r.PathValue("id"))
	}
	writeErr(w, 403, "无权提交或回复反馈")
}

// listLibraryFeedback GET /api/libraries/{id}/feedback；issue_id 可选用于验收问题关联列表。
func (s *Server) listLibraryFeedback(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.feedbackReadLib(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	rows, err := s.st.ListLibraryFeedback(r.Context(), lib.ID, strings.TrimSpace(r.URL.Query().Get("issue_id")))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]feedbackThreadView, 0, len(rows))
	for _, t := range rows {
		out = append(out, feedbackView(t, auth.FromContext(r.Context()), lib))
	}
	writeJSON(w, 200, out)
}

// createFeedback POST /api/libraries/{id}/feedback：新建主题和首条消息。
func (s *Server) createFeedback(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	lib, ok := s.feedbackReadLib(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if !canFeedbackWrite(id, lib) {
		s.feedbackWriteDeny(w, r, lib.ID)
		return
	}
	var in struct {
		Body              string `json:"body"`
		AcceptanceIssueID string `json:"acceptance_issue_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	t, err := s.st.CreateFeedbackThread(r.Context(), lib.ID, strings.TrimSpace(in.AcceptanceIssueID), in.Body, id.Username, id.Role)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if t == nil {
		writeErr(w, 404, "库不存在")
		return
	}
	s.st.AuditLib(r.Context(), id.Username, "create", "feedback_thread", t.ID, lib.ID, map[string]string{
		"body": strings.TrimSpace(in.Body), "acceptance_issue_id": t.AcceptanceIssueID, "status": t.Status,
	})
	writeJSON(w, 201, feedbackView(*t, id, lib))
}

// getAcceptanceIssueDetail GET /api/acceptance/issues/{id}：验收问题 + 所属库 + 当前操作权限。
func (s *Server) getAcceptanceIssueDetail(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	issue, err := s.st.GetAcceptanceIssue(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if issue == nil {
		writeErr(w, 404, "验收问题不存在")
		return
	}
	lib, ok := s.feedbackReadLib(w, r, issue.LibraryID)
	if !ok {
		return
	}
	writeJSON(w, 200, map[string]any{
		"issue": issue, "library": lib,
		"can_edit": canManageAcceptance(id), "can_feedback": canFeedbackWrite(id, lib), "can_review": canManageAcceptance(id),
	})
}

// listAcceptanceIssueFeedback GET /api/acceptance/issues/{id}/feedback。
func (s *Server) listAcceptanceIssueFeedback(w http.ResponseWriter, r *http.Request) {
	issue, err := s.st.GetAcceptanceIssue(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if issue == nil {
		writeErr(w, 404, "验收问题不存在")
		return
	}
	lib, ok := s.feedbackReadLib(w, r, issue.LibraryID)
	if !ok {
		return
	}
	rows, err := s.st.ListLibraryFeedback(r.Context(), lib.ID, issue.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]feedbackThreadView, 0, len(rows))
	for _, t := range rows {
		out = append(out, feedbackView(t, auth.FromContext(r.Context()), lib))
	}
	writeJSON(w, 200, out)
}

// getFeedbackThread GET /api/feedback/{id}：完整多轮消息与当前操作权限。
func (s *Server) getFeedbackThread(w http.ResponseWriter, r *http.Request) {
	libID, err := s.st.FeedbackThreadLibraryID(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if libID == "" {
		writeErr(w, 404, "反馈不存在")
		return
	}
	lib, ok := s.feedbackReadLib(w, r, libID)
	if !ok {
		return
	}
	t, err := s.st.GetFeedbackThread(r.Context(), r.PathValue("id"))
	if err != nil || t == nil {
		if err != nil {
			writeErr(w, 500, err.Error())
		} else {
			writeErr(w, 404, "反馈不存在")
		}
		return
	}
	writeJSON(w, 200, feedbackView(*t, auth.FromContext(r.Context()), lib))
}

// replyFeedback POST /api/feedback/{id}/replies：{body,need_more?}；need_more 仅平台方。
func (s *Server) replyFeedback(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	libID, err := s.st.FeedbackThreadLibraryID(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if libID == "" {
		writeErr(w, 404, "反馈不存在")
		return
	}
	lib, ok := s.feedbackReadLib(w, r, libID)
	if !ok {
		return
	}
	if !canFeedbackWrite(id, lib) {
		s.feedbackWriteDeny(w, r, libID)
		return
	}
	var in struct {
		Body     string `json:"body"`
		NeedMore bool   `json:"need_more"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if in.NeedMore && !canManageAcceptance(id) {
		s.feedbackWriteDeny(w, r, libID)
		return
	}
	t, err := s.st.ReplyFeedback(r.Context(), r.PathValue("id"), in.Body, id.Username, id.Role, canManageAcceptance(id), in.NeedMore)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if t == nil {
		writeErr(w, 404, "反馈不存在")
		return
	}
	s.st.AuditLib(r.Context(), id.Username, "reply", "feedback_thread", t.ID, libID, map[string]any{
		"body": strings.TrimSpace(in.Body), "status": t.Status, "need_more": in.NeedMore,
	})
	writeJSON(w, 200, feedbackView(*t, id, lib))
}

// reviewFeedback POST /api/feedback/{id}/review：平台方完成复核，意见必填。
func (s *Server) reviewFeedback(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	libID, err := s.st.FeedbackThreadLibraryID(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if libID == "" {
		writeErr(w, 404, "反馈不存在")
		return
	}
	lib, ok := s.feedbackReadLib(w, r, libID)
	if !ok {
		return
	}
	if !canManageAcceptance(id) {
		s.feedbackWriteDeny(w, r, libID)
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	t, err := s.st.ReviewFeedback(r.Context(), r.PathValue("id"), in.Body, id.Username, id.Role)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if t == nil {
		writeErr(w, 404, "反馈不存在")
		return
	}
	s.st.AuditLib(r.Context(), id.Username, "review", "feedback_thread", t.ID, libID, map[string]string{
		"body": strings.TrimSpace(in.Body), "status": t.Status,
	})
	writeJSON(w, 200, feedbackView(*t, id, lib))
}
