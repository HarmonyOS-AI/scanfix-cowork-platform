// 问题族（issue_families）：人工建族/挂族/摘族/删族。
// 设计 11：挂族/摘族时自动重算族内问题覆盖批次的 framework_version 集合 →
// is_cross_version（集合大小 >1）与 cross_versions，不手工填写。确认状态不继承。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// FamilyMember 族内一条成员问题（族视图展示用）。
type FamilyMember struct {
	ID            string `json:"id"`
	FindingKey    string `json:"finding_key"`
	Title         string `json:"title"`
	BatchID       string `json:"batch_id"`
	BatchLabel    string `json:"batch_label"`
	DerivedStatus string `json:"derived_status"`
}

// IssueFamily 一个问题族（含成员问题数与成员 key 列表，供展示）。
type IssueFamily struct {
	ID             string         `json:"id"`
	LibraryID      string         `json:"library_id"`
	Title          string         `json:"title"`
	IsCrossVersion bool           `json:"is_cross_version"`
	CrossVersions  []string       `json:"cross_versions"`
	Note           string         `json:"note"`
	FindingCount   int            `json:"finding_count"`
	FindingKeys    []string       `json:"finding_keys"`
	Members        []FamilyMember `json:"members,omitempty"`
	LinkedGroups   []FamilyGroup  `json:"linked_groups,omitempty"` // 经成员问题的组级 links 反查（PR/扫描组）
	CreatedBy      string         `json:"created_by"`
	CreatedAt      int64          `json:"created_at"`
}

// FamilyGroup 族关联的修复组（列表页「关联修复组」行用）。
type FamilyGroup struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Source string `json:"source"` // commit|pr
}

