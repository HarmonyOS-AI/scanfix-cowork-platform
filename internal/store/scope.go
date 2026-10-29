// 权限 G2-G4 的 store 侧支撑：可见库集合（LibScope）、对象→库归属解析、库写门数据助手。
// 设计：docs/permissions-design.md §8（三层执行架构 + 可见集契约）。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// LibScope 可见库集合（权限 G4 §8 契约，防 fail-open）：
// Scoped=false（我方/内部引擎）→ 不加条件；Scoped=true（供应商）→ 限定 IDs，
// 空集必须生成恒假条件（1=0）——「空」绝不等同「不过滤」。
type LibScope struct {
	IDs    []string
	Scoped bool
}

// SQL 生成 ` AND <col> IN (...)` / ` AND 1=0` / 空串，参数追加到 args。
func (sc LibScope) SQL(col string, args *[]any) string {
	if !sc.Scoped {
		return ""
	}
	if len(sc.IDs) == 0 {
		return ` AND 1=0`
	}
	ph := ""
	for i, id := range sc.IDs {
		if i > 0 {
			ph += ","
		}
		ph += "?"
		*args = append(*args, id)
	}
	return ` AND ` + col + ` IN (` + ph + `)`
}

// ---------- 对象 → 库归属解析（resolveScope/库写门用；"" = 对象不存在） ----------

// BatchLibraryID 批次 → 库。
func (s *Store) BatchLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx,
		`SELECT library_id FROM scan_batches WHERE id=? AND deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// FindingLibraryID 白盒问题 → 批次 → 库。
func (s *Store) FindingLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx, `
		SELECT b.library_id FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id
		WHERE f.id=? AND f.deleted_at IS NULL AND b.deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// FindingLibraryIDAny 白盒问题 → 批次 → 库（不过滤软删的变体）。
