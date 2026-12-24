// 原库 PR：一期人工录入 + 状态更新 + 原库测试结果录入。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// UpstreamPR 原库 PR。
type UpstreamPR struct {
	ID                 string `json:"id"`
	LibraryID          string `json:"library_id"`
	LibraryName        string `json:"library_name"`
	FixGroupID         string `json:"fix_group_id"`
	FixGroupTitle      string `json:"fix_group_title"`
	PRURL              string `json:"pr_url"`
	PRAuthor           string `json:"pr_author"`
	PRTitle            string `json:"pr_title"`
	TargetBranch       string `json:"target_branch"`
	Status             string `json:"status"`
	SubmittedBy        string `json:"submitted_by"`
	SubmittedAt        int64  `json:"submitted_at"`
	UpdatedBy          string `json:"updated_by"`
	UpstreamTestResult string `json:"upstream_test_result"`
	UpstreamTestNote   string `json:"upstream_test_note"`
	UpstreamTestAt     int64  `json:"upstream_test_at"`
	CreatedAt          int64  `json:"created_at"`
	VendorID           string `json:"-"`        // 归属库供应商（writable 计算用，不下发）
	Writable           bool   `json:"writable"` // 当前身份对本行可写（权限 G4 下发；api 层按 CanWriteLibrary 填）
}

// PRInput PR 录入/更新输入（指针=可选更新）。
type PRInput struct {
	LibraryID          *string `json:"library_id"`
	FixGroupID         *string `json:"fix_group_id"`
	PRURL              *string `json:"pr_url"`
	PRTitle            *string `json:"pr_title"`
	TargetBranch       *string `json:"target_branch"`
	Status             *string `json:"status"`
	UpstreamTestResult *string `json:"upstream_test_result"`
	UpstreamTestNote   *string `json:"upstream_test_note"`
}

func validPRStatus(s string) bool {
	return s == "评审中" || s == "已合入" || s == "已关闭"
}
func validUpstreamResult(s string) bool {
	return s == "通过" || s == "不通过" || s == "待定" || s == "无结果"
}

const prCols = `p.id,p.library_id,COALESCE(lib.name,''),COALESCE(p.fix_group_id,''),COALESCE(g.title,''),
	p.pr_url,COALESCE(p.pr_author,''),COALESCE(p.pr_title,''),COALESCE(p.target_branch,''),COALESCE(p.status,'评审中'),
	COALESCE(p.submitted_by,''),COALESCE(p.submitted_at,0),COALESCE(p.updated_by,''),
	COALESCE(p.upstream_test_result,''),COALESCE(p.upstream_test_note,''),COALESCE(p.upstream_test_at,0),p.created_at,
	COALESCE(lib.vendor_id,'')`

func scanPR(sc interface{ Scan(...any) error }) (*UpstreamPR, error) {
	var p UpstreamPR
	if err := sc.Scan(&p.ID, &p.LibraryID, &p.LibraryName, &p.FixGroupID, &p.FixGroupTitle,
		&p.PRURL, &p.PRAuthor, &p.PRTitle, &p.TargetBranch, &p.Status,
		&p.SubmittedBy, &p.SubmittedAt, &p.UpdatedBy,
		&p.UpstreamTestResult, &p.UpstreamTestNote, &p.UpstreamTestAt, &p.CreatedAt, &p.VendorID); err != nil {
		return nil, err
	}
	return &p, nil
}

