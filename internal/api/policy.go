// 权限 G2-G4 策略集中（docs/permissions-design.md §8 三层执行架构）：
// 可见集（VisibleLibraryIDs）、对象→库归属解析（resolveScope）、读守卫（404）/写门（403）、
// authz_deny 审计。角色列门（CanConfirmAsDev/Test）在各 handler 内先过，库门在此集中。
package api

import (
	"context"
	"net/http"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// visibleScope VisibleLibraryIDs（权限 G4 §8 契约）：我方（含 viewer）= (nil,false) 不加条件；
// 供应商 = (本方库 ids, true)——空集也是 scoped，下游必须生成恒假条件（1=0），空≠不过滤。
func (s *Server) visibleScope(ctx context.Context, id *auth.Identity) (store.LibScope, error) {
	if !id.IsVendor() {
		return store.LibScope{}, nil
	}
	ids, err := s.st.LibraryIDsByVendor(ctx, id.VendorID)
	if err != nil {
		return store.LibScope{}, err
	}
	return store.LibScope{IDs: ids, Scoped: true}, nil
}

// narrowScopeByVendor 归属方筛选（统计页）：vendor 非空时把可见集 ∩ 归属库集。
// ''=不窄化；'_ours'=平台方直管库；其余=供应商 ID。空交集 → 恒假空集（防 fail-open）。
func (s *Server) narrowScopeByVendor(ctx context.Context, sc store.LibScope, vendor string) (store.LibScope, error) {
	if vendor == "" {
		return sc, nil
	}
	ids, err := s.st.LibraryIDsByVendorFilter(ctx, vendor)
	if err != nil {
		return sc, err
	}
	if sc.Scoped { // 供应商：交集
		allow := make(map[string]bool, len(sc.IDs))
		for _, id := range sc.IDs {
			allow[id] = true
		}
		out := []string{}
		for _, id := range ids {
			if allow[id] {
				out = append(out, id)
			}
		}
		return store.LibScope{IDs: out, Scoped: true}, nil
	}
	return store.LibScope{IDs: ids, Scoped: true}, nil
}

// scopeKind 路径参数对象的形态（resolveScope 按形态解析到库）。
type scopeKind int

const (
	skLibrary   scopeKind = iota // {id}=libraries
	skBatch                      // {id}=scan_batches
	skFinding                    // {id}=whitebox_findings
	skCase                       // {type}/{id}=用例三表（demo/blackbox/graybox）
	skGroup                      // {id}=fix_groups
	skPR                         // {id}=upstream_prs
	skSuiteCase                  // {id}=test_suite_cases
	skCommit                     // {id}=fix_commits
)

// resolveScopeLib 按路由形态把路径参数中的对象 id 解析到库（found=false 表示对象不存在）。
func (s *Server) resolveScopeLib(ctx context.Context, r *http.Request, kind scopeKind) (libID string, found bool, err error) {
	var id string
	switch kind {
	case skLibrary:
		id = r.PathValue("id")
		_, found, err := s.st.LibraryVendorID(ctx, id)
		return id, found, err
	case skBatch:
		id, err = s.st.BatchLibraryID(ctx, r.PathValue("id"))
	case skFinding:
		id, err = s.st.FindingLibraryID(ctx, r.PathValue("id"))
	case skCase:
		id, err = s.st.CaseLibraryID(ctx, r.PathValue("type"), r.PathValue("id"))
	case skGroup:
		id, err = s.st.GroupLibraryID(ctx, r.PathValue("id"))
	case skPR:
		id, err = s.st.PRLibraryID(ctx, r.PathValue("id"))
	case skSuiteCase:
		id, err = s.st.SuiteCaseLibraryID(ctx, r.PathValue("id"))
	case skCommit:
		id, err = s.st.CommitLibraryID(ctx, r.PathValue("id"))
	}
	return id, id != "", err
}

// denyAudit authz_deny 审计（权限 G3 §8）：跨阵营被拒（403 写 + 404 读-by-scope）留痕，
// actor/端点/目标 + audit_log.library_id 落库（0026 列启用，admin 审计页可见=探测信号）。
func (s *Server) denyAudit(r *http.Request, id *auth.Identity, mode string, libID, entityType, entityID string) {
	s.st.AuditLib(r.Context(), id.Username, "authz_deny", entityType, entityID, libID,
		map[string]string{"endpoint": r.Method + " " + r.URL.Path, "mode": mode})
}

// libVisible 库读可见：我方（含 viewer）全可见；供应商仅本方库（未分配库不可见）。
func libVisible(id *auth.Identity, vendorID string) bool {
	if !id.IsVendor() {
		return true
	}
	return vendorID != "" && vendorID == id.VendorID
}

// scopeRead 读守卫（G4 详情/批次键接口入口挡）：对象存在但不在可见集 → 404（不泄露存在性）+ authz_deny；
// 对象不存在放行（handler 自身 404 语义兜底，同状态不区分）。
func (s *Server) scopeRead(kind scopeKind, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := auth.FromContext(r.Context())
		libID, found, err := s.resolveScopeLib(r.Context(), r, kind)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if found {
			vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID)
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			if !libVisible(id, vendorID) {
				s.denyAudit(r, id, "read", libID, scopeEntity(kind), r.PathValue("id"))
				writeErr(w, 404, "资源不存在")
				return
			}
		}
		next(w, r)
	}
}