// ListFamilies 库内问题族列表（按覆盖版本数降序，共性问题优先——设计 11 修复原则对齐）。
func (s *Store) ListFamilies(ctx context.Context, libraryID string) ([]IssueFamily, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT fam.id,fam.library_id,fam.title,fam.is_cross_version,COALESCE(fam.cross_versions,'[]'),
		       COALESCE(fam.note,''),COALESCE(fam.created_by,''),fam.created_at,
		       (SELECT COUNT(*) FROM whitebox_findings f WHERE f.family_id=fam.id AND f.deleted_at IS NULL),
		       COALESCE((SELECT GROUP_CONCAT(f.finding_key) FROM whitebox_findings f WHERE f.family_id=fam.id AND f.deleted_at IS NULL),'')
		FROM issue_families fam
		WHERE fam.library_id=? AND fam.deleted_at IS NULL
		ORDER BY fam.is_cross_version DESC, fam.updated_at DESC`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IssueFamily{}
	for rows.Next() {
		var fam IssueFamily
		var cv, keys string
		var isCV int
		if err := rows.Scan(&fam.ID, &fam.LibraryID, &fam.Title, &isCV, &cv,
			&fam.Note, &fam.CreatedBy, &fam.CreatedAt, &fam.FindingCount, &keys); err != nil {
			return nil, err
		}
		fam.IsCrossVersion = isCV != 0
		fam.CrossVersions = []string{}
		_ = json.Unmarshal([]byte(cv), &fam.CrossVersions)
		fam.FindingKeys = splitNonEmpty(keys)
		out = append(out, fam)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 装配成员详情（批次标签 + 综合状态）：先收集全部成员，再批量派生（避免逐条链式查询）
	type memberRow struct {
		famIdx int
		m      FamilyMember
	}
	memberRows := []memberRow{}
	for i := range out {
		mrows, err := s.DB.QueryContext(ctx, `
			SELECT f.id,f.finding_key,f.title,f.batch_id, b.branch_name,
			       COALESCE(f.dev_verdict,'待确认'),COALESCE(f.test_verdict,'待确认')
			FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
			WHERE f.family_id=? AND f.deleted_at IS NULL ORDER BY b.framework_version, f.finding_key`, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Members = []FamilyMember{}
		for mrows.Next() {
			var m FamilyMember
			var devV, testV string
			if err := mrows.Scan(&m.ID, &m.FindingKey, &m.Title, &m.BatchID, &m.BatchLabel, &devV, &testV); err != nil {
				mrows.Close()
				return nil, err
			}
			out[i].Members = append(out[i].Members, m)
			memberRows = append(memberRows, memberRow{famIdx: i, m: m})
			// 暂存判定值供派生（map 同序）
			_ = devV
			_ = testV
		}
		mrows.Close()
	}
	if len(memberRows) > 0 {
		ids := make([]string, len(memberRows))
		verdicts := make(map[string][2]string, len(memberRows))
		for j, mr := range memberRows {
			ids[j] = mr.m.ID
		}
		// verdicts 需要重新读（上面循环扫过即可，这里按 id 一次查）
		vrows, err := s.DB.QueryContext(ctx, `
			SELECT id,COALESCE(dev_verdict,'待确认'),COALESCE(test_verdict,'待确认')
			FROM whitebox_findings WHERE id IN (SELECT value FROM json_each(?))`, toJSON(ids))
		if err != nil {
			return nil, err
		}
		for vrows.Next() {
			var id, dv, tv string
			if err := vrows.Scan(&id, &dv, &tv); err != nil {
				vrows.Close()
				return nil, err
			}
			verdicts[id] = [2]string{dv, tv}
		}
		vrows.Close()
		chains, err := s.loadChainsBatch(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, mr := range memberRows {
			v := verdicts[mr.m.ID]
			c := chains[mr.m.ID]
			if c == nil {
				c = &findingChain{}
			}
			st := deriveFindingStatus(v[0], v[1], c.GroupStatuses, c.VerifyTotal, c.VerifyPass, c.LatestPRStatus, c.LatestUpstreamRes)
			for j := range out[mr.famIdx].Members {
				if out[mr.famIdx].Members[j].ID == mr.m.ID {
					out[mr.famIdx].Members[j].DerivedStatus = st
				}
			}
		}
	}
	// 反查各族关联修复组（成员问题的组级 links → DISTINCT 组）
	if len(out) > 0 {
		famIDs := make([]string, len(out))
		for i := range out {
			famIDs[i] = out[i].ID
		}
		grows, err := s.DB.QueryContext(ctx, `
			SELECT DISTINCT f.family_id, g.id, g.title, COALESCE(g.status,''), COALESCE(g.source,'commit')
			FROM fix_links l
			JOIN whitebox_findings f ON f.id=l.target_id AND l.target_type='whitebox_finding' AND f.deleted_at IS NULL
			JOIN fix_groups g ON g.id=l.owner_id AND l.owner_type='group' AND g.deleted_at IS NULL
			WHERE f.family_id IN (SELECT value FROM json_each(?))`, toJSON(famIDs))
		if err != nil {
			return nil, err
		}
		byFam := map[string][]FamilyGroup{}
		for grows.Next() {
			var fid string
			var fg FamilyGroup
			if err := grows.Scan(&fid, &fg.ID, &fg.Title, &fg.Status, &fg.Source); err != nil {
				grows.Close()
				return nil, err
			}
			byFam[fid] = append(byFam[fid], fg)
		}
		grows.Close()
		for i := range out {
			out[i].LinkedGroups = byFam[out[i].ID]
		}
	}
	return out, nil
}

// CreateFamily 建族（dev/admin）。
func (s *Store) CreateFamily(ctx context.Context, libraryID, title, note, by string) (*IssueFamily, error) {
	if title == "" {
		return nil, fmt.Errorf("title 不能为空")
	}
	var cnt int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM libraries WHERE id=? AND deleted_at IS NULL`, libraryID).Scan(&cnt); err != nil {
		return nil, err
	}
	if cnt == 0 {
		return nil, fmt.Errorf("库不存在")
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO issue_families(id,library_id,title,note,created_by,cross_versions)
		VALUES(?,?,?,?,?,'[]')`, id, libraryID, title, nz(note), nz(by)); err != nil {
		return nil, err
	}
	return s.getFamily(ctx, id)
}

func (s *Store) getFamily(ctx context.Context, id string) (*IssueFamily, error) {
	list, err := s.listFamiliesWhere(ctx, `fam.id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return &list[0], nil
}