// ListPRs 原库 PR 列表（可按库过滤；sc 可见库集合过滤，权限 G4）。
func (s *Store) ListPRs(ctx context.Context, libraryID string, sc LibScope) ([]UpstreamPR, error) {
	cond := `p.deleted_at IS NULL`
	args := []any{}
	cond += sc.SQL("p.library_id", &args)
	if libraryID != "" {
		cond += ` AND p.library_id=?`
		args = append(args, libraryID)
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+prCols+` FROM upstream_prs p INDEXED BY idx_pr_sort
		LEFT JOIN libraries lib ON lib.id=p.library_id
		LEFT JOIN fix_groups g ON g.id=p.fix_group_id
		WHERE `+cond+` ORDER BY p.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UpstreamPR{}
	for rows.Next() {
		p, err := scanPR(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// ListPRURLs 该库未删除 PR 的 pr_url 集合（同步器判断「是否已入库」用：
// 已入库的 PR 必须持续跟踪状态/建组，不受滚动窗口冻结）。
func (s *Store) ListPRURLs(ctx context.Context, libraryID string) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT pr_url FROM upstream_prs WHERE library_id=? AND deleted_at IS NULL`, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[NormalizePRURL(u)] = true
	}
	return out, rows.Err()
}

// FindPRLibraryByURL 在库集合内查 PR 已归属的库 id（多库仓归属粘性用：已入库的 PR 不随信号变化漂移换库，
// 上游 PickOwner 规则修正只能影响新 PR；纠偏老数据走删行后重同步）。空串=未入库。
func (s *Store) FindPRLibraryByURL(ctx context.Context, libIDs []string, prURL string) (string, error) {
	prURL = NormalizePRURL(prURL)
	if len(libIDs) == 0 || prURL == "" {
		return "", nil
	}
	idsJSON, _ := json.Marshal(libIDs)
	var id string
	err := s.DB.QueryRowContext(ctx, `
		SELECT library_id FROM upstream_prs
		WHERE deleted_at IS NULL AND pr_url=? AND library_id IN (SELECT value FROM json_each(?))
		ORDER BY created_at, id LIMIT 1`, prURL, string(idsJSON)).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

// GetPR 单条。
func (s *Store) GetPR(ctx context.Context, id string) (*UpstreamPR, error) {
	row := s.DB.QueryRowContext(ctx, `
		SELECT `+prCols+` FROM upstream_prs p
		LEFT JOIN libraries lib ON lib.id=p.library_id
		LEFT JOIN fix_groups g ON g.id=p.fix_group_id
		WHERE p.id=? AND p.deleted_at IS NULL`, id)
	p, err := scanPR(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

// CreatePR 人工录入 PR（dev/admin）。
func (s *Store) CreatePR(ctx context.Context, in PRInput, by string) (*UpstreamPR, error) {
	if in.LibraryID == nil || *in.LibraryID == "" {
		return nil, fmt.Errorf("library_id 不能为空")
	}
	if in.PRURL == nil || *in.PRURL == "" {
		return nil, fmt.Errorf("pr_url 不能为空")
	}
	*in.PRURL = NormalizePRURL(*in.PRURL) // 归一 URL 形态（与自动拉取同口径去重）
	if in.Status != nil && *in.Status != "" && !validPRStatus(*in.Status) {
		return nil, fmt.Errorf("status 非法")
	}
	if !strings.HasPrefix(*in.PRURL, "http://") && !strings.HasPrefix(*in.PRURL, "https://") {
		return nil, fmt.Errorf("pr_url 必须是 http(s) 链接")
	}
	// 归属仓校验：PR commits 代理/预审统一按库的 private_repo_url（扫描仓）拼仓路径，
	// 录入的 pr_url 必须指向同一仓，否则后续按库拼路径会张冠李戴。
	var libRepoURL string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(private_repo_url,'') FROM libraries WHERE id=? AND deleted_at IS NULL`, *in.LibraryID).Scan(&libRepoURL); err != nil {
		return nil, fmt.Errorf("所选库不存在")
	}
	libOwner, libRepo, err := RepoCoords(libRepoURL)
	if err != nil {
		return nil, fmt.Errorf("所选库的扫描仓地址无法解析: %v", err)
	}
	prOwner, prRepo, err := PRURLCoords(*in.PRURL)
	if err != nil {
		return nil, fmt.Errorf("pr_url 无法解析出仓库（应填该库扫描仓的 PR 地址，如 https://gitcode.com/<owner>/<repo>/pull/<编号>）")
	}
	if !strings.EqualFold(prOwner, libOwner) || !strings.EqualFold(prRepo, libRepo) {
		return nil, fmt.Errorf("pr_url 指向 %s/%s，与所选库扫描仓 %s/%s 不一致，请填该库扫描仓的 PR 地址", prOwner, prRepo, libOwner, libRepo)
	}
	var dup int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM upstream_prs WHERE library_id=? AND pr_url=? AND deleted_at IS NULL`,
		*in.LibraryID, *in.PRURL).Scan(&dup); err != nil {
		return nil, err
	}
	if dup > 0 {
		return nil, fmt.Errorf("该库已存在相同 URL 的 PR，请直接更新既有记录")
	}
	if in.FixGroupID != nil && *in.FixGroupID != "" {
		var gLib string
		if err := s.DB.QueryRowContext(ctx,
			`SELECT library_id FROM fix_groups WHERE id=? AND deleted_at IS NULL`, *in.FixGroupID).Scan(&gLib); err != nil {
			return nil, fmt.Errorf("关联修复组不存在")
		}
		if gLib != *in.LibraryID {
			return nil, fmt.Errorf("修复组与所选库不一致")
		}
	}
	id := newID()
	status := "评审中"
	if in.Status != nil && *in.Status != "" {
		status = *in.Status
	}
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,pr_author,pr_title,target_branch,status,submitted_by,submitted_at,updated_by)
		VALUES(?,?,?,?,?,?,?,?,?,strftime('%s','now'),?)`,
		id, *in.LibraryID, nz(deref(in.FixGroupID)), *in.PRURL, nz(by), nz(deref(in.PRTitle)),
		nz(deref(in.TargetBranch)), status, nz(by), nz(by)); err != nil {
		return nil, err
	}
	return s.GetPR(ctx, id)
}

// UpdatePR 更新 PR 状态与原库测试结果。
// 状态更新 dev/admin；原库测试结果三角色均可（路由层分别把关，本层不区分）。
func (s *Store) UpdatePR(ctx context.Context, id string, in PRInput, by string) (*UpstreamPR, error) {
	cur, err := s.GetPR(ctx, id)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		return nil, nil
	}
	if in.PRTitle != nil {
		cur.PRTitle = *in.PRTitle
	}
	if in.TargetBranch != nil {
		cur.TargetBranch = *in.TargetBranch
	}
	if in.FixGroupID != nil && *in.FixGroupID != "" {
		// 同库校验（与 CreatePR 同口径，权限 G3 多对象规则）：修复组必须与 PR 同库
		var gLib string
		if err := s.DB.QueryRowContext(ctx,
			`SELECT library_id FROM fix_groups WHERE id=? AND deleted_at IS NULL`, *in.FixGroupID).Scan(&gLib); err != nil {
			return nil, fmt.Errorf("关联修复组不存在")
		}
		if gLib != cur.LibraryID {
			return nil, fmt.Errorf("修复组与 PR 所属库不一致")
		}
	}
	if in.FixGroupID != nil {
		cur.FixGroupID = *in.FixGroupID
	}
	if in.Status != nil {
		if !validPRStatus(*in.Status) {
			return nil, fmt.Errorf("status 非法")
		}
		cur.Status = *in.Status
	}
	if in.UpstreamTestResult != nil {
		if *in.UpstreamTestResult != "" && !validUpstreamResult(*in.UpstreamTestResult) {
			return nil, fmt.Errorf("upstream_test_result 非法")
		}
		cur.UpstreamTestResult = *in.UpstreamTestResult
	}
	if in.UpstreamTestNote != nil {
		cur.UpstreamTestNote = *in.UpstreamTestNote
	}
	_, err = s.DB.ExecContext(ctx, `
		UPDATE upstream_prs SET pr_title=?,target_branch=?,fix_group_id=?,status=?,updated_by=?,
			upstream_test_result=?,upstream_test_note=?,
			upstream_test_at=CASE WHEN ?='' THEN upstream_test_at ELSE strftime('%s','now') END
		WHERE id=? AND deleted_at IS NULL`,
		nz(cur.PRTitle), nz(cur.TargetBranch), nz(cur.FixGroupID), cur.Status, nz(by),
		nz(cur.UpstreamTestResult), nz(cur.UpstreamTestNote), cur.UpstreamTestResult, id)
	if err != nil {
		return nil, err
	}
	// 回退闭环（设计 6.2）：原库测试不通过 → 关联修复组自动重开（修复完成→修复中），
	// 开发能在修复组列表看到需要继续修复，而非静默断裂。
	// PR 侧不设「被拒」状态（GitCode 三态之外的人工语义已移除）：真被拒由开发在修复组手动「重开」。
	if cur.UpstreamTestResult == "不通过" && cur.FixGroupID != "" {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fix_groups SET status='修复中' WHERE id=? AND status='修复完成' AND deleted_at IS NULL`,
			cur.FixGroupID); err != nil {
			return nil, err
		}
	}
	// 人工改 PR 状态与自动同步同口径联动组状态（ merged→修复完成 / closed→修复中 ）：
	// 之前只有自动路径联动，人工改「已合入」组状态不动（D2）。
	if in.Status != nil && cur.FixGroupID != "" {
		if err := s.SetGroupStatusFromPR(ctx, cur.FixGroupID, cur.Status); err != nil {
			return nil, err
		}
	}
	return s.GetPR(ctx, id)
}

