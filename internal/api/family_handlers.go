// 问题族 API：列表/建族/删族/挂族/摘族（写操作 dev/admin）。
package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"scanfix/internal/auth"
	"scanfix/internal/precheck"
	"scanfix/internal/store"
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

// listAllFamilies GET /api/families（跨库问题族一次返回，替代前端按库扇出 25 次请求）。
func (s *Server) listAllFamilies(w http.ResponseWriter, r *http.Request) {
	libs, err := s.st.ListLibraries(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := []store.IssueFamily{}
	for _, l := range libs {
		fams, err := s.st.ListFamilies(r.Context(), l.ID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		for i := range fams {
			fams[i].LibraryName = l.Name
			fams[i].LibraryType = l.ProjectType
		}
		out = append(out, fams...)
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

// aiMergeFamilies POST /api/libraries/{id}/families/ai-merge（dev/admin）：
// AI 分析库内未挂族问题 + 既有族，输出归族建议并应用（挂既有族或建新族）。
// 同步执行（约 1-2 分钟），前端按钮显示进行中。
func (s *Server) aiMergeFamilies(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if s.pc == nil {
		writeErr(w, 503, "预审器未启用")
		return
	}
	libraryID := r.PathValue("id")
	fams, err := s.st.ListFamilies(r.Context(), libraryID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	unassigned, err := s.st.ListUnassignedFindingsByLibrary(r.Context(), libraryID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if len(unassigned) == 0 {
		writeJSON(w, 200, map[string]any{"attached": 0, "created": 0, "message": "没有未挂族的问题"})
		return
	}
	// prompt：既有族清单 + 未挂族问题（规模控制：各取前 100 条）
	var b strings.Builder
	b.WriteString("你是代码问题归族助手。下面是某鸿蒙化三方库的既有问题族和未归族的白盒问题，请判断每个未归族问题应挂入哪个族（同一根因/同一问题的跨批次再现为一族）；都不合适则建议新建族（给出简短族标题）。\n\n【既有族】\n")
	for i, f := range fams {
		if i >= 50 {
			break
		}
		fmt.Fprintf(&b, "- %s（成员: %s）\n", f.Title, strings.Join(f.FindingKeys, ","))
	}
	b.WriteString("\n【未归族问题】\n")
	for i, f := range unassigned {
		if i >= 100 {
			break
		}
		fmt.Fprintf(&b, "- %s | %s | %s %s\n", f.FindingKey, f.Title, f.File, f.Symbol)
	}
	b.WriteString(`
【要求】只输出一个 JSON 对象（不要输出其他文字）：
{"assignments":[{"finding_key":"<未归族问题编号>","family":"<既有族标题原文 或 NEW:新族标题>"}]
只给有把握的归族，拿不准的不列。family 用既有族标题时必须逐字一致。`)

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	raw, err := s.pc.RunPrompt(ctx, b.String())
	if err != nil {
		writeErr(w, 502, "AI 调用失败: "+err.Error())
		return
	}
	var out struct {
		Assignments []struct {
			FindingKey string `json:"finding_key"`
			Family     string `json:"family"`
		} `json:"assignments"`
	}
	if err := precheck.ParseJSONOutput(raw, &out); err != nil {
		writeErr(w, 502, "AI 输出解析失败: "+err.Error())
		return
	}
	// 应用：key→finding、族标题→family id（新族则创建）
	keyOf := map[string]string{}
	for _, f := range unassigned {
		keyOf[f.FindingKey] = f.ID
	}
	famByTitle := map[string]string{}
	for _, f := range fams {
		famByTitle[f.Title] = f.ID
	}
	attached, created := 0, 0
	skipped := []string{}
	for _, a := range out.Assignments {
		fid, ok := keyOf[a.FindingKey]
		if !ok {
			skipped = append(skipped, a.FindingKey+"(无此问题)")
			continue
		}
		famID, ok := famByTitle[a.Family]
		if !ok {
			if !strings.HasPrefix(a.Family, "NEW:") {
				skipped = append(skipped, a.FindingKey+"(族不存在:"+a.Family+")")
				continue
			}
			title := strings.TrimSpace(strings.TrimPrefix(a.Family, "NEW:"))
			if title == "" {
				continue
			}
			fam, err := s.st.CreateFamily(r.Context(), libraryID, title, "", id.Username)
			if err != nil {
				skipped = append(skipped, a.FindingKey+"(建族失败)")
				continue
			}
			famID = fam.ID
			famByTitle[title] = famID
			created++
		}
		if err := s.st.AttachFinding(r.Context(), famID, fid); err != nil {
			skipped = append(skipped, a.FindingKey+"("+err.Error()+")")
			continue
		}
		attached++
	}
	s.st.Audit(r.Context(), id.Username, "ai_merge", "issue_family", libraryID,
		map[string]any{"attached": attached, "created": created, "skipped": skipped})
	writeJSON(w, 200, map[string]any{"attached": attached, "created": created, "skipped": skipped})
}