// libWriteGate 库写门（G3 §8 第二层，handler 内显式调用，先过既有角色门再过本门）：
// 目标对象归属库经 CanWriteLibrary 判定；拒绝 → 403 短文案（不回显归属）+ authz_deny（跨阵营才记）。
// 对象不存在放行（store 层 404 语义兜底）。返回 false 时已写响应。
func (s *Server) libWriteGate(w http.ResponseWriter, r *http.Request, kind scopeKind) bool {
	id := auth.FromContext(r.Context())
	libID, found, err := s.resolveScopeLib(r.Context(), r, kind)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if !found {
		return true
	}
	vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if !id.CanWriteLibrary(vendorID) {
		if id.IsVendor() {
			s.denyAudit(r, id, "write", libID, scopeEntity(kind), r.PathValue("id"))
		}
		writeErr(w, 403, "无权操作该库的数据")
		return false
	}
	return true
}

// scopeEntity 审计用的对象类型名（与 AUDIT_ENTITY_CN 对齐）。
func scopeEntity(kind scopeKind) string {
	switch kind {
	case skLibrary:
		return "library"
	case skBatch:
		return "scan_batch"
	case skFinding:
		return "whitebox_finding"
	case skCase:
		return "case"
	case skGroup:
		return "fix_group"
	case skPR:
		return "upstream_pr"
	case skSuiteCase:
		return "test_suite_case"
	case skCommit:
		return "fix_commit"
	}
	return ""
}

// markWritable 批量计算行 writable（权限 G4 §8：后端按 CanWriteLibrary 算好随行下发，
// 前端只读 row.writable && canDev()/canTest()，策略不落地两处）。
func markWritable(id *auth.Identity, vendorID string) bool {
	return id.CanWriteLibrary(vendorID)
}

// sameLibraryOrDeny 多对象同库规则（G3 §8）：路径中的主对象（pathKind）与第二对象
//（otherKind+otherID，body/第二路径参数携带）必须解析到同一 library，任一不符 403 + authz_deny。
// 返回 false 时已写响应。
func (s *Server) sameLibraryOrDeny(w http.ResponseWriter, r *http.Request, id *auth.Identity, pathKind, otherKind scopeKind, otherID string) bool {
	mainLib, found, err := s.resolveScopeLib(r.Context(), r, pathKind)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if !found {
		return true // 主对象不存在由 handler/store 404
	}
	otherLib, err := s.resolveLibByKind(r.Context(), otherKind, otherID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if otherLib == "" {
		return true // 第二对象不存在由 store 层报错
	}
	if otherLib != mainLib {
		if id.IsVendor() {
			s.denyAudit(r, id, "write", mainLib, scopeEntity(pathKind), r.PathValue("id"))
		}
		writeErr(w, 403, "操作对象不属于同一库")
		return false
	}
	return true
}

// resolveLibByKind 按形态 + 显式 id 解析库（body 携带型用；"" = 不存在）。
func (s *Server) resolveLibByKind(ctx context.Context, kind scopeKind, objID string) (string, error) {
	switch kind {
	case skLibrary:
		_, found, err := s.st.LibraryVendorID(ctx, objID)
		if err != nil || !found {
			return "", err
		}
		return objID, nil
	case skBatch:
		return s.st.BatchLibraryID(ctx, objID)
	case skFinding:
		return s.st.FindingLibraryID(ctx, objID)
	case skGroup:
		return s.st.GroupLibraryID(ctx, objID)
	case skPR:
		return s.st.PRLibraryID(ctx, objID)
	case skSuiteCase:
		return s.st.SuiteCaseLibraryID(ctx, objID)
	case skCommit:
		return s.st.CommitLibraryID(ctx, objID)
	}
	return "", nil
}