// UpsertPRAuto PR 自动拉取的自然键 upsert（pr_url 唯一）：
// 已存在 → 只更新标题/目标分支/状态/updated_by=auto（人工录入的关联与原库测试结果不动）；
// 不存在 → 插入（关联修复组 groupID 可空）。返回 (新增, 更新)。
func (s *Store) UpsertPRAuto(ctx context.Context, libraryID, prURL, title, author, base, status, groupID string) (int, int, error) {
	prURL = NormalizePRURL(prURL) // 归一 URL 形态，跨来源去重（/pulls/N 与 /merge_requests/N 同 PR）
	var id, curTitle, curBase, curStatus, curGroup, curAuthor string
	err := s.DB.QueryRowContext(ctx, `
		SELECT id,COALESCE(pr_title,''),COALESCE(target_branch,''),COALESCE(status,''),COALESCE(fix_group_id,''),COALESCE(pr_author,'')
		FROM upstream_prs WHERE library_id=? AND pr_url=? AND deleted_at IS NULL`, libraryID, prURL).
		Scan(&id, &curTitle, &curBase, &curStatus, &curGroup, &curAuthor)
	if err != nil && err != sql.ErrNoRows {
		return 0, 0, err
	}
	if err == sql.ErrNoRows {
		if _, err := s.DB.ExecContext(ctx, `
			INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,pr_author,pr_title,target_branch,status,submitted_by,submitted_at,updated_by)
			VALUES(?,?,?,?,?,?,?,?,'auto',strftime('%s','now'),'auto')`,
			newID(), libraryID, nz(groupID), prURL, nz(author), nz(title), nz(base), status); err != nil {
			return 0, 0, err
		}
		return 1, 0, nil
	}
	// 人工已关联的组不覆盖；状态/标题/分支变化才更新
	newGroup := curGroup
	if newGroup == "" {
		newGroup = groupID
	}
	if curTitle == title && curBase == base && curStatus == status && curGroup == newGroup && curAuthor == author {
		return 0, 0, nil
	}
	if _, err := s.DB.ExecContext(ctx, `
		UPDATE upstream_prs SET pr_title=?,target_branch=?,status=?,fix_group_id=?,pr_author=?,updated_by='auto' WHERE id=?`,
		nz(title), nz(base), status, nz(newGroup), nz(author), id); err != nil {
		return 0, 0, err
	}
	return 0, 1, nil
}

