// 平台级键值设置（app_settings）：问题类型枚举等 admin 在线配置。
// 未配置时返回内置默认值，行为与硬编码时期一致（向后兼容）。
package store

import (
	"context"
	"encoding/json"
	"strings"
)

// DefaultDevProblemTypes 内置默认问题类型枚举（未配置时的兜底，与历史硬编码一致）。
var DefaultDevProblemTypes = []string{"崩溃", "功能异常", "性能", "兼容性"}

const settingProblemTypes = "dev_problem_types"

// GetProblemTypes 问题类型枚举（app_settings 配置优先，缺省内置默认）。
func (s *Store) GetProblemTypes(ctx context.Context) ([]string, error) {
	var v string
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(value,'') FROM app_settings WHERE key=?`, settingProblemTypes).Scan(&v)
	if err != nil { // 含 sql.ErrNoRows
		out := append([]string{}, DefaultDevProblemTypes...)
		return out, nil
	}
	var arr []string
	if json.Unmarshal([]byte(v), &arr) != nil || len(arr) == 0 {
		out := append([]string{}, DefaultDevProblemTypes...)
		return out, nil
	}
	return arr, nil
}

// SetProblemTypes 写问题类型枚举（admin；去空去重保序）。
func (s *Store) SetProblemTypes(ctx context.Context, types []string) error {
	clean := []string{}
	seen := map[string]bool{}
	for _, t := range types {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		clean = append(clean, t)
	}
	if len(clean) == 0 {
		return errAlias("至少保留一个问题类型")
	}
	b, _ := json.Marshal(clean)
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO app_settings(key,value,updated_at) VALUES(?,?,strftime('%s','now'))
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
		settingProblemTypes, string(b))
	return err
}
