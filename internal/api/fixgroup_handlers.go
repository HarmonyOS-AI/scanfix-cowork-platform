// 修复组 API：列表/详情/组级确认/重开/人工并组移出/关联候选。
package api

import (
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"scanfix/internal/aggregate"
	"scanfix/internal/auth"
	"scanfix/internal/prsync"
	"scanfix/internal/store"
)

// listFixGroups GET /api/fix-groups?library_id=&status=（可见集 ∩ 请求参数；行级 writable 下发）
func (s *Server) listFixGroups(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	sc, err := s.visibleScope(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.st.ListFixGroups(r.Context(), r.URL.Query().Get("library_id"), r.URL.Query().Get("status"), sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for i := range out {
		out[i].Writable = markWritable(id, out[i].VendorID)
	}
	writeJSON(w, 200, out)
}

// getFixGroup GET /api/fix-groups/{id}
func (s *Server) getFixGroup(w http.ResponseWriter, r *http.Request) {
	g, err := s.st.GetFixGroup(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if g == nil {
		writeErr(w, 404, "修复组不存在")
		return
	}
	if vendorID, _, err := s.st.LibraryVendorID(r.Context(), g.LibraryID); err == nil {
		g.Writable = markWritable(auth.FromContext(r.Context()), vendorID)
	}
	// 附带各 commit 的覆盖关联
	overrides := map[string][]store.FixLink{}
	for _, cm := range g.Commits {
		links, err := s.st.GetCommitLinks(r.Context(), cm.ID)
		if err == nil && len(links) > 0 {
			overrides[cm.ID] = links
		}
	}
	writeJSON(w, 200, map[string]any{"group": g, "commit_overrides": overrides})
}

// confirmFixGroup PUT /api/fix-groups/{id}（dev/admin）：四多选关联 + 修复状态。
// action=reopen 时为重开（完成→修复中）。
func (s *Server) confirmFixGroup(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skGroup, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skGroup) {
		return
	}
	gid := r.PathValue("id")
	var in struct {
		Action string               `json:"action"` // reopen=重开
		Status string               `json:"status"` // 修复中|修复完成
		Links  []store.FixLinkInput `json:"links"`
		Note   string               `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if in.Action == "reopen" {
		ok, err := s.st.ReopenFixGroup(r.Context(), gid)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !ok {
			writeErr(w, 400, "仅「修复完成」的组可重开")
			return
		}
		s.st.Audit(r.Context(), id.Username, "reopen", "fix_group", gid, nil)
		writeJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	ok, err := s.st.ConfirmFixGroup(r.Context(), gid, in.Status, in.Links, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "修复组不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "confirm", "fix_group", gid, in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// moveCommit PUT /api/fix-groups/{id}/commits（dev/admin + G3 库写门）：人工并组/移出。
// body: {commit_id, target_group_id}；target_group_id 空=移出为独立新组。
// 多对象同库规则：commit 与目标组必须同库且都可写（store.MoveCommit 亦有同库校验兜底）。
func (s *Server) moveCommit(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skGroup, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	var in struct {
		CommitID      string `json:"commit_id"`
		TargetGroupID string `json:"target_group_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if in.CommitID == "" {
		writeErr(w, 400, "commit_id 不能为空")
		return
	}
	// body 携带型显式校验：commit 归属库可写；目标组非空时同库且可写
	commitLib, err := s.st.CommitLibraryID(r.Context(), in.CommitID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if commitLib != "" {
		vendorID, _, err := s.st.LibraryVendorID(r.Context(), commitLib)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !id.CanWriteLibrary(vendorID) {
			if id.IsVendor() {
				s.denyAudit(r, id, "write", commitLib, "fix_commit", in.CommitID)
			}
			writeErr(w, 403, "无权操作该库的数据")
			return
		}
	}
	if in.TargetGroupID != "" {
		targetLib, err := s.st.GroupLibraryID(r.Context(), in.TargetGroupID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if targetLib != "" && commitLib != "" && targetLib != commitLib {
			if id.IsVendor() {
				s.denyAudit(r, id, "write", commitLib, "fix_commit", in.CommitID)
			}
			writeErr(w, 403, "操作对象不属于同一库")
			return
		}
	}
	newGID, err := s.st.MoveCommit(r.Context(), in.CommitID, in.TargetGroupID, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if newGID == "" {
		writeErr(w, 404, "commit 不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "move_commit", "fix_commit", in.CommitID, in)
	writeJSON(w, 200, map[string]string{"fix_group_id": newGID})
}

// linkCandidates GET /api/libraries/{id}/link-candidates（修复组四下拉的候选条目）。
func (s *Server) linkCandidates(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListLinkCandidates(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// retryPrecheck POST /api/fix-groups/{id}/precheck（dev/admin + G3 库写门）：手动重试 AI 预审（绕过 debounce 立即执行）。
func (s *Server) retryPrecheck(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skGroup, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skGroup) {
		return
	}
	if s.pc == nil {
		writeErr(w, 503, "预审器未启用")
		return
	}
	g, err := s.st.GetFixGroup(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if g == nil {
		writeErr(w, 404, "修复组不存在")
		return
	}
	lib, err := s.st.GetLibrary(r.Context(), g.LibraryID)
	if err != nil || lib == nil {
		writeErr(w, 500, "库不存在")
		return
	}
	if len(g.Commits) == 0 && g.Source != "pr" {
		writeErr(w, 400, "空组（无 commit）不可预审")
		return
	}
	batchID := ""
	if len(g.Commits) > 0 {
		batchID = g.Commits[0].BatchID
	}
	s.pc.EnqueueNow(*lib, batchID, g.ID)
	s.st.Audit(r.Context(), id.Username, "precheck", "fix_group", g.ID, nil)
	writeJSON(w, 202, map[string]string{"status": "started"})
}

// setCommitLinks PUT /api/fix-commits/{id}/links（dev/admin + G3 库写门）：单 commit 覆盖关联。
func (s *Server) setCommitLinks(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skCommit, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skCommit) {
		return
	}
	var in struct {
		Links []store.FixLinkInput `json:"links"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if err := s.st.SetCommitLinks(r.Context(), r.PathValue("id"), in.Links); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "set_links", "fix_commit", r.PathValue("id"), in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// deleteFixGroup DELETE /api/fix-groups/{id}（dev/admin + G3 库写门；软删，噪音组/空组清理）。
func (s *Server) deleteFixGroup(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skGroup, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skGroup) {
		return
	}
	ok, err := s.st.DeleteFixGroup(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "修复组不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "delete", "fix_group", r.PathValue("id"), nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// addGroupLink POST /api/fix-groups/{id}/links（dev/admin + G3 库写门）：单条组级关联（问题详情侧「关联修复组」）。
// 多对象同库规则：target 归属在 store.AddGroupLink 校验（非同库报错）。
func (s *Server) addGroupLink(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skGroup, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skGroup) {
		return
	}
	var in struct {
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	created, err := s.st.AddGroupLink(r.Context(), r.PathValue("id"), in.TargetType, in.TargetID)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "add_link", "fix_group", r.PathValue("id"), in)
	writeJSON(w, 200, map[string]bool{"created": created})
}

// removeGroupLink DELETE /api/fix-groups/{id}/links（dev/admin + G3 库写门）：移除单条组级关联。
// 多对象同库规则：target 归属显式校验（与组同库才允许操作）。
func (s *Server) removeGroupLink(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skGroup, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skGroup) {
		return
	}
	var in struct {
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	// target 与组同库校验（任一不符 403）
	gLib, err := s.st.GroupLibraryID(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if gLib != "" && in.TargetID != "" {
		tLib, err := s.st.TargetLibraryID(r.Context(), in.TargetType, in.TargetID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if tLib != "" && tLib != gLib {
			if id.IsVendor() {
				s.denyAudit(r, id, "write", gLib, "fix_group", r.PathValue("id"))
			}
			writeErr(w, 403, "操作对象不属于同一库")
			return
		}
	}
	ok, err := s.st.RemoveGroupLink(r.Context(), r.PathValue("id"), in.TargetType, in.TargetID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "remove_link", "fix_group", r.PathValue("id"), in)
	writeJSON(w, 200, map[string]bool{"removed": ok})
}

// ---------- PR 组 commit 清单代理（spec 4.3：GitCode 拉取 + 5min 内存缓存） ----------

type prCommitsCacheEntry struct {
	items []prsync.PRCommitItem
	at    time.Time
}

var (
	prcCacheMu sync.Mutex
	prcCache   = map[string]prCommitsCacheEntry{}
)

// groupPRCommits GET /api/fix-groups/{id}/pr-commits：PR 组 commit 清单（代理 GitCode，5min 缓存）。
func (s *Server) groupPRCommits(w http.ResponseWriter, r *http.Request) {
	g, err := s.st.GetFixGroup(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if g == nil {
		writeErr(w, 404, "修复组不存在")
		return
	}
	if g.Source != "pr" || g.PRURL == "" {
		writeJSON(w, 200, []any{})
		return
	}
	prcCacheMu.Lock()
	if e, ok := prcCache[g.PRURL]; ok && time.Since(e.at) < 5*time.Minute {
		items := e.items
		prcCacheMu.Unlock()
		writeJSON(w, 200, items)
		return
	}
	prcCacheMu.Unlock()
	lib, err := s.st.GetLibrary(r.Context(), g.LibraryID)
	if err != nil || lib == nil {
		writeErr(w, 500, "库不存在")
		return
	}
	owner, repo, err := prsync.RepoCoords(lib.PrivateRepoURL) // 扫描仓（目标仓字段已统一=扫描仓）
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	num := g.PRNumber
	if num == 0 {
		num = prsync.PRNumberFromURL(g.PRURL)
	}
	items, err := prsync.New(s.pc.GitToken()).PRCommitDetails(r.Context(), owner, repo, num)
	if err != nil {
		writeErr(w, 502, "拉取 PR commits 失败: "+err.Error())
		return
	}
	prcCacheMu.Lock()
	prcCache[g.PRURL] = prCommitsCacheEntry{items: items, at: time.Now()}
	prcCacheMu.Unlock()
	writeJSON(w, 200, items)
}

// regroupPRs POST /api/admin/regroup-prs（admin）：先补挂无组 PR（人工录入未建组的，自动建组/并入同标题组），
// 再把存量 PR 组按 TitleSimilar 重排并组（链接/PR 随迁目标组并去重，人工确认保留在目标组；源组软删）。
func (s *Server) regroupPRs(w http.ResponseWriter, r *http.Request) {
	// 第一步：无组 PR 补挂（人工录入直插时未走建组路径的存量修复）
	ungrouped, err := s.st.ListUngroupedPRs(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	attached := 0
	for _, p := range ungrouped {
		if _, err := prsync.AttachManualPRGroup(r.Context(), s.st, nil, p.LibraryID, p.PRURL, p.Title, p.Branch); err != nil {
			slog.Error("重排补挂失败", "pr", p.PRURL, "err", err.Error())
			continue
		}
		attached++
	}
	groups, err := s.st.ListFixGroups(r.Context(), "", "", store.LibScope{})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	byLib := map[string][]store.FixGroup{}
	for _, g := range groups {
		if g.Source != "pr" {
			continue
		}
		byLib[g.LibraryID] = append(byLib[g.LibraryID], g)
	}
	merged := 0
	for _, gs := range byLib {
		// 按创建时间升序：先创建的组为并组目标（人工确认/预审结果多在老组上）
		sort.Slice(gs, func(i, j int) bool { return gs[i].CreatedAt < gs[j].CreatedAt })
		kept := []store.FixGroup{}
		for _, g := range gs {
			target := ""
			for _, k := range kept {
				if aggregate.TitleSimilar(g.Title, k.Title, 0.7) {
					target = k.ID
					break
				}
			}
			if target != "" {
				ok, err := s.st.MergeGroupInto(r.Context(), target, g.ID)
				if err != nil {
					writeErr(w, 500, err.Error())
					return
				}
				if ok {
					merged++
				}
			} else {
				kept = append(kept, g)
			}
		}
	}
	s.st.Audit(r.Context(), auth.FromContext(r.Context()).Username, "regroup_prs", "fix_group", "", map[string]int{"merged": merged, "attached": attached})
	writeJSON(w, 200, map[string]int{"merged": merged, "attached": attached})
}
