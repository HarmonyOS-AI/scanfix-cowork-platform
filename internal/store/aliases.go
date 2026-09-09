// 人员别名映射（todo/20260909.md 方案）：GitCode login / git author → 平台用户名。
// 映射入库在线可配（admin 界面），不回填历史；无映射时展示/统计行为与现状一致。
package store

import (
	"context"
	"strings"
)

// UserAlias 一条人员映射。
type UserAlias struct {
	ID               string `json:"id"`
	PlatformUsername string `json:"platform_username"` // 平台用户名（config users 的中文名）
	GitcodeLogin     string `json:"gitcode_login"`     // GitCode 登录名（PR 作者口径）
	GitAuthor        string `json:"git_author"`        // git author name/email（commit 口径，可选）
	Note             string `json:"note"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
}

// ListUserAliases 全量映射（登录即可读，前端展示名解析用）。
func (s *Store) ListUserAliases(ctx context.Context) ([]UserAlias, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id,platform_username,COALESCE(gitcode_login,''),COALESCE(git_author,''),COALESCE(note,''),created_at,updated_at
		FROM user_aliases WHERE deleted_at IS NULL ORDER BY platform_username`, )
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserAlias{}
	for rows.Next() {
		var a UserAlias
		if err := rows.Scan(&a.ID, &a.PlatformUsername, &a.GitcodeLogin, &a.GitAuthor, &a.Note, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateUserAlias 新增映射（login/git_author 至少填一个；唯一冲突报错）。
func (s *Store) CreateUserAlias(ctx context.Context, a UserAlias) (string, error) {
	if strings.TrimSpace(a.PlatformUsername) == "" {
		return "", errAlias("平台用户名不能为空")
	}
	if strings.TrimSpace(a.GitcodeLogin) == "" && strings.TrimSpace(a.GitAuthor) == "" {
		return "", errAlias("GitCode 登录名 / git author 至少填一个")
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO user_aliases(id,platform_username,gitcode_login,git_author,note) VALUES(?,?,?,?,?)`,
		id, strings.TrimSpace(a.PlatformUsername), nz(strings.TrimSpace(a.GitcodeLogin)), nz(strings.TrimSpace(a.GitAuthor)), nz(strings.TrimSpace(a.Note))); err != nil {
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
