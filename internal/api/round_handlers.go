// 修复轮次 API（模仿姊妹工程 fix-rounds）：
// GET /api/rounds?owner_type=&owner_id= 列表（登录+可见即可读）
// POST /api/rounds 新增（开发角色 + 库写门）；PUT/DELETE /api/rounds/{id}（开发）
// POST /api/rounds/{id}/review 复核（测试角色 + 库写门；修复失败必须带 note）
package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// roundRoleGrant 轮次角色门 + 库级双责任人豁免：先短路原角色门，
// 不命中时按轮次 id → 挂载对象 → 归属库解析后判豁免（与 roundIDGate 同一条解析链）。
// 轮次不存在返回 (false, nil)（走原 403，不泄露存在性判定差异）。
func (s *Server) roundRoleGrant(r *http.Request, id *auth.Identity, roundID, role string) (bool, error) {
	switch role {
	case "dev":
		if id.CanConfirmAsDev() {
			return true, nil
		}
	case "test":
		if id.CanConfirmAsTest() {
			return true, nil
		}
	default:
		return false, nil
	}
	ownerType, ownerID, err := s.st.RoundOwnerRef(r.Context(), roundID)
	if err != nil || ownerType == "" {
		return false, err
	}
	libID, err := s.st.TargetLibraryID(r.Context(), ownerType, ownerID)
	if err != nil {
		return false, err
	}
	return s.dualOwnerGrant(r.Context(), id, libID)
}

// roundLibVisible 轮次挂载对象 → 归属库可见性/可写性判定。
// writable=false 时只校验可见（读场景）；writable=true 还要求可写（写场景，403+authz_deny）。
// 返回 false 时已写响应。
func (s *Server) roundGate(w http.ResponseWriter, r *http.Request, ownerType, ownerID string, write bool) bool {
	id := auth.FromContext(r.Context())
	libID, err := s.st.TargetLibraryID(r.Context(), ownerType, ownerID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if libID == "" {
		writeErr(w, 404, "资源不存在")
		return false
	}
	vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if !libVisible(id, vendorID) {
		s.denyAudit(r, id, "read", libID, "fix_round", ownerID)
		writeErr(w, 404, "资源不存在")
		return false
	}
	if write && !id.CanWriteLibrary(vendorID) {
		if id.IsVendor() {
			s.denyAudit(r, id, "write", libID, "fix_round", ownerID)
		}
		writeErr(w, 403, "无权操作该库的数据")
		return false
	}
	return true
}

// listRounds GET /api/rounds?owner_type=&owner_id=
func (s *Server) listRounds(w http.ResponseWriter, r *http.Request) {
	ownerType := r.URL.Query().Get("owner_type")
	ownerID := r.URL.Query().Get("owner_id")
	if !store.RoundOwnerTypes[ownerType] || ownerID == "" {
		writeErr(w, 400, "owner_type/owner_id 必填且合法")
		return
	}
	if !s.roundGate(w, r, ownerType, ownerID, false) {
		return
	}
	rows, err := s.st.ListRounds(r.Context(), ownerType, ownerID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, rows)
}

// createRound POST /api/rounds（开发）
func (s *Server) createRound(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		// 双责任人豁免：挂载对象在 body 里，先读出回填再判定；不命中走原 403（行为逐字不变）
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		grant := false
		var probe struct {
			OwnerType string `json:"owner_type"`
			OwnerID   string `json:"owner_id"`
		}
		if json.Unmarshal(body, &probe) == nil && store.RoundOwnerTypes[probe.OwnerType] && probe.OwnerID != "" {
			if libID, err := s.st.TargetLibraryID(r.Context(), probe.OwnerType, probe.OwnerID); err == nil {
				if g, err := s.dualOwnerGrant(r.Context(), id, libID); err == nil {
					grant = g
				}
			}
		}
		if !grant {
			writeErr(w, 403, "需要开发角色")
			return
		}
	}
	var in struct {
		OwnerType string `json:"owner_type"`
		OwnerID   string `json:"owner_id"`
		store.RoundInput
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if !store.RoundOwnerTypes[in.OwnerType] || in.OwnerID == "" {
		writeErr(w, 400, "owner_type/owner_id 必填且合法")
		return
	}
	if !s.roundGate(w, r, in.OwnerType, in.OwnerID, true) {
		return
	}
	rid, err := s.st.CreateRound(r.Context(), in.OwnerType, in.OwnerID, in.RoundInput, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "round_create", "fix_round", rid, in)
	writeJSON(w, 200, map[string]string{"id": rid})
}

// roundIDGate 按轮次 id 解析归属并过门（编辑/删除/复核共用）。返回 false 时已写响应。
func (s *Server) roundIDGate(w http.ResponseWriter, r *http.Request, roundID string) bool {
	ownerType, ownerID, err := s.st.RoundOwnerRef(r.Context(), roundID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if ownerType == "" {
		writeErr(w, 404, "轮次不存在")
		return false
	}
	return s.roundGate(w, r, ownerType, ownerID, true)
}

// updateRound PUT /api/rounds/{id}（开发；编辑后重置回待测试复核）
func (s *Server) updateRound(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		grant, err := s.roundRoleGrant(r, id, r.PathValue("id"), "dev")
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !grant {
			writeErr(w, 403, "需要开发角色")
			return
		}
	}
	rid := r.PathValue("id")
	if !s.roundIDGate(w, r, rid) {
		return
	}
	var in store.RoundInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if err := s.st.UpdateRound(r.Context(), rid, in); err == sql.ErrNoRows {
		writeErr(w, 404, "轮次不存在")
		return
	} else if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "round_update", "fix_round", rid, in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// deleteRound DELETE /api/rounds/{id}（开发；软删）
func (s *Server) deleteRound(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsDev() {
		grant, err := s.roundRoleGrant(r, id, r.PathValue("id"), "dev")
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !grant {
			writeErr(w, 403, "需要开发角色")
			return
		}
	}
	rid := r.PathValue("id")
	if !s.roundIDGate(w, r, rid) {
		return
	}
	if err := s.st.DeleteRound(r.Context(), rid); err == sql.ErrNoRows {
		writeErr(w, 404, "轮次不存在")
		return
	} else if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "round_delete", "fix_round", rid, nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// reviewRound POST /api/rounds/{id}/review（测试；{status: 修复成功|修复失败, note}）
func (s *Server) reviewRound(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.CanConfirmAsTest() {
		grant, err := s.roundRoleGrant(r, id, r.PathValue("id"), "test")
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !grant {
			writeErr(w, 403, "需要测试角色")
			return
		}
	}
	rid := r.PathValue("id")
	if !s.roundIDGate(w, r, rid) {
		return
	}
	var in struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if err := s.st.ReviewRound(r.Context(), rid, in.Status, in.Note, id.Username); err == sql.ErrNoRows {
		writeErr(w, 404, "轮次不存在")
		return
	} else if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "round_review", "fix_round", rid, in)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}