// CleanupAutoPRsNotInWhitelist 软删「自动创建且作者不在该库有效白名单」的 PR（人工录入行不动）。
// wlByLib：库 id → 有效作者白名单（权限 G4 §10：全局名册 ∪ 归属供应商名册，按库取并集）；
// 某库有效白名单为空 = 不过滤（与全局「空=不过滤」语义一致），该库的 PR 一律不清理。
func (s *Store) CleanupAutoPRsNotInWhitelist(ctx context.Context, wlByLib map[string]map[string]bool) (int64, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, COALESCE(pr_author,''), library_id FROM upstream_prs
		WHERE submitted_by='auto' AND deleted_at IS NULL`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id, author, libID string
		if err := rows.Scan(&id, &author, &libID); err != nil {
			return 0, err
		}
		libWl := wlByLib[libID]
		if len(libWl) == 0 {
			continue // 该库不过滤
		}
		if !libWl[strings.ToLower(author)] {
			ids = append(ids, id)
		}
	}
	var n int64
	for _, id := range ids {
		res, err := s.DB.ExecContext(ctx,
			`UPDATE upstream_prs SET deleted_at=strftime('%s','now') WHERE id=?`, id)
		if err != nil {
			return n, err
		}
		n, _ = res.RowsAffected()
	}
	return int64(len(ids)), nil
}

// DeletePR 删除 PR（软删；人工录入误删或清理用）。
// 联动组（2026-10-22 拍板，管示例删废弃 PR 留悬空组实证）：组内无其他存活 PR 时——
// 组从未确认 → 连组软删；组已确认 → 回退「修复中」保留确认成果。组内有其他存活 PR 不动组。
// 返回 groupAction 供审计/提示（""=组未动）。
func (s *Store) DeletePR(ctx context.Context, id string) (bool, string, error) {
	var groupID string
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(fix_group_id,'') FROM upstream_prs WHERE id=? AND deleted_at IS NULL`, id).Scan(&groupID)
	res, err := s.DB.ExecContext(ctx,
		`UPDATE upstream_prs SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
	if err != nil {
		return false, "", err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, "", nil
	}
	action := ""
	if groupID != "" {
		var remain int
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM upstream_prs WHERE fix_group_id=? AND deleted_at IS NULL`, groupID).Scan(&remain); err != nil {
			return true, "", err
		}
		if remain == 0 {
			var confirmedAt any
			err := s.DB.QueryRowContext(ctx,
				`SELECT dev_confirmed_at FROM fix_groups WHERE id=? AND deleted_at IS NULL`, groupID).Scan(&confirmedAt)
			if err == sql.ErrNoRows {
				// 组已不在（如先删了组），无需联动
			} else if err != nil {
				return true, "", err
			} else if confirmedAt == nil {
				if _, err := s.DB.ExecContext(ctx,
					`UPDATE fix_groups SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, groupID); err != nil {
					return true, "", err
				}
				action = "组已随删"
			} else {
				if _, err := s.DB.ExecContext(ctx,
					`UPDATE fix_groups SET status='修复中' WHERE id=? AND deleted_at IS NULL`, groupID); err != nil {
					return true, "", err
				}
				action = "组回退修复中"
			}
		}
	}
	return true, action, nil
}

// UngroupedPR 未挂组（或挂到已删组）的 PR（重排修复用）。
type UngroupedPR struct {
	ID        string
	LibraryID string
	PRURL     string
	Title     string
	Branch    string
}

// ListUngroupedPRs 全平台未挂存活组的 PR（fix_group_id 为空或指向已删组）。
func (s *Store) ListUngroupedPRs(ctx context.Context) ([]UngroupedPR, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT p.id, p.library_id, p.pr_url, COALESCE(p.pr_title,''), COALESCE(p.target_branch,'')
		FROM upstream_prs p
		WHERE p.deleted_at IS NULL AND (COALESCE(p.fix_group_id,'')=''
		  OR NOT EXISTS(SELECT 1 FROM fix_groups g WHERE g.id=p.fix_group_id AND g.deleted_at IS NULL))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UngroupedPR{}
	for rows.Next() {
		var p UngroupedPR
		if err := rows.Scan(&p.ID, &p.LibraryID, &p.PRURL, &p.Title, &p.Branch); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
