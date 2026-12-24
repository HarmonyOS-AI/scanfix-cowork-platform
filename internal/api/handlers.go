package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// ---------- Library ----------

func (s *Server) listLibraries(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.st.ListLibraries(r.Context(), sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) createLibrary(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	var in store.LibraryInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	l, err := s.st.CreateLibrary(r.Context(), in, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "create", "library", l.ID, in)
	writeJSON(w, 201, l)
}

func (s *Server) getLibrary(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	l, err := s.st.GetLibrary(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if l == nil {
		writeErr(w, 404, "库不存在")
		return
	}
	writeJSON(w, 200, l)
}

func (s *Server) updateLibrary(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	var in store.LibraryInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	l, err := s.st.UpdateLibrary(r.Context(), id, in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if l == nil {
		writeErr(w, 404, "库不存在")
		return
	}
	who := auth.FromContext(r.Context()).Username
	s.st.Audit(r.Context(), who, "update", "library", id, in)
	writeJSON(w, 200, l)
}

func (s *Server) deleteLibrary(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	l, err := s.st.GetLibrary(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if l == nil {
		writeErr(w, 404, "库不存在")
		return
	}
	del, err := s.st.DeleteLibrary(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !del {
		writeErr(w, 404, "库不存在")
		return
	}
	// 同步删除 mirror 物理目录（含凭证的 remote URL 不落盘残留）；
	// 同仓多子库（多包仓拆分）共享 mirror，还有其他存活子库则不删。
	if s.sync != nil {
		if n, err := s.st.CountLibrariesByRepo(r.Context(), l.PrivateRepoURL); err == nil && n > 0 {
			// 仍有同仓子库在用，保留 mirror
		} else if err := s.sync.PurgeMirror(l.MirrorName()); err != nil {
			writeErr(w, 500, "库已删除，但清理 mirror 目录失败: "+err.Error())
			return
		}
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "delete", "library", id, nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// assignOwners POST /api/libraries/assign-owners（G3 降权：admin 全库可派；vendor_admin 仅本方库可派）。
// body library_ids 逐个过库写门（body 携带型在 handler 内显式校验，权限设计 §8）。
func (s *Server) assignOwners(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.IsAdmin() && !id.IsVendorAdmin() {
		writeErr(w, 403, "需要管理员或供应商管理员权限")
		return
	}
	var in struct {
		LibraryIDs []string `json:"library_ids"`
		DevOwner   string   `json:"dev_owner"`
		TestOwner  string   `json:"test_owner"`
		Reviewer   string   `json:"reviewer"` // 评审人（仅 admin 可派；评审是平台方动作）
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if in.Reviewer != "" && !id.IsAdmin() {
		writeErr(w, 403, "评审人仅平台方管理员可指派")
		return
	}
	if len(in.LibraryIDs) == 0 {
		writeErr(w, 400, "library_ids 不能为空")
		return
	}
	if in.DevOwner == "" && in.TestOwner == "" && in.Reviewer == "" {
		writeErr(w, 400, "至少填一个负责人/评审人")
		return
	}
	// vendor_admin 每个目标库都必须是本方库（任一不符 403 + authz_deny）
	if !id.IsAdmin() {
		for _, libID := range in.LibraryIDs {
			vendorID, found, err := s.st.LibraryVendorID(r.Context(), libID)
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			if !found || !id.CanWriteLibrary(vendorID) {
				s.denyAudit(r, id, "write", libID, "library", libID)
				writeErr(w, 403, "无权操作该库的数据")
				return
			}
		}
	}
	n, err := s.st.BulkAssignOwners(r.Context(), in.LibraryIDs, in.DevOwner, in.TestOwner, in.Reviewer)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "assign_owners", "library", "", in)
	writeJSON(w, 200, map[string]int{"assigned": n})
}

// assignVendor PUT /api/libraries/assign-vendor（admin，G2）：勾选库批量分配/收回/改派。
// body {library_ids[], vendor_id}；vendor_id 空=收回为我方直管。
func (s *Server) assignVendor(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	var in struct {
		LibraryIDs []string `json:"library_ids"`
		VendorID   string   `json:"vendor_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if len(in.LibraryIDs) == 0 {
		writeErr(w, 400, "library_ids 不能为空")
		return
	}
	if in.VendorID != "" {
		v, err := s.st.GetVendor(r.Context(), in.VendorID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if v == nil {
			writeErr(w, 400, "供应商公司不存在")
			return
		}
	}
	n, err := s.st.AssignLibrariesVendor(r.Context(), in.LibraryIDs, in.VendorID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "assign_vendor", "library", "", in)
	writeJSON(w, 200, map[string]int{"assigned": n})
}

// ---------- ScanBatch ----------

func (s *Server) listBatches(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListBatches(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// listAllBatches GET /api/batches（跨库批次一次返回带库名/类型，替代前端按库扇出请求）。
func (s *Server) listAllBatches(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.st.ListAllBatches(r.Context(), sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) createBatch(w http.ResponseWriter, r *http.Request) {
	who := auth.FromContext(r.Context())
	var in store.BatchInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	b, err := s.st.CreateBatch(r.Context(), r.PathValue("id"), in, who.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 登记后立即触发首次同步（异步；批次页稍等即有数据）
	if s.sync != nil {
		s.sync.RunAsync()
	}
	s.st.Audit(r.Context(), who.Username, "create", "scan_batch", b.ID, in)
	writeJSON(w, 201, b)
}

func (s *Server) getBatch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	b, err := s.st.GetBatch(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if b == nil {
		writeErr(w, 404, "批次不存在")
		return
	}
	writeJSON(w, 200, b)
}

func (s *Server) updateBatch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	var in store.BatchInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	b, err := s.st.UpdateBatch(r.Context(), id, in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if b == nil {
		writeErr(w, 404, "批次不存在")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "update", "scan_batch", id, in)
	writeJSON(w, 200, b)
}

func (s *Server) deleteBatch(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	del, err := s.st.DeleteBatch(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !del {
		writeErr(w, 404, "批次不存在")
		return
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "delete", "scan_batch", id, nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// ---------- 白盒问题：双角色确认 ----------

// metaFilters GET /api/meta/filters：前端筛选器的候选值（枚举 + 数据内实际存在的版本/库；版本按可见集过滤）。
func (s *Server) metaFilters(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	st, err := s.st.MetaFilters(r.Context(), sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

// parseFindingFilter 解析问题总表筛选参数（列表与导出共用；枚举类逗号分隔多值）。
func parseFindingFilter(r *http.Request) store.FindingFilter {
	q := r.URL.Query()
	csv := func(k string) []string {
		v := q.Get(k)
		if v == "" {
			return nil
		}
		return strings.Split(v, ",")
	}
	return store.FindingFilter{
		LibraryID: q.Get("library_id"), BatchID: q.Get("batch_id"),
		LibType: q.Get("lib_type"), Tags: csv("tags"), Vendor: q.Get("vendor"),
		Derived: csv("derived_status"), Severity: csv("severity"), Verdict: csv("verdict"),
		PType: csv("problem_type"), Source: q.Get("source"),
		Owner: q.Get("owner"), Keyword: q.Get("q"), ConfirmedBy: q.Get("confirmed_by"),
		Confirmed: q.Get("confirmed"),
		From:      int64(intQuery(r, "from", 0)), To: int64(intQuery(r, "to", 0)),
		Sort: q.Get("sort"), Desc: q.Get("desc") != "0",
		Page: intQuery(r, "page", 1), PageSize: intQuery(r, "page_size", 50),
	}
}

// listAllFindings GET /api/findings（全局问题总表：跨库检索+筛选+分页；可见集 ∩ 请求参数）。
func (s *Server) listAllFindings(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	sc, err := s.visibleScope(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	f := parseFindingFilter(r)
	f.Scope = sc
	out, err := s.st.ListAllFindings(r.Context(), f)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for i := range out.Items {
		out.Items[i].Writable = markWritable(id, out.Items[i].VendorID)
	}
	writeJSON(w, 200, out)
}

func (s *Server) listFindings(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	out, err := s.st.ListFindings(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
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

// devConfirm 开发确认（dev/admin 可写；G3 库写门：供应商仅本方库）。
func (s *Server) devConfirm(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	ok, err := s.roleGate(r.Context(), r, id, skFinding, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skFinding) {
		return
	}
	var in struct {
		Verdict     string `json:"verdict"`
		ProblemType string `json:"problem_type"`
		Severity    string `json:"severity"`
		Note        string `json:"note"`
		RootCause   string `json:"root_cause"` // 根因分析
		RefLinks    string `json:"ref_links"`  // 相关资料（链接，每行一条）
		// 开发分析字段（2026-09-23 新增）
		PtypeAnalysis    string `json:"ptype_analysis"`    // 问题类型分析
		ImpactAnalysis   string `json:"impact_analysis"`   // 问题影响分析
		PriorityAnalysis string `json:"priority_analysis"` // 修复优先级分析
		FixPlan          string `json:"fix_plan"`          // 修复方案
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	ok, err = s.st.DevConfirm(r.Context(), r.PathValue("id"), in.Verdict, in.ProblemType, in.Severity, in.Note, in.RootCause, in.RefLinks,
		in.PtypeAnalysis, in.ImpactAnalysis, in.PriorityAnalysis, in.FixPlan, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "问题不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "dev_confirm", "whitebox_finding", r.PathValue("id"), in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// ---------- 统计 / 审计 ----------

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.cachedValue(r.Context(), "stats:"+scopeCacheKey(sc), statsCacheTTL, func(loadCtx context.Context) (any, error) {
		return s.st.Stats(loadCtx, sc)
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// auditLog GET /api/admin/audit-log?limit=&sort=&desc=（admin/viewer；未填 from 默认近 30 天热数据）。
func (s *Server) auditLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, err := s.st.AuditLog(r.Context(), intQuery(r, "limit", 200), q.Get("sort"), q.Get("desc") != "0", store.AuditFilter{
		Username: q.Get("username"), Action: q.Get("action"), Entity: q.Get("entity"),
		From: int64(intQuery(r, "from", 0)), To: int64(intQuery(r, "to", 0)),
	})
	if err != nil {
		if errors.Is(err, store.ErrAuditRangeTooLarge) {
			writeErr(w, 400, err.Error())
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// auditArchives GET /api/admin/audit-archives（admin/viewer 只读）。列出按月归档文件清单供前端「归档月份」下拉选择。
func (s *Server) auditArchives(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.ListAuditArchives(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, list)
}

// runAuditArchive POST /api/admin/audit-archives/run（admin）。后台异步执行一轮超期审计按月归档，立即返回 202（不受网关超时影响）。
func (s *Server) runAuditArchive(w http.ResponseWriter, r *http.Request) {
	if !s.st.AuditArchiveConfigured() {
		writeErr(w, 400, "未配置审计归档目录")
		return
	}
	id := auth.FromContext(r.Context())
	if !s.st.StartAuditArchiveAsync(id.Username) {
		writeErr(w, 409, "审计归档任务正在进行中，请稍后刷新查看")
		return
	}
	writeJSON(w, 202, map[string]any{"started": true})
}

// purgeAuditLog DELETE /api/admin/audit-log?before=<Unix 秒>（admin）。物理删除该时刻之前的全部审计记录；清理动作本身写入一条审计。
func (s *Server) purgeAuditLog(w http.ResponseWriter, r *http.Request) {
	before := int64(intQuery(r, "before", 0))
	if before <= 0 {
		writeErr(w, 400, "before 必填且需为正的 Unix 秒时间戳")
		return
	}
	n, err := s.st.PurgeAuditBefore(r.Context(), before)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	id := auth.FromContext(r.Context())
	s.st.Audit(r.Context(), id.Username, "purge", "audit_log", "", map[string]any{"before": before, "deleted": n})
	writeJSON(w, 200, map[string]int64{"deleted": n})
}
