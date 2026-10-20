package api

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// 账号体系 handlers（权限 G1，docs/permissions-design.md §6）：
// 自己改密 / admin 账号与供应商管理 / vendor_admin 本方账号管理 / 自助申请+审批（免登录，IP 限流）。

// ---------- 自己改密 ----------

// changePassword POST /api/auth/change-password：验旧密码 + 新密码 ≥8，bcrypt 落库并清 must_change_pw。
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id.IsToken {
		writeErr(w, 400, "运维 token 无密码可改")
		return
	}
	var in struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	if len(in.NewPassword) < 8 {
		writeErr(w, 400, "新密码至少 8 位")
		return
	}
	u, err := s.st.GetUserByUsername(r.Context(), id.Username)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if u == nil || !store.CheckPassword(u.PasswordHash, in.OldPassword) {
		writeErr(w, 400, "原密码错误")
		return
	}
	hash, err := store.HashPassword(in.NewPassword)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if _, err := s.st.SetUserPassword(r.Context(), u.ID, hash, false); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "change_password", "user", u.ID, nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// ---------- admin：账号管理 ----------

func (s *Server) adminListUsers(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListUsers(r.Context(), "")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// adminCreateUser POST /api/admin/users：建任意角色账号（含 vendor_admin）。
// 密码可指定（缺省生成临时密码）。改密标记语义：自动生成的临时密码 → must_change_pw=1（首登强制改密）；
// 管理员指定的初始密码 → suggest_change_pw=1（密码由他人设定，登录后提示条建议改密，不阻断）。
func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	var in struct {
		Username string `json:"username"`
		Org      string `json:"org"`
		VendorID string `json:"vendor_id"`
		Role     string `json:"role"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	tempPw := ""
	if in.Password == "" {
		tempPw = genTempPassword()
		in.Password = tempPw
	} else if len(in.Password) < 8 {
		writeErr(w, 400, "密码至少 8 位")
		return
	}
	u, err := s.createUserChecked(w, r, id.Username, store.DBUser{
		Username: in.Username, Org: in.Org, VendorID: in.VendorID, Role: in.Role,
		MustChangePw: tempPw != "", SuggestChangePw: tempPw == "",
	}, in.Password)
	if err != nil {
		return // createUserChecked 已写响应
	}
	s.st.Audit(r.Context(), id.Username, "create", "user", u.ID, map[string]any{"username": u.Username, "org": u.Org, "role": u.Role, "vendor_id": u.VendorID})
	writeJSON(w, 201, map[string]any{"user": u, "temp_password": tempPw})
}

// createUserChecked 公共建号路径：校验供应商存在性 → bcrypt → 落库。出错已写响应，err 非 nil。
func (s *Server) createUserChecked(w http.ResponseWriter, r *http.Request, createdBy string, u store.DBUser, plainPw string) (*store.DBUser, error) {
	u.Username = strings.TrimSpace(u.Username)
	if u.Username == "" {
		writeErr(w, 400, "用户名不能为空")
		return nil, errHandled
	}
	if !store.ValidOrgRole(u.Org, u.Role) {
		writeErr(w, 400, "角色与阵营不匹配")
		return nil, errHandled
	}
	if u.Org == "vendor" {
		v, err := s.st.GetVendor(r.Context(), u.VendorID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return nil, errHandled
		}
		if v == nil {
			writeErr(w, 400, "供应商公司不存在")
			return nil, errHandled
		}
	}
	hash, err := store.HashPassword(plainPw)
	if err != nil {
		writeErr(w, 500, err.Error())
		return nil, errHandled
	}
	u.PasswordHash = hash
	uid, err := s.st.CreateUser(r.Context(), u, createdBy)
	if err != nil {
		writeErr(w, 400, err.Error())
		return nil, errHandled
	}
	created, err := s.st.GetUserByID(r.Context(), uid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return nil, errHandled
	}
	return created, nil
}

var errHandled = errHandledT("已写响应")

type errHandledT string

func (e errHandledT) Error() string { return string(e) }

// adminUpdateUser PUT /api/admin/users/{id}：改角色 / 停用启用 / 重置密码（临时密码+强制改密）。
func (s *Server) adminUpdateUser(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	s.updateUserCommon(w, r, id, "")
}

// updateUserCommon admin/vendor_admin 共用。scopeVendor 非空时目标必须是该供应商的 dev/test。
func (s *Server) updateUserCommon(w http.ResponseWriter, r *http.Request, actor *auth.Identity, scopeVendor string) {
	uid, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	var in struct {
		Role          *string `json:"role"`
		Disabled      *bool   `json:"disabled"`
		ResetPassword bool    `json:"reset_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	target, err := s.st.GetUserByID(r.Context(), uid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if target == nil {
		writeErr(w, 404, "账号不存在")
		return
	}
	if scopeVendor != "" && (target.VendorID != scopeVendor || (target.Role != "dev" && target.Role != "test")) {
		writeErr(w, 403, "无权操作该账号")
		return
	}
	if target.Username == actor.Username && in.Disabled != nil && *in.Disabled {
		writeErr(w, 400, "不能停用自己的账号")
		return
	}
	if in.Role != nil {
		if *in.Role == target.Role {
			// 无变化
		} else if scopeVendor != "" {
			writeErr(w, 403, "无权修改角色")
			return
		} else if target.Username == actor.Username {
			writeErr(w, 400, "不能修改自己的角色")
			return
		} else if _, err := s.st.ChangeUserRole(r.Context(), uid, *in.Role); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		s.st.Audit(r.Context(), actor.Username, "update", "user", uid, map[string]any{"username": target.Username, "role": *in.Role})
	}
	tempPw := ""
	if in.ResetPassword {
		tempPw = genTempPassword()
		hash, err := store.HashPassword(tempPw)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if _, err := s.st.SetUserPassword(r.Context(), uid, hash, true); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.st.Audit(r.Context(), actor.Username, "reset_password", "user", uid, map[string]any{"username": target.Username})
	}
	if in.Disabled != nil {
		if _, err := s.st.SetUserDisabled(r.Context(), uid, *in.Disabled); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		action := "disable"
		if !*in.Disabled {
			action = "enable"
		}
		s.st.Audit(r.Context(), actor.Username, action, "user", uid, map[string]any{"username": target.Username})
	}
	out, err := s.st.GetUserByID(r.Context(), uid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"user": out, "temp_password": tempPw})
}

