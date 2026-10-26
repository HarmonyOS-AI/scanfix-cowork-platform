// 权限体系 G1 账号体系（docs/permissions-design.md §4-§6）：
// DB users 为主账号源（config.json users 仅在 users 表为空时作启动种子）；
// vendors 供应商公司（seq=数字组织 ID，申请页用）；account_requests 自助申请+审批。
package store

import (
	"context"
	"database/sql"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// OursOrgCode 我方的固定数字组织 ID（申请页填「组织 ID」用；供应商的组织 ID 是 vendors.seq）。
const OursOrgCode = "0"

// DBUser 一个登录账号。
type DBUser struct {
	ID              string `json:"id"`
	Username        string `json:"username"`
	PasswordHash    string `json:"-"`
	Org             string `json:"org"` // ours | vendor
	VendorID        string `json:"vendor_id,omitempty"`
	VendorName      string `json:"vendor_name,omitempty"` // 列表联表带出
	Role            string `json:"role"`                  // admin|viewer|dev|test|vendor_admin
	MustChangePw    bool   `json:"must_change_pw"`
	SuggestChangePw bool   `json:"suggest_change_pw"`
	CreatedBy       string `json:"created_by"`
	CreatedAt       int64  `json:"created_at"`
	DisabledAt      *int64 `json:"disabled_at,omitempty"`
}

// ValidOrgRole org×role 联动校验（应用层，DB CHECK 尽力而为同款规则）：
// admin/viewer 仅我方；vendor_admin 仅供应商；dev/test 两阵营皆可。
func ValidOrgRole(org, role string) bool {
	switch role {
	case "admin", "viewer":
		return org == "ours"
	case "vendor_admin":
		return org == "vendor"
	case "dev", "test":
		return org == "ours" || org == "vendor"
	}
	return false
}

// CountUsers 存活账号数（启动种子/空库守卫用）。
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE deleted_at IS NULL`).Scan(&n)
	return n, err
}

// GetUserByUsername 按用户名查账号（含停用；不存在返回 nil,nil）。
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*DBUser, error) {
	var u DBUser
	var vendorID sql.NullString
	var mustChange, suggestChange int
	err := s.DB.QueryRowContext(ctx, `
		SELECT id,username,password_hash,org,vendor_id,role,must_change_pw,suggest_change_pw,COALESCE(created_by,''),created_at,disabled_at
		FROM users WHERE username=? AND deleted_at IS NULL`, username).
		Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Org, &vendorID, &u.Role, &mustChange, &suggestChange, &u.CreatedBy, &u.CreatedAt, &u.DisabledAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.VendorID = vendorID.String
	u.MustChangePw = mustChange != 0
	u.SuggestChangePw = suggestChange != 0
	return &u, nil
}

// GetUserByID 按 id 查账号（不存在返回 nil,nil）。
func (s *Store) GetUserByID(ctx context.Context, id string) (*DBUser, error) {
	var u DBUser
	var vendorID sql.NullString
	var mustChange, suggestChange int
	err := s.DB.QueryRowContext(ctx, `
		SELECT u.id,u.username,u.password_hash,u.org,u.vendor_id,u.role,u.must_change_pw,u.suggest_change_pw,COALESCE(u.created_by,''),u.created_at,u.disabled_at,
		       COALESCE((SELECT v.name FROM vendors v WHERE v.id=u.vendor_id AND v.deleted_at IS NULL),'')
		FROM users u WHERE u.id=? AND u.deleted_at IS NULL`, id).
		Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Org, &vendorID, &u.Role, &mustChange, &suggestChange, &u.CreatedBy, &u.CreatedAt, &u.DisabledAt, &u.VendorName)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.VendorID = vendorID.String
	u.MustChangePw = mustChange != 0
	u.SuggestChangePw = suggestChange != 0 // 与 GetUserByUsername 同口径（此前按 id 取恒 false 的埋雷修正）
	return &u, nil
}

// ListUsers 账号列表。vendorID 非空时只列该供应商的 dev/test（供应商管理员视角）；否则全量（admin 视角）。
func (s *Store) ListUsers(ctx context.Context, vendorID string) ([]DBUser, error) {
	q := `
		SELECT u.id,u.username,u.org,COALESCE(u.vendor_id,''),u.role,u.must_change_pw,COALESCE(u.created_by,''),u.created_at,u.disabled_at,
		       COALESCE((SELECT v.name FROM vendors v WHERE v.id=u.vendor_id AND v.deleted_at IS NULL),'')
		FROM users u WHERE u.deleted_at IS NULL`
	args := []any{}
	if vendorID != "" {
		q += ` AND u.vendor_id=? AND u.role IN ('dev','test')`
		args = append(args, vendorID)
	}
	q += ` ORDER BY u.org, u.created_at`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DBUser{}
	for rows.Next() {
		var u DBUser
		var mustChange int
		if err := rows.Scan(&u.ID, &u.Username, &u.Org, &u.VendorID, &u.Role, &mustChange, &u.CreatedBy, &u.CreatedAt, &u.DisabledAt, &u.VendorName); err != nil {
			return nil, err
		}
		u.MustChangePw = mustChange != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

// CreateUser 建账号（passwordHash 已是 bcrypt；应用层 org×role 校验 + 唯一冲突友好报错）。
func (s *Store) CreateUser(ctx context.Context, u DBUser, createdBy string) (string, error) {
	u.Username = strings.TrimSpace(u.Username)
	if u.Username == "" {
		return "", errUser("用户名不能为空")
	}
	if !ValidOrgRole(u.Org, u.Role) {
		return "", errUser("角色与阵营不匹配")
	}
	if u.Org == "vendor" && strings.TrimSpace(u.VendorID) == "" {
		return "", errUser("供应商账号必须指定供应商公司")
	}
	if u.Org == "ours" {
		u.VendorID = ""
	}
	if u.PasswordHash == "" {
		return "", errUser("密码哈希不能为空")
	}
	id := newID()
	mustChange := 0
	if u.MustChangePw {
		mustChange = 1
	}
	suggestChange := 0
	if u.SuggestChangePw {
		suggestChange = 1
	}
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO users(id,username,password_hash,org,vendor_id,role,must_change_pw,suggest_change_pw,created_by)
		VALUES(?,?,?,?,?,?,?,?,?)`,
		id, u.Username, u.PasswordHash, u.Org, nz(u.VendorID), u.Role, mustChange, suggestChange, nz(createdBy)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", errUser("用户名已存在")
		}
		return "", err
	}
	return id, nil
}

