// 人员别名映射（todo/20260909.md 方案）：GitCode login / git author → 平台用户名。
// 映射入库在线可配（admin 界面），不回填历史；无映射时展示/统计行为与现状一致。
package store

import (
	"context"
	"database/sql"
	"strings"
)

// UserAlias 一条人员映射。
type UserAlias struct {
	ID               string `json:"id"`
	PlatformUsername string `json:"platform_username"` // 平台用户名（config users 的中文名）
	GitcodeLogin     string `json:"gitcode_login"`     // GitCode 登录名（PR 作者口径）
	GitAuthor        string `json:"git_author"`        // git author name/email（commit 口径，可选）
	Note             string `json:"note"`
	Org              string `json:"org"`       // ours=我方人员 / vendor=供应商人员（权限 G1 归属列）
	VendorID         string `json:"vendor_id"` // org=vendor 时归属的供应商公司
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
}

const aliasCols = `id,platform_username,COALESCE(gitcode_login,''),COALESCE(git_author,''),COALESCE(note,''),
	COALESCE(org,'ours'),COALESCE(vendor_id,''),created_at,updated_at`

func scanAlias(sc interface{ Scan(...any) error }) (UserAlias, error) {
	var a UserAlias
	err := sc.Scan(&a.ID, &a.PlatformUsername, &a.GitcodeLogin, &a.GitAuthor, &a.Note,
		&a.Org, &a.VendorID, &a.CreatedAt, &a.UpdatedAt)
	return a, err
}

// ListUserAliases 全量映射（内部引擎/我方视角用）。
func (s *Store) ListUserAliases(ctx context.Context) ([]UserAlias, error) {
	return s.ListUserAliasesScoped(ctx, "")
}

// ListUserAliasesScoped 人员名册读取口径（权限设计 §10）：
// vendorID 空=全表（我方账号）；非空=「我方人员 ∪ 该供应商人员」（供应商账号，别家不可见）。
func (s *Store) ListUserAliasesScoped(ctx context.Context, vendorID string) ([]UserAlias, error) {
	q := `SELECT ` + aliasCols + ` FROM user_aliases WHERE deleted_at IS NULL`
	args := []any{}
	if vendorID != "" {
		q += ` AND (org='ours' OR vendor_id=?)`
		args = append(args, vendorID)
	}
	q += ` ORDER BY platform_username`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserAlias{}
	for rows.Next() {
		a, err := scanAlias(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetUserAlias 按 id 查单条（归属校验用；不存在返回 nil,nil）。
func (s *Store) GetUserAlias(ctx context.Context, id string) (*UserAlias, error) {
	a, err := scanAlias(s.DB.QueryRowContext(ctx,
		`SELECT `+aliasCols+` FROM user_aliases WHERE id=? AND deleted_at IS NULL`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// VendorAliasKeys 该供应商人员名册的全部匹配键（gitcode_login + git_author，小写）。
// 修复/PR 白名单按库归属取并集用（权限设计 §10：已分配库=供应商名册 ∪ 我方名册）。
func (s *Store) VendorAliasKeys(ctx context.Context, vendorID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT COALESCE(gitcode_login,''), COALESCE(git_author,''), platform_username
		FROM user_aliases WHERE deleted_at IS NULL AND org='vendor' AND vendor_id=?`, vendorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var login, git, uname string
		if err := rows.Scan(&login, &git, &uname); err != nil {
			return nil, err
		}
		if login = strings.ToLower(strings.TrimSpace(login)); login != "" {
			out = append(out, login)
		}
		if git = strings.ToLower(strings.TrimSpace(git)); git != "" {
			out = append(out, git)
		}
		// gitcode 新账号的 PR user.login 可能是中文名（与平台用户名一致），一并入匹配键
		if uname = strings.ToLower(strings.TrimSpace(uname)); uname != "" {
			out = append(out, uname)
		}
	}
	return out, rows.Err()
}

// CreateUserAlias 新增映射（login/git_author 至少填一个；唯一冲突报错）。
// 归属：a.Org='vendor' 时须带 a.VendorID（供应商管理员建本方人员）；默认我方人员。
func (s *Store) CreateUserAlias(ctx context.Context, a UserAlias) (string, error) {
	if strings.TrimSpace(a.PlatformUsername) == "" {
		return "", errAlias("平台用户名不能为空")
	}
	if strings.TrimSpace(a.GitcodeLogin) == "" && strings.TrimSpace(a.GitAuthor) == "" {
		return "", errAlias("GitCode 登录名 / git author 至少填一个")
	}
	org := a.Org
	if org != "vendor" {
		org, a.VendorID = "ours", ""
	} else if strings.TrimSpace(a.VendorID) == "" {
		return "", errAlias("供应商人员必须指定归属公司")
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO user_aliases(id,platform_username,gitcode_login,git_author,note,org,vendor_id) VALUES(?,?,?,?,?,?,?)`,
		id, strings.TrimSpace(a.PlatformUsername), nz(strings.TrimSpace(a.GitcodeLogin)), nz(strings.TrimSpace(a.GitAuthor)),
		nz(strings.TrimSpace(a.Note)), org, nz(strings.TrimSpace(a.VendorID))); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return "", errAlias("该 GitCode 登录名或 git author 已有映射")
		}
		return "", err
	}
	return id, nil
}

// UpdateUserAlias 改映射（空串=清空该列）。
func (s *Store) UpdateUserAlias(ctx context.Context, a UserAlias) (bool, error) {
	if strings.TrimSpace(a.PlatformUsername) == "" {
		return false, errAlias("平台用户名不能为空")
	}
	res, err := s.DB.ExecContext(ctx, `
		UPDATE user_aliases SET platform_username=?,gitcode_login=?,git_author=?,note=? WHERE id=? AND deleted_at IS NULL`,
		strings.TrimSpace(a.PlatformUsername), nz(strings.TrimSpace(a.GitcodeLogin)), nz(strings.TrimSpace(a.GitAuthor)), nz(strings.TrimSpace(a.Note)), a.ID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return false, errAlias("该 GitCode 登录名或 git author 已有映射")
		}
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteUserAlias 软删映射。
func (s *Store) DeleteUserAlias(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE user_aliases SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AliasMaps 两张映射表（小写归一化 key）：login→平台名、git author→平台名。
func (s *Store) AliasMaps(ctx context.Context) (byLogin, byGitAuthor map[string]string, err error) {
	list, err := s.ListUserAliases(ctx)
	if err != nil {
		return nil, nil, err
	}
	byLogin, byGitAuthor = map[string]string{}, map[string]string{}
	for _, a := range list {
		if a.GitcodeLogin != "" {
			byLogin[strings.ToLower(a.GitcodeLogin)] = a.PlatformUsername
		}
		if a.GitAuthor != "" {
			byGitAuthor[strings.ToLower(a.GitAuthor)] = a.PlatformUsername
		}
	}
	return byLogin, byGitAuthor, nil
}

type errAlias string

func (e errAlias) Error() string { return string(e) }

// AliasUserByKeys 全部映射的「匹配键（login/git_author/平台用户名，小写）→ 平台用户名」表
//（PR 归属判定的作者→责任人信号用；含双方阵营，人员归属判断只看同名责任人）。
func (s *Store) AliasUserByKeys(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT platform_username, COALESCE(gitcode_login,''), COALESCE(git_author,'') FROM user_aliases WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var u, l, g string
		if err := rows.Scan(&u, &l, &g); err != nil {
			return nil, err
		}
		for _, k := range []string{l, g, u} {
			if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
				if _, ok := out[k]; !ok {
					out[k] = u
				}
			}
		}
	}
	return out, rows.Err()
}