// ---------- admin：供应商公司 ----------

func (s *Server) adminListVendors(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListVendors(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) adminCreateVendor(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	var in struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	v, err := s.st.CreateVendor(r.Context(), in.Name, id.Username)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "create", "vendor", v.ID, map[string]any{"name": v.Name, "seq": v.Seq})
	writeJSON(w, 201, v)
}

// adminUpdateVendor PUT /api/admin/vendors/{id}：改公司名。
func (s *Server) adminUpdateVendor(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	var in struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	v, err := s.st.UpdateVendor(r.Context(), r.PathValue("id"), in.Name)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if v == nil {
		writeErr(w, 404, "供应商公司不存在")
		return
	}
	s.st.Audit(r.Context(), id.Username, "update", "vendor", v.ID, map[string]any{"name": v.Name})
	writeJSON(w, 200, v)
}

// adminDeleteVendor DELETE /api/admin/vendors/{id}：软删（守卫：名下有库/账号时拒绝）。
func (s *Server) adminDeleteVendor(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	vid := r.PathValue("id")
	if err := s.st.DeleteVendor(r.Context(), vid); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "delete", "vendor", vid, nil)
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

// listVendorsPublic GET /api/vendors（登录即可；库分配/申请页等下拉候选）。
func (s *Server) listVendorsPublic(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListVendors(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

// ---------- 账号申请审批（admin=全部申请总览并可审批任意归属；vendor_admin=本方申请） ----------

func (s *Server) adminListRequests(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListAccountRequests(r.Context(), "") // 空串=全部（我方 ∪ 各供应商），admin 总览
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) adminApproveRequest(w http.ResponseWriter, r *http.Request) {
	s.reviewRequest(w, r, true, "")
}

func (s *Server) adminRejectRequest(w http.ResponseWriter, r *http.Request) {
	s.reviewRequest(w, r, false, "")
}

func (s *Server) vendorListRequests(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.IsVendorAdmin() {
		writeErr(w, 403, "需要供应商管理员权限")
		return
	}
	out, err := s.st.ListAccountRequests(r.Context(), id.VendorID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) vendorApproveRequest(w http.ResponseWriter, r *http.Request) {
	s.reviewRequest(w, r, true, "vendor")
}

func (s *Server) vendorRejectRequest(w http.ResponseWriter, r *http.Request) {
	s.reviewRequest(w, r, false, "vendor")
}

// reviewRequest 审批公共路径。scope="vendor" 时限本供应商申请且要求 vendor_admin；否则为 admin 路径（admin 全权限，可审批任意归属的申请）。
func (s *Server) reviewRequest(w http.ResponseWriter, r *http.Request, approve bool, scope string) {
	id := auth.FromContext(r.Context())
	rid, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "缺少 id")
		return
	}
	ar, err := s.st.GetAccountRequest(r.Context(), rid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if ar == nil {
		writeErr(w, 404, "申请不存在")
		return
	}
	if scope == "vendor" {
		if !id.IsVendorAdmin() || ar.Org != "vendor" || ar.VendorID != id.VendorID {
			writeErr(w, 403, "无权审批该申请")
			return
		}
	}
	rejectReason := ""
	if !approve {
		var in struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		rejectReason = strings.TrimSpace(in.Reason)
		if rejectReason == "" {
			writeErr(w, 400, "驳回需填写原因")
			return
		}
	}
	out, err := s.st.ReviewAccountRequest(r.Context(), rid, id.Username, approve, rejectReason)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	action := "approve"
	if !approve {
		action = "reject"
	}
	s.st.Audit(r.Context(), id.Username, action, "account_request", rid,
		map[string]any{"username": ar.Username, "org": ar.Org, "role": ar.Role, "reason": rejectReason})
	writeJSON(w, 200, out)
}

// ---------- 供应商管理员：本方 dev/test 账号 ----------

func (s *Server) vendorListUsers(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.IsVendorAdmin() {
		writeErr(w, 403, "需要供应商管理员权限")
		return
	}
	out, err := s.st.ListUsers(r.Context(), id.VendorID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) vendorCreateUser(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.IsVendorAdmin() {
		writeErr(w, 403, "需要供应商管理员权限")
		return
	}
	var in struct {
		Username string `json:"username"`
		Role     string `json:"role"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	// 供应商管理员只能建本方 dev/test（vendor_id 强制=自己）
	if in.Role != "dev" && in.Role != "test" {
		writeErr(w, 400, "只能创建 dev/test 角色账号")
		return
	}
	tempPw := ""
	if in.Password == "" {
		tempPw = genTempPassword()
		in.Password = tempPw
	} else if len(in.Password) < 8 {
		writeErr(w, 400, "密码至少 8 位")
		return
	}
	// 改密标记语义同 adminCreateUser：自动临时密码强制首登改密；指定初始密码仅提示建议改密
	u, err := s.createUserChecked(w, r, id.Username, store.DBUser{
		Username: in.Username, Org: "vendor", VendorID: id.VendorID, Role: in.Role,
		MustChangePw: tempPw != "", SuggestChangePw: tempPw == "",
	}, in.Password)
	if err != nil {
		return
	}
	s.st.Audit(r.Context(), id.Username, "create", "user", u.ID, map[string]any{"username": u.Username, "org": u.Org, "role": u.Role, "vendor_id": u.VendorID})
	writeJSON(w, 201, map[string]any{"user": u, "temp_password": tempPw})
}

func (s *Server) vendorUpdateUser(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if !id.IsVendorAdmin() {
		writeErr(w, 403, "需要供应商管理员权限")
		return
	}
	s.updateUserCommon(w, r, id, id.VendorID)
}

// ---------- 自助申请（免登录，IP 限流） ----------

// ipRateLimiter 简单内存限流：每 IP 每窗口 limit 次。
type ipRateLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *ipRateLimiter) allow(ip string, limit int, window time.Duration) bool {
	now := time.Now()
	cut := now.Add(-window)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	kept := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		l.hits[ip] = kept
		return false
	}
	l.hits[ip] = append(kept, now)
	return true
}

var applyLimiter, applyStatusLimiter ipRateLimiter

// applyAccount POST /api/auth/apply（免登录）：填 用户名(=姓名)/组织 ID(数字)/角色(dev|test)/理由/自填密码(≥8)。name 字段已废弃（2026-10-16 起用户名即姓名），传了也只存申请记录。
// 组织 ID：0=我方；其余=供应商数字组织 ID（vendors.seq；不存在或已删除→模糊拒绝不回显）。
func (s *Server) applyAccount(w http.ResponseWriter, r *http.Request) {
	// 限流按真实客户端 IP（clientIP 读 X-Forwarded-For，nginx 反代下不退化为全站共享桶）
	if !applyLimiter.allow(clientIP(r), 5, time.Hour) {
		writeErr(w, 429, "提交过于频繁，请稍后再试")
		return
	}
	var in struct {
		Username string `json:"username"`
		Name     string `json:"name"`
		OrgID    string `json:"org_id"`
		Role     string `json:"role"`
		Reason   string `json:"reason"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "请求体格式错误")
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	in.OrgID = strings.TrimSpace(in.OrgID)
	if in.Username == "" {
		writeErr(w, 400, "用户名不能为空")
		return
	}
	if in.Role != "dev" && in.Role != "test" {
		writeErr(w, 400, "申请角色仅开放 dev/test")
		return
	}
	if len(in.Password) < 8 {
		writeErr(w, 400, "密码至少 8 位")
		return
	}
	// 组织解析（不回显组织信息：无效组织与校验失败同样话术）
	org, vendorID := "", ""
	if in.OrgID == store.OursOrgCode {
		org = "ours"
	} else if seq, err := strconv.Atoi(in.OrgID); err == nil && seq > 0 {
		if v, err := s.st.GetVendorBySeq(r.Context(), seq); err == nil && v != nil {
			org, vendorID = "vendor", v.ID
		}
	}
	if org == "" {
		writeErr(w, 400, "申请未受理：请核对组织 ID 与申请信息")
		return
	}
	hash, err := store.HashPassword(in.Password)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	code := genQueryCode()
	rid, err := s.st.CreateAccountRequest(r.Context(), store.AccountRequest{
		Username: in.Username, Name: in.Name, Org: org, VendorID: vendorID,
		Role: in.Role, Reason: in.Reason, PasswordHash: hash, QueryCode: code,
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.st.Audit(r.Context(), in.Username, "apply", "account_request", rid, map[string]any{"username": in.Username, "org": org, "role": in.Role})
	// 查询码仅此一次返回，申请人凭「用户名+查询码」查状态
	writeJSON(w, 201, map[string]any{"status": "pending", "query_code": code})
}

// applyStatus GET /api/auth/apply/status?username=&code=（免登录，独立限流 10 次/小时）：查申请状态。
func (s *Server) applyStatus(w http.ResponseWriter, r *http.Request) {
	if !applyStatusLimiter.allow(clientIP(r), 10, time.Hour) {
		writeErr(w, 429, "查询过于频繁，请稍后再试")
		return
	}
	ar, err := s.st.FindAccountRequest(r.Context(),
		strings.TrimSpace(r.URL.Query().Get("username")), strings.TrimSpace(r.URL.Query().Get("code")))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if ar == nil {
		writeErr(w, 404, "未查询到申请记录（请核对用户名与查询码）")
		return
	}
	writeJSON(w, 200, map[string]any{
		"username":      ar.Username,
		"status":        ar.Status,
		"reject_reason": ar.RejectReason,
		"created_at":    ar.CreatedAt,
		"reviewed_at":   ar.ReviewedAt,
	})
}

// ---------- 随机串 ----------

// genTempPassword 临时密码（12 位无歧义字符，重置/建号用，展示一次后强制首登改密）。
func genTempPassword() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	return randString(alphabet, 12)
}

// genQueryCode 申请查询码（10 位无歧义字符）。
func genQueryCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	return randString(alphabet, 10)
}

func randString(alphabet string, n int) string {
	var b strings.Builder
	b.Grow(n)
	max := big.NewInt(int64(len(alphabet)))
	for b.Len() < n {
		x, err := rand.Int(rand.Reader, max)
		if err != nil {
			continue
		}
		b.WriteByte(alphabet[x.Int64()])
	}
	return b.String()
}