// 仅用于「解除已下架关联」这类需要对已软删对象放行的路径（unlinkCaseIssue）；
// 常规 scopeRead/写门仍走 FindingLibraryID（软删对象视为不存在）。
func (s *Store) FindingLibraryIDAny(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx, `
		SELECT b.library_id FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id
		WHERE f.id=? AND b.deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// CaseLibraryID 用例（demo/blackbox/graybox）→ 批次 → 库。
func (s *Store) CaseLibraryID(ctx context.Context, typ, id string) (string, error) {
	tbl, err := caseTable(typ)
	if err != nil {
		return "", err
	}
	var libID string
	err = s.DB.QueryRowContext(ctx, `
		SELECT b.library_id FROM `+tbl+` t JOIN scan_batches b ON b.id=t.batch_id
		WHERE t.id=? AND t.deleted_at IS NULL AND b.deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// GroupLibraryID 修复组 → 库（直挂 library_id）。
func (s *Store) GroupLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx,
		`SELECT library_id FROM fix_groups WHERE id=? AND deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// PRLibraryID 原库 PR → 库（直挂 library_id）。
func (s *Store) PRLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx,
		`SELECT library_id FROM upstream_prs WHERE id=? AND deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// SuiteCaseLibraryID 测试集用例 → 测试集 → 批次 → 库。
func (s *Store) SuiteCaseLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx, `
		SELECT b.library_id FROM test_suite_cases tc
		JOIN test_suites ts ON ts.id=tc.suite_id
		JOIN scan_batches b ON b.id=ts.batch_id
		WHERE tc.id=? AND tc.deleted_at IS NULL AND ts.deleted_at IS NULL AND b.deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// CommitLibraryID 修复 commit → 批次 → 库。
func (s *Store) CommitLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx, `
		SELECT b.library_id FROM fix_commits c JOIN scan_batches b ON b.id=c.batch_id
		WHERE c.id=? AND c.deleted_at IS NULL AND b.deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// TargetLibraryID fix_links 关联目标（四类条目）→ 库（多对象同库规则用）。
func (s *Store) TargetLibraryID(ctx context.Context, targetType, targetID string) (string, error) {
	switch targetType {
	case "whitebox_finding":
		return s.FindingLibraryID(ctx, targetID)
	case "whitebox_demo":
		return s.CaseLibraryID(ctx, "demo", targetID)
	case "blackbox_case":
		return s.CaseLibraryID(ctx, "blackbox", targetID)
	case "graybox_case":
		return s.CaseLibraryID(ctx, "graybox", targetID)
	}
	return "", nil
}

// LibraryVendorID 库的归属供应商（"" = 未分配我方直管 / 库不存在；found 区分二者）。
func (s *Store) LibraryVendorID(ctx context.Context, libraryID string) (vendorID string, found bool, err error) {
	var v sql.NullString
	err = s.DB.QueryRowContext(ctx,
		`SELECT vendor_id FROM libraries WHERE id=? AND deleted_at IS NULL`, libraryID).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v.String, true, nil
}

// LibraryOwners 读库的 dev_owner/test_owner（库级双责任人豁免用；库不存在返回空串,nil）。
func (s *Store) LibraryOwners(ctx context.Context, libraryID string) (devOwner, testOwner string, err error) {
	var dev, test sql.NullString
	err = s.DB.QueryRowContext(ctx,
		`SELECT dev_owner,test_owner FROM libraries WHERE id=? AND deleted_at IS NULL`, libraryID).Scan(&dev, &test)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return dev.String, test.String, nil
}

// DualOwnerLibraryIDs 该用户命中「库级双责任人豁免」的库 id 集（/api/auth/me 下发 dual_libs 用）：
// dev_owner 与 test_owner 相同（非空、trim 后相等）且等于 username 或姓名 name。
func (s *Store) DualOwnerLibraryIDs(ctx context.Context, username, name string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id FROM libraries
		WHERE deleted_at IS NULL
		  AND COALESCE(dev_owner,'')<>''
		  AND TRIM(dev_owner)=TRIM(test_owner)
		  AND (TRIM(dev_owner)=? OR TRIM(dev_owner)=?)`, username, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// LibraryVendorMap 全部存活库的 库id→归属供应商id（writable 行标记批量计算用；未分配映射为 ""）。
func (s *Store) LibraryVendorMap(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, COALESCE(vendor_id,'') FROM libraries WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// LibraryIDsByVendor 该供应商名下的存活库 id 集合（VisibleLibraryIDs 用）。
func (s *Store) LibraryIDsByVendor(ctx context.Context, vendorID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id FROM libraries WHERE vendor_id=? AND deleted_at IS NULL`, vendorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// LibraryIDsByVendorFilter 归属方筛选的库 id 集合（统计/总表筛选用）：
// "_ours"=平台方（vendor_id 为空）；其余=供应商 ID。返回空切片=无匹配（调用方按恒假处理）。
func (s *Store) LibraryIDsByVendorFilter(ctx context.Context, vendor string) ([]string, error) {
	if vendor == "_ours" {
		rows, err := s.DB.QueryContext(ctx,
			`SELECT id FROM libraries WHERE vendor_id IS NULL AND deleted_at IS NULL`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	}
	return s.LibraryIDsByVendor(ctx, vendor)
}

// LibraryIDsByStatsFilter 统计页库维度筛选：类型、单标签、开发/测试责任人组合。
// 标签按逗号拆分后精确匹配（兼容分隔符两侧空格），空条件不参与过滤；空切片=无匹配。
func (s *Store) LibraryIDsByStatsFilter(ctx context.Context, typ, tag, devOwner, testOwner string) ([]string, error) {
	q := `SELECT id, COALESCE(tags,'') FROM libraries WHERE deleted_at IS NULL`
	args := []any{}
	if typ = strings.TrimSpace(typ); typ != "" {
		q += ` AND project_type=?`
		args = append(args, typ)
	}
	if devOwner = strings.TrimSpace(devOwner); devOwner != "" {
		q += ` AND TRIM(COALESCE(dev_owner,''))=?`
		args = append(args, devOwner)
	}
	if testOwner = strings.TrimSpace(testOwner); testOwner != "" {
		q += ` AND TRIM(COALESCE(test_owner,''))=?`
		args = append(args, testOwner)
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tag = strings.TrimSpace(tag)
	out := []string{}
	for rows.Next() {
		var id, tags string
		if err := rows.Scan(&id, &tags); err != nil {
			return nil, err
		}
		if tag != "" {
			matched := false
			for _, v := range strings.Split(tags, ",") {
				if strings.TrimSpace(v) == tag {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AssignLibrariesVendor 批量分配/收回/改派库归属（vendorID 空=收回为我方直管）。返回实际变更行数。
func (s *Store) AssignLibrariesVendor(ctx context.Context, ids []string, vendorID string) (int, error) {
	n := 0
	for _, id := range ids {
		res, err := s.DB.ExecContext(ctx,
			`UPDATE libraries SET vendor_id=? WHERE id=? AND deleted_at IS NULL AND COALESCE(vendor_id,'')<>?`,
			nz(vendorID), id, vendorID)
		if err != nil {
			return n, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, nil
}

// AuditLib 带 library_id 的审计（authz_deny 等需按库归属留痕的场景；失败仅忽略）。
func (s *Store) AuditLib(ctx context.Context, username, action, entityType, entityID, libraryID string, detail any) {
	var d string
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil {
			d = string(b)
		}
	}
	_, _ = s.DB.ExecContext(ctx,
		`INSERT INTO audit_log(id,username,action,entity_type,entity_id,library_id,detail) VALUES(?,?,?,?,?,?,?)`,
		newID(), username, action, entityType, nz(entityID), nz(libraryID), d)
}