func (s *Store) listFamiliesWhere(ctx context.Context, cond string, args ...any) ([]IssueFamily, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT fam.id,fam.library_id,fam.title,fam.is_cross_version,COALESCE(fam.cross_versions,'[]'),
		       COALESCE(fam.note,''),COALESCE(fam.created_by,''),fam.created_at,
		       (SELECT COUNT(*) FROM whitebox_findings f WHERE f.family_id=fam.id AND f.deleted_at IS NULL),
		       COALESCE((SELECT GROUP_CONCAT(f.finding_key) FROM whitebox_findings f WHERE f.family_id=fam.id AND f.deleted_at IS NULL),'')
		FROM issue_families fam WHERE `+cond+` AND fam.deleted_at IS NULL`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IssueFamily{}
	for rows.Next() {
		var fam IssueFamily
		var cv, keys string
		var isCV int
		if err := rows.Scan(&fam.ID, &fam.LibraryID, &fam.Title, &isCV, &cv,
			&fam.Note, &fam.CreatedBy, &fam.CreatedAt, &fam.FindingCount, &keys); err != nil {
			return nil, err
		}
		fam.IsCrossVersion = isCV != 0
		fam.CrossVersions = []string{}
		_ = json.Unmarshal([]byte(cv), &fam.CrossVersions)
		fam.FindingKeys = splitNonEmpty(keys)
		out = append(out, fam)
	}
	return out, rows.Err()
}

// AttachFinding 挂族：把问题挂到族上（同库校验），随后自动重算族版本集合。
func (s *Store) AttachFinding(ctx context.Context, familyID, findingID string) error {
	var libFam, libF string
	err := s.DB.QueryRowContext(ctx,
		`SELECT library_id FROM issue_families WHERE id=? AND deleted_at IS NULL`, familyID).Scan(&libFam)
	if err == sql.ErrNoRows {
		return fmt.Errorf("问题族不存在")
	}
	if err != nil {
		return err
	}
	err = s.DB.QueryRowContext(ctx, `
		SELECT b.library_id FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id
		WHERE f.id=? AND f.deleted_at IS NULL AND b.deleted_at IS NULL`, findingID).Scan(&libF)
	if err == sql.ErrNoRows {
		return fmt.Errorf("问题不存在")
	}
	if err != nil {
		return err
	}
	if libFam != libF {
		return fmt.Errorf("问题族与问题不属于同一库")
	}
	// 换族时记录旧族，挂入后旧族也要重算（否则旧族 cross_versions 残留）
	var oldFam string
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(family_id,'') FROM whitebox_findings WHERE id=?`, findingID).Scan(&oldFam)
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE whitebox_findings SET family_id=? WHERE id=? AND deleted_at IS NULL`, familyID, findingID); err != nil {
		return err
	}
	if err := s.recomputeFamily(ctx, familyID); err != nil {
		return err
	}
	if oldFam != "" && oldFam != familyID {
		return s.recomputeFamily(ctx, oldFam)
	}
	return nil
}

// DetachFinding 摘族：移出后自动重算原族版本集合。
func (s *Store) DetachFinding(ctx context.Context, findingID string) error {
	var famID string
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(family_id,'') FROM whitebox_findings WHERE id=? AND deleted_at IS NULL`, findingID).Scan(&famID)
	if err == sql.ErrNoRows {
		return fmt.Errorf("问题不存在")
	}
	if err != nil {
		return err
	}
	if famID == "" {
		return nil
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE whitebox_findings SET family_id=NULL WHERE id=?`, findingID); err != nil {
		return err
	}
	return s.recomputeFamily(ctx, famID)
}

// DeleteFamily 删族（软删；族内问题自动摘除，不删问题本身）。
func (s *Store) DeleteFamily(ctx context.Context, id string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`UPDATE whitebox_findings SET family_id=NULL WHERE family_id=?`, id); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE issue_families SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// recomputeFamily 重算族内问题覆盖批次的 framework_version 去重集合（设计 11）。
func (s *Store) recomputeFamily(ctx context.Context, familyID string) error {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT b.framework_version FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.family_id=? AND f.deleted_at IS NULL
		  AND b.framework_version IS NOT NULL AND b.framework_version<>''`, familyID)
	if err != nil {
		return err
	}
	versions := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return err
		}
		versions = append(versions, v)
	}
	rows.Close()
	cv, err := json.Marshal(versions)
	if err != nil {
		return err
	}
	isCV := 0
	if len(versions) > 1 {
		isCV = 1
	}
	_, err = s.DB.ExecContext(ctx,
		`UPDATE issue_families SET is_cross_version=?,cross_versions=? WHERE id=?`, isCV, string(cv), familyID)
	return err
}