// ChangeUserRole 改角色（org 不变，重过联动校验）。
func (s *Store) ChangeUserRole(ctx context.Context, id, role string) (bool, error) {
	u, err := s.GetUserByID(ctx, id)
	if err != nil {
		return false, err
	}
	if u == nil {
		return false, nil
	}
	if !ValidOrgRole(u.Org, role) {
		return false, errUser("角色与阵营不匹配")
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE users SET role=? WHERE id=? AND deleted_at IS NULL`, role, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetUserDisabled 停用/启用账号（停用即拒登；会话每请求回查即时失效）。
func (s *Store) SetUserDisabled(ctx context.Context, id string, disabled bool) (bool, error) {
	var res sql.Result
	var err error
	if disabled {
		res, err = s.DB.ExecContext(ctx,
			`UPDATE users SET disabled_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL AND disabled_at IS NULL`, id)
	} else {
		res, err = s.DB.ExecContext(ctx,
			`UPDATE users SET disabled_at=NULL WHERE id=? AND deleted_at IS NULL AND disabled_at IS NOT NULL`, id)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetUserPassword 重置/修改密码（hash 已是 bcrypt；mustChange=是否首登强制改密）。
func (s *Store) SetUserPassword(ctx context.Context, id, hash string, mustChange bool) (bool, error) {
	mc := 0
	if mustChange {
		mc = 1
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE users SET password_hash=?,must_change_pw=?,suggest_change_pw=0 WHERE id=? AND deleted_at IS NULL`, hash, mc, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// HashPassword bcrypt 哈希（默认 cost 10）。
func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	return string(b), err
}

// CheckPassword bcrypt 校验。
func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

// ---------- Vendor ----------

// Vendor 一个供应商公司。
type Vendor struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Seq       int    `json:"seq"` // 数字组织 ID（申请页填）
	CreatedBy string `json:"created_by"`
	CreatedAt int64  `json:"created_at"`
}

