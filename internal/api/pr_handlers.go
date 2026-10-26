// 原库 PR API：人工录入（dev/admin）、状态更新（dev/admin）、原库测试结果录入（三角色）。
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"scanfix/internal/auth"
	"scanfix/internal/prsync"
	"scanfix/internal/store"
)

// derefStr 可空字符串字段取值（nil→""）。
func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// listPRs GET /api/upstream-prs?library_id=（可见集 ∩ 请求参数；行级 writable 下发）
func (s *Server) listPRs(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	sc, err := s.visibleScope(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out, err := s.st.ListPRs(r.Context(), r.URL.Query().Get("library_id"), sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for i := range out {
		out[i].Writable = markWritable(id, out[i].VendorID)
	}
	writeJSON(w, 200, out)
}

// createPR POST /api/upstream-prs（dev/admin + G3 库写门：body library_id 显式校验）。
func (s *Server) createPR(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		// 双责任人豁免：目标库在 body.library_id，先读出回填再判定；不命中走原 403（行为逐字不变）
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		grant := false
		var probe struct {
			LibraryID *string `json:"library_id"`
		}
		if json.Unmarshal(body, &probe) == nil && probe.LibraryID != nil {
			if g, err := s.dualOwnerGrant(r.Context(), id, strings.TrimSpace(*probe.LibraryID)); err == nil {
				grant = g
			}
		}
		if !grant {
			writeErr(w, 403, "需要开发角色")
			return
		}
	}
	var in store.PRInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	// body 携带型库写门：目标库必须可写
	if in.LibraryID != nil && *in.LibraryID != "" {
		vendorID, found, err := s.st.LibraryVendorID(r.Context(), *in.LibraryID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !found || !id.CanWriteLibrary(vendorID) {
			if found && id.IsVendor() {
				s.denyAudit(r, id, "write", *in.LibraryID, "upstream_pr", "")
			}
			writeErr(w, 403, "无权操作该库的数据")
			return
		}
	}
	// 标题/目标分支留空时自动从 GitCode 补全（best-effort，8s 超时，失败不阻断录入）——
	// 空标题会让自动建组产生无标题组（列表只能显示组 id，2026-10-26 王示例录入实证）
	if in.PRURL != nil && *in.PRURL != "" && s.pc != nil &&
		(in.PRTitle == nil || *in.PRTitle == "" || in.TargetBranch == nil || *in.TargetBranch == "") {
		if owner, repo, cerr := store.PRURLCoords(*in.PRURL); cerr == nil {
			if num := prsync.PRNumberFromURL(*in.PRURL); num > 0 {
				ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
				t, br, _, _, derr := prsync.New(s.pc.GitToken()).PRDetail(ctx, owner, repo, num)
				cancel()
				if derr == nil {
					if (in.PRTitle == nil || *in.PRTitle == "") && t != "" {
						in.PRTitle = &t
					}
					if (in.TargetBranch == nil || *in.TargetBranch == "") && br != "" {
						in.TargetBranch = &br
					}
				} else {
					slog.Warn("录入 PR 自动补全标题失败", "pr", *in.PRURL, "err", derr.Error())
				}
			}
		}
	}
	p, err := s.st.CreatePR(r.Context(), in, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 人工录入未选组时自动建组/挂组（与自动拉取同口径；失败不阻断录入，重排 PR 组可兜底）
	if (in.FixGroupID == nil || *in.FixGroupID == "") && in.LibraryID != nil {
		var pc *prsync.Client
		if s.pc != nil {
			pc = prsync.New(s.pc.GitToken())
		}
		gid, gerr := prsync.AttachManualPRGroup(r.Context(), s.st, pc, *in.LibraryID, *in.PRURL, derefStr(in.PRTitle), derefStr(in.TargetBranch))
		if gerr != nil {
			slog.Error("录入 PR 自动建组失败", "pr", *in.PRURL, "err", gerr.Error())
		} else if gid != "" {
			p.FixGroupID = gid
		}
	}
	s.st.Audit(r.Context(), id.Username, "create", "upstream_pr", p.ID, in)
	writeJSON(w, 201, p)
}

// updatePR PUT /api/upstream-prs/{id}：状态/标题等字段 dev/admin；原库测试结果三角色均可（G3 库写门：viewer 拒绝）。
func (s *Server) updatePR(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id.IsViewer() {
		writeErr(w, 403, "只读角色不能执行写操作")
		return
	}
	if !s.libWriteGate(w, r, skPR) {
		return
	}
	var in store.PRInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	// 非开发角色只允许更新原库测试结果字段（双责任人豁免按开发口径放开）
	canDev, err := s.roleGate(r.Context(), r, id, skPR, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !canDev &&
		(in.Status != nil || in.PRTitle != nil || in.TargetBranch != nil || in.FixGroupID != nil || in.PRURL != nil) {
		writeErr(w, 403, "PR 状态更新需要开发角色（原库测试结果录入不限角色）")
		return
	}
	p, err := s.st.UpdatePR(r.Context(), r.PathValue("id"), in, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if p == nil {
		writeErr(w, 404, "PR 不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "update", "upstream_pr", p.ID, in)
	writeJSON(w, 200, p)
}

// deletePR DELETE /api/upstream-prs/{id}（dev/admin + G3 库写门；人工录入错误的 PR 删除）。
func (s *Server) deletePR(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	allow, err := s.roleGate(r.Context(), r, id, skPR, "dev")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !allow {
		writeErr(w, 403, "需要开发角色")
		return
	}
	if !s.libWriteGate(w, r, skPR) {
		return
	}
	ok, groupAction, err := s.st.DeletePR(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !ok {
		writeErr(w, 404, "PR 不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "delete", "upstream_pr", r.PathValue("id"), map[string]string{"group_action": groupAction})
	writeJSON(w, 200, map[string]string{"status": "ok", "group_action": groupAction})
}