// UnassignedFinding 自动关联用的精简行。
type UnassignedFinding struct {
	ID         string
	FindingKey string
	Title      string
	File       string
	Symbol     string
}

// ListUnassignedFindingsByLibrary 库内全部未挂族的白盒问题（AI 归族候选）。
func (s *Store) ListUnassignedFindingsByLibrary(ctx context.Context, libraryID string) ([]UnassignedFinding, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id,f.finding_key,f.title,COALESCE(f.file,''),COALESCE(f.symbol,'')
		FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE b.library_id=? AND f.deleted_at IS NULL AND f.family_id IS NULL
		ORDER BY f.finding_key`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UnassignedFinding{}
	for rows.Next() {
		var f UnassignedFinding
		if err := rows.Scan(&f.ID, &f.FindingKey, &f.Title, &f.File, &f.Symbol); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ListUnassignedFindings 批次内未挂族的白盒问题（自动关联候选）。
func (s *Store) ListUnassignedFindings(ctx context.Context, batchID string) ([]UnassignedFinding, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id,finding_key,title,COALESCE(file,''),COALESCE(symbol,'')
		FROM whitebox_findings WHERE batch_id=? AND deleted_at IS NULL AND family_id IS NULL
		ORDER BY finding_key`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UnassignedFinding{}
	for rows.Next() {
		var f UnassignedFinding
		if err := rows.Scan(&f.ID, &f.FindingKey, &f.Title, &f.File, &f.Symbol); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SiblingFinding 同库同 file+symbol 的其他批次问题（含族归属）。
type SiblingFinding struct {
	ID       string
	Title    string
	FamilyID string
}

// FindSiblingFindings 查同库同 file+symbol 的其它问题（按创建时间升序，有族的优先挂既有族）。
func (s *Store) FindSiblingFindings(ctx context.Context, libraryID, file, symbol, excludeID string) ([]SiblingFinding, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT f.id,f.title,COALESCE(f.family_id,'')
		FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE b.library_id=? AND f.deleted_at IS NULL AND f.id<>?
		  AND COALESCE(f.file,'')=? AND COALESCE(f.symbol,'')=?
		ORDER BY (f.family_id IS NULL), f.created_at`, libraryID, excludeID, file, symbol)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SiblingFinding{}
	for rows.Next() {
		var f SiblingFinding
		if err := rows.Scan(&f.ID, &f.Title, &f.FamilyID); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// UpdateFamily 改族标题/备注。
func (s *Store) UpdateFamily(ctx context.Context, id, title, note string) (bool, error) {
	if title == "" {
		return false, fmt.Errorf("title 不能为空")
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE issue_families SET title=?, note=? WHERE id=? AND deleted_at IS NULL`, title, nz(note), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