// ListVendors 供应商公司列表（未删除）。
func (s *Store) ListVendors(ctx context.Context) ([]Vendor, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id,name,seq,COALESCE(created_by,''),created_at FROM vendors WHERE deleted_at IS NULL ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Vendor{}
	for rows.Next() {
		var v Vendor
		if err := rows.Scan(&v.ID, &v.Name, &v.Seq, &v.CreatedBy, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetVendor 按 id 查（不存在返回 nil,nil）。
func (s *Store) GetVendor(ctx context.Context, id string) (*Vendor, error) {
	var v Vendor
	err := s.DB.QueryRowContext(ctx,
		`SELECT id,name,seq,COALESCE(created_by,''),created_at FROM vendors WHERE id=? AND deleted_at IS NULL`, id).
		Scan(&v.ID, &v.Name, &v.Seq, &v.CreatedBy, &v.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// GetVendorBySeq 按数字组织 ID 查（申请页用；不存在/已删除返回 nil,nil）。
func (s *Store) GetVendorBySeq(ctx context.Context, seq int) (*Vendor, error) {
	var v Vendor
	err := s.DB.QueryRowContext(ctx,
		`SELECT id,name,seq,COALESCE(created_by,''),created_at FROM vendors WHERE seq=? AND deleted_at IS NULL`, seq).
		Scan(&v.ID, &v.Name, &v.Seq, &v.CreatedBy, &v.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// CreateVendor 建供应商公司（seq 递增分配）。
func (s *Store) CreateVendor(ctx context.Context, name, createdBy string) (*Vendor, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errUser("公司名称不能为空")
	}
	var maxSeq int
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM vendors`).Scan(&maxSeq); err != nil {
		return nil, err
	}
	v := &Vendor{ID: newID(), Name: name, Seq: maxSeq + 1, CreatedBy: createdBy}
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO vendors(id,name,seq,created_by) VALUES(?,?,?,?)`, v.ID, v.Name, v.Seq, nz(createdBy)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errUser("公司名称已存在")
		}
		return nil, err
	}
	return v, nil
}

// UpdateVendor 改供应商公司名。
func (s *Store) UpdateVendor(ctx context.Context, id, name string) (*Vendor, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errUser("公司名称不能为空")
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE vendors SET name=? WHERE id=? AND deleted_at IS NULL`, name, id); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errUser("公司名称已存在")
		}
		return nil, err
	}
	return s.GetVendor(ctx, id)
}

// DeleteVendor 软删供应商公司（守卫：名下有存活库或存活账号时拒绝，先收回库/停用账号）。
func (s *Store) DeleteVendor(ctx context.Context, id string) error {
	var n int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM libraries WHERE vendor_id=? AND deleted_at IS NULL`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errUser("该供应商名下仍有已分配的库，请先收回")
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE vendor_id=? AND deleted_at IS NULL`, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errUser("该供应商名下仍有账号，请先删除/停用其账号")
	}
	_, err := s.DB.ExecContext(ctx,
		`UPDATE vendors SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
	return err
}

// ---------- 账号申请 ----------

// AccountRequest 一条账号申请。
type AccountRequest struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	Name         string `json:"name"`
	Org          string `json:"org"`
	VendorID     string `json:"vendor_id,omitempty"`
	VendorName   string `json:"vendor_name,omitempty"`
	Role         string `json:"role"`
	Reason       string `json:"reason"`
	PasswordHash string `json:"-"`
	QueryCode    string `json:"-"`
	Status       string `json:"status"` // pending|approved|rejected
	Reviewer     string `json:"reviewer,omitempty"`
	ReviewedAt   *int64 `json:"reviewed_at,omitempty"`
	RejectReason string `json:"reject_reason,omitempty"`
	CreatedAt    int64  `json:"created_at"`
}

// CreateAccountRequest 提交申请（用户名在 users 与 pending 申请中均须唯一）。
func (s *Store) CreateAccountRequest(ctx context.Context, ar AccountRequest) (string, error) {
	ar.Username = strings.TrimSpace(ar.Username)
	if ar.Username == "" {
		return "", errUser("用户名不能为空")
	}
	if ar.Role != "dev" && ar.Role != "test" {
		return "", errUser("申请角色仅开放 dev/test")
	}
	if u, err := s.GetUserByUsername(ctx, ar.Username); err != nil {
		return "", err
	} else if u != nil {
		return "", errUser("用户名已被占用")
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO account_requests(id,username,name,org,vendor_id,role,reason,password_hash,query_code)
		VALUES(?,?,?,?,?,?,?,?,?)`,
		id, ar.Username, nz(strings.TrimSpace(ar.Name)), ar.Org, nz(ar.VendorID), ar.Role,
		nz(strings.TrimSpace(ar.Reason)), ar.PasswordHash, ar.QueryCode); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", errUser("该用户名已有待审批的申请")
		}
		return "", err
	}
	return id, nil
}

// GetAccountRequest 按 id 查（不存在返回 nil,nil）。
func (s *Store) GetAccountRequest(ctx context.Context, id string) (*AccountRequest, error) {
	var ar AccountRequest
	var vendorID, name, reason, rejectReason sql.NullString
	err := s.DB.QueryRowContext(ctx, `
		SELECT r.id,r.username,COALESCE(r.name,''),r.org,COALESCE(r.vendor_id,''),r.role,COALESCE(r.reason,''),
		       r.password_hash,r.query_code,r.status,COALESCE(r.reviewer,''),r.reviewed_at,COALESCE(r.reject_reason,''),r.created_at,
		       COALESCE((SELECT v.name FROM vendors v WHERE v.id=r.vendor_id AND v.deleted_at IS NULL),'')
		FROM account_requests r WHERE r.id=?`, id).
		Scan(&ar.ID, &ar.Username, &name, &ar.Org, &vendorID, &ar.Role, &reason,
			&ar.PasswordHash, &ar.QueryCode, &ar.Status, &ar.Reviewer, &ar.ReviewedAt, &rejectReason, &ar.CreatedAt, &ar.VendorName)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ar.Name, ar.VendorID, ar.Reason, ar.RejectReason = name.String, vendorID.String, reason.String, rejectReason.String
	return &ar, nil
}

// ListAccountRequests 申请列表。vendorID="ours" 列我方申请；非空列该供应商申请；空串列全部（admin 总览）。
func (s *Store) ListAccountRequests(ctx context.Context, vendorID string) ([]AccountRequest, error) {
	q := `
		SELECT r.id,r.username,COALESCE(r.name,''),r.org,COALESCE(r.vendor_id,''),r.role,COALESCE(r.reason,''),
		       r.status,COALESCE(r.reviewer,''),r.reviewed_at,COALESCE(r.reject_reason,''),r.created_at,
		       COALESCE((SELECT v.name FROM vendors v WHERE v.id=r.vendor_id AND v.deleted_at IS NULL),'')
		FROM account_requests r`
	args := []any{}
	switch vendorID {
	case "ours":
		q += ` WHERE r.org='ours'`
	case "":
	default:
		q += ` WHERE r.vendor_id=?`
		args = append(args, vendorID)
	}
	q += ` ORDER BY (r.status='pending') DESC, r.created_at DESC`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccountRequest{}
	for rows.Next() {
		var ar AccountRequest
		if err := rows.Scan(&ar.ID, &ar.Username, &ar.Name, &ar.Org, &ar.VendorID, &ar.Role, &ar.Reason,
			&ar.Status, &ar.Reviewer, &ar.ReviewedAt, &ar.RejectReason, &ar.CreatedAt, &ar.VendorName); err != nil {
			return nil, err
		}
		out = append(out, ar)
	}
	return out, rows.Err()
}

// FindAccountRequest 凭 用户名+查询码 查申请（申请人自助查状态；不匹配返回 nil,nil）。
func (s *Store) FindAccountRequest(ctx context.Context, username, code string) (*AccountRequest, error) {
	var ar AccountRequest
	var vendorID, name, reason, rejectReason sql.NullString
	err := s.DB.QueryRowContext(ctx, `
		SELECT r.id,r.username,COALESCE(r.name,''),r.org,COALESCE(r.vendor_id,''),r.role,COALESCE(r.reason,''),
		       r.status,COALESCE(r.reviewer,''),r.reviewed_at,COALESCE(r.reject_reason,''),r.created_at,
		       COALESCE((SELECT v.name FROM vendors v WHERE v.id=r.vendor_id AND v.deleted_at IS NULL),'')
		FROM account_requests r WHERE r.username=? AND r.query_code=?`, username, code).
		Scan(&ar.ID, &ar.Username, &name, &ar.Org, &vendorID, &ar.Role, &ar.Reason,
			&ar.Status, &ar.Reviewer, &ar.ReviewedAt, &rejectReason, &ar.CreatedAt, &ar.VendorName)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ar.Name, ar.VendorID, ar.Reason, ar.RejectReason = name.String, vendorID.String, reason.String, rejectReason.String
	return &ar, nil
}

// ReviewAccountRequest 审批（approve=true 通过 / false 驳回）。
// 通过时写 users（自填密码哈希直接生效，must_change_pw=0）。并发/重复审批只赢一次。
func (s *Store) ReviewAccountRequest(ctx context.Context, id, reviewer string, approve bool, rejectReason string) (*AccountRequest, error) {
	ar, err := s.GetAccountRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	if ar == nil {
		return nil, nil
	}
	if ar.Status != "pending" {
		return nil, errUser("该申请已审批过")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	status := "approved"
	if !approve {
		status = "rejected"
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE account_requests SET status=?,reviewer=?,reviewed_at=strftime('%s','now'),reject_reason=? WHERE id=? AND status='pending'`,
		status, reviewer, nz(rejectReason), id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errUser("该申请已审批过")
	}
	if approve {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO users(id,username,password_hash,org,vendor_id,role,must_change_pw,created_by)
			VALUES(?,?,?,?,?,?,0,?)`,
			newID(), ar.Username, ar.PasswordHash, ar.Org, nz(ar.VendorID), ar.Role, nz("审批:"+reviewer)); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return nil, errUser("用户名已被占用，无法通过（可驳回）")
			}
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetAccountRequest(ctx, id)
}

// CountPendingRequests pending 申请数（审批入口角标）。vendorID="ours" 我方 / 非空某供应商 / 空全部。
func (s *Store) CountPendingRequests(ctx context.Context, vendorID string) (int, error) {
	q := `SELECT COUNT(*) FROM account_requests WHERE status='pending'`
	args := []any{}
	switch vendorID {
	case "ours":
		q += ` AND org='ours'`
	case "":
	default:
		q += ` AND vendor_id=?`
		args = append(args, vendorID)
	}
	var n int
	err := s.DB.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// ResolveLoginAlias 登录输入兼容解析：输入不是现存用户名时，查最近一条已通过的申请记录
// 做 用户名↔姓名 双向解析（改名兼容：demo_user→管示例 后，两个输入都解析到 管示例）。
// 解析不出或候选账号不存在时原样返回 input（走正常「用户名或密码错误」）。
func (s *Store) ResolveLoginAlias(ctx context.Context, input string) (string, error) {
	u, err := s.GetUserByUsername(ctx, input)
	if err != nil {
		return "", err
	}
	if u != nil {
		return input, nil
	}
	var cand string
	// 申请用户名=input → 姓名（旧拼音用户名改名后仍可用旧名登录）
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(name,'') FROM account_requests WHERE username=? AND status='approved' ORDER BY created_at DESC LIMIT 1`, input).Scan(&cand)
	if cand == "" {
		// 姓名=input → 申请用户名（申请时分开填了姓名与拼音用户名的存量账号）
		_ = s.DB.QueryRowContext(ctx,
			`SELECT username FROM account_requests WHERE name=? AND status='approved' ORDER BY created_at DESC LIMIT 1`, input).Scan(&cand)
	}
	if cand == "" || cand == input {
		return input, nil
	}
	u2, err := s.GetUserByUsername(ctx, cand)
	if err != nil || u2 == nil {
		return input, nil
	}
	return cand, nil
}

// UserDisplayName 展示用姓名：最近一条已通过申请里的 name；与用户名相同或查不到返回空串（前端不重复展示）。
func (s *Store) UserDisplayName(ctx context.Context, username string) string {
	var name string
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(name,'') FROM account_requests WHERE username=? AND status='approved' AND name<>'' ORDER BY created_at DESC LIMIT 1`, username).Scan(&name)
	if name == username {
		return ""
	}
	return name
}

type errUser string

func (e errUser) Error() string { return string(e) }
