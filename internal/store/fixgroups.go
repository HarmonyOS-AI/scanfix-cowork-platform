// 修复组：列表/详情/组级确认（四多选关联+修复状态）/人工并组移出/关联候选。
// 关联语义（设计 6.1）：fix_links 组级行=组关联（四下拉）；commit 行=单 commit 覆盖组级。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// FixLink 一条关联（组级或 commit 级）。
type FixLink struct {
	ID            string  `json:"id"`
	OwnerType     string  `json:"owner_type"` // group|commit
	OwnerID       string  `json:"owner_id"`
	TargetType    string  `json:"target_type"` // whitebox_finding|whitebox_demo|blackbox_case|graybox_case
	TargetID      string  `json:"target_id"`
	TargetKey     string  `json:"target_key"`     // 展示用：finding_key / case_key（已删目标也保留展示）
	TargetDeleted bool    `json:"target_deleted"` // 目标已软删（收敛/删批；展示标「已下架」）
	Source        string  `json:"source"`         // ai|dev
	Confidence    float64 `json:"confidence"`
}

// FixCommit 组内一条 commit（含批次分支信息）。
type FixCommit struct {
	ID          string   `json:"id"`
	FixGroupID  string   `json:"fix_group_id"`
	BatchID     string   `json:"batch_id"`
	BranchName  string   `json:"branch_name"`
	BatchLabel  string   `json:"batch_label"` // 0.72_0824
	CommitURL   string   `json:"commit_url"`  // GitCode commit 详情页链接
	SHA         string   `json:"sha"`
	AuthorName  string   `json:"author_name"`
	AuthorEmail string   `json:"author_email"`
	Message     string   `json:"message"`
	CommittedAt int64    `json:"committed_at"`
	Files       []string `json:"files_changed"`
	DiffStat    string   `json:"diff_stat"`
}

// FixGroup 修复组（列表与详情共用）。
type FixGroup struct {
	ID               string      `json:"id"`
	LibraryID        string      `json:"library_id"`
	LibraryName      string      `json:"library_name"`
	Title            string      `json:"title"`
	Status           string      `json:"status"`
	DevConfirmedBy   string      `json:"dev_confirmed_by"`
	DevConfirmedAt   int64       `json:"dev_confirmed_at"`
	AIPrecheckStatus string      `json:"ai_precheck_status"`
	AIPrecheckResult string      `json:"ai_precheck_result"`
	CreatedAt        int64       `json:"created_at"`
	CommitCount      int         `json:"commit_count"`
	BatchLabels      []string    `json:"batch_labels"` // 覆盖批次（去重）
	Authors          []string    `json:"authors"`      // 组内 commit 作者（去重，供列表页作者筛选）
	Commits          []FixCommit `json:"commits,omitempty"`
	Links            []FixLink   `json:"links,omitempty"` // 组级关联
	// PR 驱动组信息（source='pr'；spec docs/pr-driven-fixgroups.md）
	Source        string `json:"source"` // commit=扫 B 仓（存量） pr=目标仓 PR 驱动
	PRURL         string `json:"pr_url"`
	PRNumber      int    `json:"pr_number"`
	PRBaseBranch  string `json:"pr_base_branch"` // 目标分支（并组后为代表值，完整列表经 upstream_prs 反查）
	PRCommitCount int    `json:"pr_commit_count"`
	PRStatus      string `json:"pr_status"` // 组内最新 PR 的状态（评审中/已合入/已关闭；无 PR 为空）
	VendorID      string `json:"-"`         // 归属库供应商（writable 计算用，不下发）
	Writable      bool   `json:"writable"`  // 当前身份对本行可写（权限 G4 下发；api 层按 CanWriteLibrary 填）
}

var validTargetTypes = map[string]bool{
	"whitebox_finding": true, "whitebox_demo": true, "blackbox_case": true, "graybox_case": true,
}

// targetKeySQL fix_links → 目标条目 key 的关联查询片段。
// 不过滤已软删目标（历史关联的 key 仍要可读，否则收敛/删批后 chips 只剩置信度数值或空白）。
const targetKeySQL = `COALESCE(
  (SELECT finding_key FROM whitebox_findings w WHERE w.id=l.target_id AND l.target_type='whitebox_finding'),
  (SELECT case_key FROM whitebox_demos d WHERE d.id=l.target_id AND l.target_type='whitebox_demo'),
  (SELECT case_key FROM blackbox_cases b WHERE b.id=l.target_id AND l.target_type='blackbox_case'),
  (SELECT case_key FROM graybox_cases g WHERE g.id=l.target_id AND l.target_type='graybox_case'),
  '')`

// targetDeletedSQL 目标是否已软删（前端标「已下架」用）。
const targetDeletedSQL = `COALESCE(
  (SELECT w.deleted_at IS NOT NULL FROM whitebox_findings w WHERE w.id=l.target_id AND l.target_type='whitebox_finding'),
  (SELECT d.deleted_at IS NOT NULL FROM whitebox_demos d WHERE d.id=l.target_id AND l.target_type='whitebox_demo'),
  (SELECT b.deleted_at IS NOT NULL FROM blackbox_cases b WHERE b.id=l.target_id AND l.target_type='blackbox_case'),
  (SELECT g.deleted_at IS NOT NULL FROM graybox_cases g WHERE g.id=l.target_id AND l.target_type='graybox_case'),
  0)`

func (s *Store) queryLinks(ctx context.Context, cond string, args ...any) ([]FixLink, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT l.id,l.owner_type,l.owner_id,l.target_type,l.target_id,`+targetKeySQL+`,`+targetDeletedSQL+`,
		       COALESCE(l.source,''),COALESCE(l.confidence,0)
		FROM fix_links l WHERE `+cond+` ORDER BY l.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FixLink{}
	for rows.Next() {
		var l FixLink
		var deleted int
		if err := rows.Scan(&l.ID, &l.OwnerType, &l.OwnerID, &l.TargetType, &l.TargetID,
			&l.TargetKey, &deleted, &l.Source, &l.Confidence); err != nil {
			return nil, err
		}
		l.TargetDeleted = deleted != 0
		out = append(out, l)
	}
	return out, rows.Err()
}

// ListFixGroups 修复组列表（可按库/状态过滤；sc 可见库集合过滤，权限 G4）。
func (s *Store) ListFixGroups(ctx context.Context, libraryID, status string, sc LibScope) ([]FixGroup, error) {
	cond := `g.deleted_at IS NULL`
	args := []any{}
	cond += sc.SQL("g.library_id", &args)
	if libraryID != "" {
		cond += ` AND g.library_id=?`
		args = append(args, libraryID)
	}
	if status != "" {
		cond += ` AND g.status=?`
		args = append(args, status)
	}
	return s.queryFixGroups(ctx, cond, args, false)
}

// queryFixGroups 修复组查询共用实现（列表与单组详情同口径，单组直查避免拉全量再内存找）。
// withAIResult=false（列表）时剔除 ai_precheck_result 大字段（含 AI 预审原文；详情页单独取，2026-10-23 列表瘦身）。
func (s *Store) queryFixGroups(ctx context.Context, cond string, args []any, withAIResult bool) ([]FixGroup, error) {
	if !withAIResult {
		return s.queryFixGroupsList(ctx, cond, args)
	}
	aiCol := ""
	if withAIResult {
		aiCol = `COALESCE(g.ai_precheck_result,''),`
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT g.id,g.library_id,COALESCE(lib.name,''),g.title,COALESCE(g.status,''),
		       COALESCE(g.dev_confirmed_by,''),COALESCE(g.dev_confirmed_at,0),
		       COALESCE(g.ai_precheck_status,''),`+aiCol+`g.created_at,
		       (SELECT COUNT(*) FROM fix_commits c WHERE c.fix_group_id=g.id AND c.deleted_at IS NULL),
		       COALESCE((SELECT GROUP_CONCAT(DISTINCT b.branch_name)
		         FROM fix_commits c JOIN scan_batches b ON b.id=c.batch_id
		         WHERE c.fix_group_id=g.id AND c.deleted_at IS NULL),''),
		       COALESCE((SELECT GROUP_CONCAT(DISTINCT c.author_name)
		         FROM fix_commits c WHERE c.fix_group_id=g.id AND c.deleted_at IS NULL),
		         (SELECT GROUP_CONCAT(DISTINCT p.pr_author)
		         FROM upstream_prs p WHERE p.fix_group_id=g.id AND p.deleted_at IS NULL), ''),
		       COALESCE(g.source,'commit'),COALESCE(g.pr_url,''),COALESCE(g.pr_number,0),
		       COALESCE(g.pr_base_branch,''),COALESCE(g.pr_commit_count,0),COALESCE(lib.vendor_id,''),
		       COALESCE((SELECT p.status FROM upstream_prs p WHERE p.fix_group_id=g.id AND p.deleted_at IS NULL ORDER BY p.created_at DESC LIMIT 1),'')
		FROM fix_groups g LEFT JOIN libraries lib ON lib.id=g.library_id
		WHERE `+cond+` ORDER BY g.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FixGroup{}
	for rows.Next() {
		var g FixGroup
		var labels, authors string
		dest := []any{&g.ID, &g.LibraryID, &g.LibraryName, &g.Title, &g.Status,
			&g.DevConfirmedBy, &g.DevConfirmedAt, &g.AIPrecheckStatus}
		if withAIResult {
			dest = append(dest, &g.AIPrecheckResult)
		}
		dest = append(dest, &g.CreatedAt, &g.CommitCount, &labels, &authors,
			&g.Source, &g.PRURL, &g.PRNumber, &g.PRBaseBranch, &g.PRCommitCount, &g.VendorID, &g.PRStatus)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		g.BatchLabels = splitNonEmpty(labels)
		g.Authors = splitNonEmpty(authors)
		out = append(out, g)
	}
	return out, rows.Err()
}

// queryFixGroupsList 修复组列表快路径：主查询只取组基础列（不每行跑 5 个子查询 + GROUP_CONCAT），
// 再各用一次轻量小表查询在 Go 预聚合 commit 数/分支标签/作者与最新 PR 状态（口径与原相关子查询一致）。
func (s *Store) queryFixGroupsList(ctx context.Context, cond string, args []any) ([]FixGroup, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT g.id,g.library_id,COALESCE(lib.name,''),g.title,COALESCE(g.status,''),
		       COALESCE(g.dev_confirmed_by,''),COALESCE(g.dev_confirmed_at,0),
		       COALESCE(g.ai_precheck_status,''),g.created_at,
		       COALESCE(g.source,'commit'),COALESCE(g.pr_url,''),COALESCE(g.pr_number,0),
		       COALESCE(g.pr_base_branch,''),COALESCE(g.pr_commit_count,0),COALESCE(lib.vendor_id,'')
		FROM fix_groups g LEFT JOIN libraries lib ON lib.id=g.library_id
		WHERE `+cond+` ORDER BY g.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	out := []FixGroup{}
	wanted := map[string]bool{}
	for rows.Next() {
		var g FixGroup
		if err := rows.Scan(&g.ID, &g.LibraryID, &g.LibraryName, &g.Title, &g.Status,
			&g.DevConfirmedBy, &g.DevConfirmedAt, &g.AIPrecheckStatus, &g.CreatedAt,
			&g.Source, &g.PRURL, &g.PRNumber, &g.PRBaseBranch, &g.PRCommitCount, &g.VendorID); err != nil {
			rows.Close()
			return nil, err
		}
		g.BatchLabels = []string{}
		g.Authors = []string{}
		out = append(out, g)
		wanted[g.ID] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	bNames := map[string]string{}
	brows, err := s.DB.QueryContext(ctx, `SELECT id, COALESCE(branch_name,'') FROM scan_batches`)
	if err != nil {
		return nil, err
	}
	for brows.Next() {
		var id, br string
		if err := brows.Scan(&id, &br); err != nil {
			brows.Close()
			return nil, err
		}
		bNames[id] = br
	}
	brows.Close()

	type fgAgg struct {
		commits              int
		branches, cAuthors   map[string]bool
		pAuthors             map[string]bool
		hasCAuthor, prStDone bool
		prStatus             string
	}
	agg := map[string]*fgAgg{}
	getA := func(gid string) *fgAgg {
		a := agg[gid]
		if a == nil {
			a = &fgAgg{branches: map[string]bool{}, cAuthors: map[string]bool{}, pAuthors: map[string]bool{}}
			agg[gid] = a
		}
		return a
	}

	// 只预聚合列表实际命中的组：用临时集合过滤（commit/PR 表本身小，一次全扫后在 Go 侧跳过非目标组更省 SQL 往返）
	crows, err := s.DB.QueryContext(ctx, `SELECT COALESCE(fix_group_id,''), batch_id, author_name FROM fix_commits WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	for crows.Next() {
		var gid string
		var bid, au sql.NullString
		if err := crows.Scan(&gid, &bid, &au); err != nil {
			crows.Close()
			return nil, err
		}
		if !wanted[gid] {
			continue
		}
		a := getA(gid)
		a.commits++
		if bid.Valid {
			if br, ok := bNames[bid.String]; ok && br != "" {
				a.branches[br] = true
			}
		}
		if au.Valid {
			a.hasCAuthor = true
			if au.String != "" {
				a.cAuthors[au.String] = true
			}
		}
	}
	crows.Close()

	prows, err := s.DB.QueryContext(ctx, `SELECT COALESCE(fix_group_id,''), COALESCE(pr_author,''), COALESCE(status,'') FROM upstream_prs WHERE deleted_at IS NULL AND fix_group_id IS NOT NULL ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var gid, pa, st string
		if err := prows.Scan(&gid, &pa, &st); err != nil {
			prows.Close()
			return nil, err
		}
		if !wanted[gid] {
			continue
		}
		a := getA(gid)
		if !a.prStDone { // ORDER BY created_at DESC 首条即最新 PR（与原相关子查询 LIMIT 1 同口径）
			a.prStDone = true
			a.prStatus = st
		}
		if pa != "" {
			a.pAuthors[pa] = true
		}
	}
	prows.Close()

	joinSorted := func(m map[string]bool) string {
		ks := make([]string, 0, len(m))
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}
	for i := range out {
		a := agg[out[i].ID]
		if a == nil {
			continue
		}
		out[i].CommitCount = a.commits
		out[i].BatchLabels = splitNonEmpty(joinSorted(a.branches))
		if a.hasCAuthor { // 原 COALESCE(GROUP_CONCAT(commit author), GROUP_CONCAT(PR author))：有非 NULL commit author 时不回退
			out[i].Authors = splitNonEmpty(joinSorted(a.cAuthors))
		} else {
			out[i].Authors = splitNonEmpty(joinSorted(a.pAuthors))
		}
		out[i].PRStatus = a.prStatus
	}
	return out, nil
}

// OpenFixGroupIDs 库下未关闭（修复完成之外）未删组 id 列表，按 created_at DESC（与 ListFixGroups 同序）。
// 聚合候选缓存的存活集轻量校验用（单列单条件，替代每 commit 一次的 ListFixGroups 全列+子查询）。
func (s *Store) OpenFixGroupIDs(ctx context.Context, libraryID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id FROM fix_groups
		WHERE library_id=? AND deleted_at IS NULL AND COALESCE(status,'')<>'修复完成'
		ORDER BY created_at DESC`, libraryID)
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

// GetFixGroup 组详情：组 + commits + 组级 links（commit 级覆盖随 commits 的 override 返回）。
func (s *Store) GetFixGroup(ctx context.Context, id string) (*FixGroup, error) {
	list, err := s.queryFixGroups(ctx, `g.deleted_at IS NULL AND g.id=?`, []any{id}, true)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	g := &list[0]
	// commits（含批次分支）
	crows, err := s.DB.QueryContext(ctx, `
		SELECT c.id,c.fix_group_id,c.batch_id,COALESCE(b.branch_name,''),
		       COALESCE(b.branch_name,''),
		       c.sha,COALESCE(c.author_name,''),COALESCE(c.author_email,''),COALESCE(c.message,''),
		       COALESCE(c.committed_at,0),COALESCE(c.files_changed,'[]'),COALESCE(c.diff_stat,''),
		       (COALESCE((SELECT TRIM(lib2.private_repo_url,'/') FROM scan_batches b2 JOIN libraries lib2 ON lib2.id=b2.library_id WHERE b2.id=c.batch_id),'') || '/commit/' || c.sha)
		FROM fix_commits c LEFT JOIN scan_batches b ON b.id=c.batch_id
		WHERE c.fix_group_id=? AND c.deleted_at IS NULL ORDER BY c.committed_at`, id)
	if err != nil {
		return nil, err
	}
	defer crows.Close()
	g.Commits = []FixCommit{}
	for crows.Next() {
		var cm FixCommit
		var files string
		if err := crows.Scan(&cm.ID, &cm.FixGroupID, &cm.BatchID, &cm.BranchName, &cm.BatchLabel,
			&cm.SHA, &cm.AuthorName, &cm.AuthorEmail, &cm.Message, &cm.CommittedAt, &files, &cm.DiffStat, &cm.CommitURL); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(files), &cm.Files)
		if cm.Files == nil {
			cm.Files = []string{}
		}
		g.Commits = append(g.Commits, cm)
	}
	if err := crows.Err(); err != nil {
		return nil, err
	}
	links, err := s.queryLinks(ctx, `l.owner_type='group' AND l.owner_id=?`, id)
	if err != nil {
		return nil, err
	}
	g.Links = links
	return g, nil
}

// GetCommitLinks 单 commit 的覆盖关联（commit 级 fix_links 行）。
func (s *Store) GetCommitLinks(ctx context.Context, commitID string) ([]FixLink, error) {
	return s.queryLinks(ctx, `l.owner_type='commit' AND l.owner_id=?`, commitID)
}

// FixLinkInput 组级确认提交的关联项。
type FixLinkInput struct {
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
}

// ConfirmFixGroup 组级确认：单事务更新状态 + 归因；links 三态——nil=不动关联，
// 非 nil（含空数组）=重写组级 dev 源 fix_links（AI 预审预选 source='ai' 不动）。
// status ∈ 修复中|修复完成；ai_precheck_* 由预审 job 维护。
func (s *Store) ConfirmFixGroup(ctx context.Context, id, status string, links []FixLinkInput, by string) (bool, error) {
	if status != "修复中" && status != "修复完成" {
		return false, fmt.Errorf("status 非法（应为 修复中|修复完成）")
	}
	g, err := s.GetFixGroup(ctx, id)
	if err != nil {
		return false, err
	}
	if g == nil {
		return false, nil
	}
	// 空组不可确认；PR 驱动组无 fix_commits 行属正常（PR 本身即修复内容），按 source='pr' 放行——与预审（ListPrecheckRetryable/retryPrecheck）口径一致。
	if len(g.Commits) == 0 && g.Source != "pr" {
		return false, fmt.Errorf("空组（无 commit）不可确认")
	}
	for _, l := range links {
		if !validTargetTypes[l.TargetType] || l.TargetID == "" {
			return false, fmt.Errorf("关联目标非法: %q", l.TargetType)
		}
		// 同库校验（权限 G3 多对象规则）：关联目标必须与组同库
		tLib, err := s.TargetLibraryID(ctx, l.TargetType, l.TargetID)
		if err != nil {
			return false, err
		}
		if tLib == "" || tLib != g.LibraryID {
			return false, fmt.Errorf("关联目标与修复组不属于同一库: %q", l.TargetType)
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	// links 三态：nil（请求未带该字段）=不动关联；非 nil（含空数组）=重写 dev 源关联。
	// DELETE 只清 source='dev'：AI 预审预选（source='ai'）不归人工确认管，不能连带抹掉。
	if links != nil {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM fix_links WHERE owner_type='group' AND owner_id=? AND source='dev'`, id); err != nil {
			return false, err
		}
		for _, l := range links {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO fix_links(id,owner_type,owner_id,target_type,target_id,source) VALUES(?,?,?,?,?,'dev')`,
				newID(), "group", id, l.TargetType, l.TargetID); err != nil {
				return false, err
			}
		}
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE fix_groups SET status=?,dev_confirmed_by=?,dev_confirmed_at=strftime('%s','now')
		WHERE id=? AND deleted_at IS NULL`, status, nz(by), id)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReopenFixGroup 重开已完成组（修复完成 → 修复中，恢复参与聚合）。
func (s *Store) ReopenFixGroup(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE fix_groups SET status='修复中' WHERE id=? AND status='修复完成' AND deleted_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MoveCommit 人工调整归组：targetGroupID 非空=并入既有组；为空=移出为独立新组（状态待确认）。
func (s *Store) MoveCommit(ctx context.Context, commitID, targetGroupID, by string) (string, error) {
	var batchID, oldGroup string
	err := s.DB.QueryRowContext(ctx,
		`SELECT batch_id,fix_group_id FROM fix_commits WHERE id=? AND deleted_at IS NULL`, commitID).
		Scan(&batchID, &oldGroup)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if targetGroupID == "" {
		// 移出：新建单 commit 组
		var libraryID, message string
		if err := s.DB.QueryRowContext(ctx,
			`SELECT b.library_id,COALESCE(c.message,'') FROM scan_batches b, fix_commits c WHERE c.id=? AND b.id=c.batch_id`,
			commitID).Scan(&libraryID, &message); err != nil {
			return "", err
		}
		title := message
		if i := strings.IndexByte(title, '\n'); i >= 0 {
			title = title[:i]
		}
		if title == "" {
			title = commitID
		}
		targetGroupID = newID()
		if _, err := s.DB.ExecContext(ctx,
			`INSERT INTO fix_groups(id,library_id,title,status) VALUES(?,?,?,'待确认')`,
			targetGroupID, libraryID, title); err != nil {
			return "", err
		}
	} else {
		// 同库校验（权限 G3 多对象规则，修跨库 bug）：目标组必须与 commit 同库，否则 400
		var commitLib, targetLib string
		if err := s.DB.QueryRowContext(ctx,
			`SELECT b.library_id FROM fix_commits c JOIN scan_batches b ON b.id=c.batch_id WHERE c.id=? AND c.deleted_at IS NULL`,
			commitID).Scan(&commitLib); err != nil {
			return "", err
		}
		if err := s.DB.QueryRowContext(ctx,
			`SELECT library_id FROM fix_groups WHERE id=? AND deleted_at IS NULL`, targetGroupID).Scan(&targetLib); err != nil {
			if err == sql.ErrNoRows {
				return "", fmt.Errorf("目标修复组不存在")
			}
			return "", err
		}
		if commitLib != targetLib {
			return "", fmt.Errorf("目标修复组与 commit 不属于同一库，不能并入")
		}
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE fix_commits SET fix_group_id=? WHERE id=?`, targetGroupID, commitID); err != nil {
		return "", err
	}
	// 移出后旧组空了则自动软删（0-commit 空组无意义）
	var remain int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fix_commits WHERE fix_group_id=? AND deleted_at IS NULL`, oldGroup).Scan(&remain); err != nil {
		return "", err
	}
	if remain == 0 {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fix_groups SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, oldGroup); err != nil {
			return "", err
		}
	}
	return targetGroupID, nil
}

// LinkCandidates 修复组确认四个多选下拉的候选：该库未闭环四类条目。
type LinkCandidate struct {
	ID    string `json:"id"`
	Key   string `json:"key"`
	Title string `json:"title"`
}

// ListLinkCandidates 返回四类候选清单（key + title + id）。
func (s *Store) ListLinkCandidates(ctx context.Context, libraryID string) (map[string][]LinkCandidate, error) {
	out := map[string][]LinkCandidate{
		"whitebox_finding": {}, "whitebox_demo": {}, "blackbox_case": {}, "graybox_case": {},
	}
	queries := map[string]string{
		"whitebox_finding": `SELECT f.id,f.finding_key,f.title FROM whitebox_findings f
			JOIN scan_batches b ON b.id=f.batch_id
			WHERE b.library_id=? AND f.deleted_at IS NULL AND b.deleted_at IS NULL
			  AND COALESCE(f.dev_verdict,'')<>'非问题'
			ORDER BY f.finding_key`,
		"whitebox_demo": `SELECT t.id,t.case_key,COALESCE(t.title,'') FROM whitebox_demos t
			JOIN scan_batches b ON b.id=t.batch_id
			WHERE b.library_id=? AND t.deleted_at IS NULL AND b.deleted_at IS NULL ORDER BY t.case_key`,
		"blackbox_case": `SELECT t.id,t.case_key,t.title FROM blackbox_cases t
			JOIN scan_batches b ON b.id=t.batch_id
			WHERE b.library_id=? AND t.deleted_at IS NULL AND b.deleted_at IS NULL ORDER BY t.case_key`,
		"graybox_case": `SELECT t.id,t.case_key,COALESCE(t.title,'') FROM graybox_cases t
			JOIN scan_batches b ON b.id=t.batch_id
			WHERE b.library_id=? AND t.deleted_at IS NULL AND b.deleted_at IS NULL ORDER BY t.case_key`,
	}
	for typ, q := range queries {
		rows, err := s.DB.QueryContext(ctx, q, libraryID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c LinkCandidate
			if err := rows.Scan(&c.ID, &c.Key, &c.Title); err != nil {
				rows.Close()
				return nil, err
			}
			out[typ] = append(out[typ], c)
		}
		rows.Close()
	}
	return out, nil
}

func splitNonEmpty(s string) []string {
	if s == "" {
		return []string{}
	}
	parts := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" && p != "_" {
			parts = append(parts, p)
		}
	}
	return parts
}

// SetCommitLinks 设置单 commit 的覆盖关联（commit 级 fix_links，source=dev；读取时该 commit 用自己的关联替代组级）。
// 同库校验（权限 G3 多对象规则）：关联目标必须与 commit 同库。
func (s *Store) SetCommitLinks(ctx context.Context, commitID string, links []FixLinkInput) error {
	commitLib, err := s.CommitLibraryID(ctx, commitID)
	if err != nil {
		return err
	}
	if commitLib == "" {
		return fmt.Errorf("commit 不存在")
	}
	for _, l := range links {
		if !validTargetTypes[l.TargetType] || l.TargetID == "" {
			return fmt.Errorf("关联目标非法: %q", l.TargetType)
		}
		tLib, err := s.TargetLibraryID(ctx, l.TargetType, l.TargetID)
		if err != nil {
			return err
		}
		if tLib == "" || tLib != commitLib {
			return fmt.Errorf("关联目标与 commit 不属于同一库: %q", l.TargetType)
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM fix_links WHERE owner_type='commit' AND owner_id=?`, commitID); err != nil {
		return err
	}
	for _, l := range links {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO fix_links(id,owner_type,owner_id,target_type,target_id,source) VALUES(?,?,?,?,?,'dev')`,
			newID(), "commit", commitID, l.TargetType, l.TargetID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteFixGroup 人工删组（软删；组内 commit 保留但随组不可见）。
func (s *Store) DeleteFixGroup(ctx context.Context, id string) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE fix_groups SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AddGroupLink 给修复组添加一条组级关联（source=dev；同目标已存在则幂等返回 false=已存在）。
// 同库校验（权限 G3 多对象规则，修跨库 bug）：关联目标必须与组同库。
func (s *Store) AddGroupLink(ctx context.Context, groupID, targetType, targetID string) (bool, error) {
	if !validTargetTypes[targetType] || targetID == "" {
		return false, fmt.Errorf("关联目标非法: %q", targetType)
	}
	var gLib string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT library_id FROM fix_groups WHERE id=? AND deleted_at IS NULL`, groupID).Scan(&gLib); err != nil {
		if err == sql.ErrNoRows {
			return false, fmt.Errorf("修复组不存在")
		}
		return false, err
	}
	tLib, err := s.TargetLibraryID(ctx, targetType, targetID)
	if err != nil {
		return false, err
	}
	if tLib == "" {
		return false, fmt.Errorf("关联目标不存在")
	}
	if tLib != gLib {
		return false, fmt.Errorf("关联目标与修复组不属于同一库")
	}
	var dup int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fix_links WHERE owner_type='group' AND owner_id=? AND target_type=? AND target_id=?`,
		groupID, targetType, targetID).Scan(&dup); err != nil {
		return false, err
	}
	if dup > 0 {
		return false, nil
	}
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO fix_links(id,owner_type,owner_id,target_type,target_id,source) VALUES(?,?,?,?,?,'dev')`,
		newID(), "group", groupID, targetType, targetID); err != nil {
		return false, err
	}
	return true, nil
}

// RemoveGroupLink 移除一条组级关联（返回是否删除）。
func (s *Store) RemoveGroupLink(ctx context.Context, groupID, targetType, targetID string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `
		DELETE FROM fix_links WHERE owner_type='group' AND owner_id=? AND target_type=? AND target_id=?`,
		groupID, targetType, targetID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---------- PR 驱动组（spec docs/pr-driven-fixgroups.md，D1/D3/状态联动） ----------

// FindGroupByPRURL 按 (library_id, pr_url) 找未删除组 id（部分唯一索引保证最多一条；无则返回 ""）。
func (s *Store) FindGroupByPRURL(ctx context.Context, libraryID, prURL string) (string, error) {
	prURL = NormalizePRURL(prURL)
	var id string
	err := s.DB.QueryRowContext(ctx, `
		SELECT id FROM fix_groups WHERE library_id=? AND pr_url=? AND deleted_at IS NULL`,
		libraryID, prURL).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

// FindGroupByCommitSHAs 过渡期 sha 去重：PR commit 命中存量扫描组（source='commit'）则返回组 id。
// commit_scan 关闭后新修复不再入 B 仓扫描组，长期去重靠 pr_url 唯一索引（spec D3）。
func (s *Store) FindGroupByCommitSHAs(ctx context.Context, libraryID string, shas []string) (string, error) {
	if len(shas) == 0 {
		return "", nil
	}
	ph := ""
	args := []any{libraryID}
	for i, sha := range shas {
		if i > 0 {
			ph += ","
		}
		ph += "?"
		args = append(args, sha)
	}
	var gid string
	err := s.DB.QueryRowContext(ctx, `
		SELECT c.fix_group_id FROM fix_commits c
		JOIN fix_groups g ON g.id=c.fix_group_id AND g.deleted_at IS NULL
		WHERE g.library_id=? AND c.deleted_at IS NULL AND c.sha IN (`+ph+`)
		ORDER BY c.committed_at DESC LIMIT 1`, args...).Scan(&gid)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return gid, err
}

// CreatePRGroup 新建 PR 驱动组（初始待确认）。返回组 id。
func (s *Store) CreatePRGroup(ctx context.Context, libraryID, title, prURL string, prNumber int, baseBranch string, commitCount int) (string, error) {
	prURL = NormalizePRURL(prURL) // 写入侧归一（FindGroupByPRURL/SetPRGroupID 读侧已归一，两处必须同口径）
	id := newID()
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO fix_groups(id,library_id,title,status,source,pr_url,pr_number,pr_base_branch,pr_commit_count)
		VALUES(?,?,?,'待确认','pr',?,?,?,?)`,
		id, libraryID, title, nz(prURL), nzi(prNumber), nz(baseBranch), commitCount)
	if err != nil {
		return "", err
	}
	return id, nil
}

// AttachPRToGroup 把 PR 并入既有组：更新组代表 PR 信息（最新 PR 优先），并回写 upstream_prs.fix_group_id。
// UpsertPRAuto 只在组为空时写组 id，换组/并组必须显式回写（spec 核验修正 2）。
// 值变化守卫（2026-10-23 评审修复）：四个字段任一实际变化才写 fix_groups——无条件 UPDATE 会触发
// trg_fix_groups_updated 刷 updated_at，AI 并组判定缓存（pair_state=双方 updated_at 拼接，迁移0032）被每轮击穿。
// commitCount<0 表示本轮 PR commits 拉取失败、计数未知：跳过 pr_commit_count 更新（防瞬态清零），其他字段照更。
// 注意：无论 fix_groups 是否写入，SetPRGroupID 回写 upstream_prs 都要执行（与组更新解耦）。
func (s *Store) AttachPRToGroup(ctx context.Context, groupID, prURL string, prNumber int, baseBranch string, commitCount int) error {
	prURL = NormalizePRURL(prURL) // 写入侧归一（与 CreatePRGroup 同口径）
	var err error
	if commitCount >= 0 {
		_, err = s.DB.ExecContext(ctx, `
			UPDATE fix_groups SET pr_url=?,pr_number=?,pr_base_branch=?,pr_commit_count=?
			WHERE id=? AND deleted_at IS NULL
			  AND (COALESCE(pr_url,'') IS NOT COALESCE(?, '')
			    OR COALESCE(pr_number,0) IS NOT COALESCE(?, 0)
			    OR COALESCE(pr_base_branch,'') IS NOT COALESCE(?, '')
			    OR pr_commit_count IS NOT ?)`,
			nz(prURL), nzi(prNumber), nz(baseBranch), commitCount, groupID,
			nz(prURL), nzi(prNumber), nz(baseBranch), commitCount)
	} else {
		_, err = s.DB.ExecContext(ctx, `
			UPDATE fix_groups SET pr_url=?,pr_number=?,pr_base_branch=?
			WHERE id=? AND deleted_at IS NULL
			  AND (COALESCE(pr_url,'') IS NOT COALESCE(?, '')
			    OR COALESCE(pr_number,0) IS NOT COALESCE(?, 0)
			    OR COALESCE(pr_base_branch,'') IS NOT COALESCE(?, ''))`,
			nz(prURL), nzi(prNumber), nz(baseBranch), groupID,
			nz(prURL), nzi(prNumber), nz(baseBranch))
	}
	if err != nil {
		return err
	}
	return s.SetPRGroupID(ctx, groupID, prURL)
}

// SetPRGroupID 显式回写 PR 所属组（按 pr_url 定位，且限定组所属库——同 URL 曾因归属漂移
// 在多库仓里存在多行，仅按 URL 会把别库的行也改写，2026-10-26 ni 行被 bp 组污染实证）。
// 值变化守卫（2026-10-23 性能批次）：fix_group_id 未变时不写——每轮同步对每个在跟踪 PR 无条件重写
// 会刷 updated_at 并产生无用 WAL 写放大。
func (s *Store) SetPRGroupID(ctx context.Context, groupID, prURL string) error {
	prURL = NormalizePRURL(prURL)
	_, err := s.DB.ExecContext(ctx, `
		UPDATE upstream_prs SET fix_group_id=? WHERE pr_url=? AND deleted_at IS NULL
		  AND library_id=(SELECT library_id FROM fix_groups WHERE id=?)
		  AND COALESCE(fix_group_id,'') != COALESCE(?, '')`, groupID, prURL, groupID, groupID)
	return err
}

// sqlExecer *sql.DB 与 *sql.Tx 共有的执行接口（事务内复用同一状态规则用）。
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// SetGroupStatusFromPR PR 状态联动组状态（spec 4.8）：已合入→修复完成（既成事实，未确认也推进）；
// 已关闭（未合入）→ 修复完成回退修复中；评审中不动。条目 links 仍以人工确认为准。
func (s *Store) SetGroupStatusFromPR(ctx context.Context, groupID, prStatus string) error {
	return setGroupStatusFromPR(ctx, s.DB, groupID, prStatus)
}

// setGroupStatusFromPR 与 SetGroupStatusFromPR 同规则，execer 可传事务（MergeGroupInto 事务末尾重算用）。
func setGroupStatusFromPR(ctx context.Context, ex sqlExecer, groupID, prStatus string) error {
	var err error
	switch prStatus {
	case "已合入":
		_, err = ex.ExecContext(ctx, `
			UPDATE fix_groups SET status='修复完成' WHERE id=? AND deleted_at IS NULL AND status<>'修复完成'`, groupID)
	case "已关闭":
		// spec D5：closed（未合入）→ 组回「修复中」。覆盖两种情形：
		// 曾「修复完成」被回退；或组内 PR 全部关闭未合入（多为重发替代），不能停「待确认」。
		// 兄弟守卫：组内已有「已合入」PR（修复已上岸）时不回退——closed 多为废弃的重发副本，
		// 且同步按序逐条处理，无守卫时终态依赖处理顺序会 flap。
		_, err = ex.ExecContext(ctx, `
			UPDATE fix_groups SET status='修复中'
			WHERE id=? AND deleted_at IS NULL AND status IN ('待确认','修复完成')
			  AND NOT EXISTS (SELECT 1 FROM upstream_prs p
			    WHERE p.fix_group_id=fix_groups.id AND p.deleted_at IS NULL AND p.status='已合入')`, groupID)
	}
	return err
}

// PRGroupBrief AI 并组判定的最小信息。
type PRGroupBrief struct {
	ID        string
	Title     string
	PRURL     string
	PRNumber  int
	UpdatedAt int64 // 组 updated_at（并组判定缓存 pair_state 失效判断用）
}

// ListOpenPRGroups 库下未完成的 PR 驱动组（AI 同修复并组候选池），按创建时间升序。
func (s *Store) ListOpenPRGroups(ctx context.Context, libID string) ([]PRGroupBrief, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id,title,COALESCE(pr_url,''),COALESCE(pr_number,0),updated_at FROM fix_groups
		WHERE library_id=? AND source='pr' AND deleted_at IS NULL AND status<>'修复完成' ORDER BY created_at`, libID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PRGroupBrief{}
	for rows.Next() {
		var g PRGroupBrief
		if err := rows.Scan(&g.ID, &g.Title, &g.PRURL, &g.PRNumber, &g.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// MergeGroupInto 把 source 组并入 target 组（PR 组重排用）：组级 links 随迁（按 target_type+target_id 去重，
// dev 优先、其次最早）；upstream_prs 改挂 target；代表 PR 信息刷新为 target 最新并随迁入 PR 状态重算；
// source 组软删。人工确认/AI 预审结果保留在 target 上。并发双跑时后到者事务内读不到存活 source 即放弃。
// 返回是否成功（target/source 不存在、已删或跨库返回 false）。
func (s *Store) MergeGroupInto(ctx context.Context, targetID, sourceID string) (bool, error) {
	var tLib, sLib string
	err := s.DB.QueryRowContext(ctx, `SELECT library_id FROM fix_groups WHERE id=? AND deleted_at IS NULL`, targetID).Scan(&tLib)
	if err != nil {
		return false, err
	}
	err = s.DB.QueryRowContext(ctx, `SELECT library_id FROM fix_groups WHERE id=? AND deleted_at IS NULL`, sourceID).Scan(&sLib)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if tLib != sLib {
		return false, fmt.Errorf("跨库不允许并组")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	// 事务内重读 source 行并校验 deleted_at：并发双跑时后到者读不到存活 source 即放弃，
	// 防 pr_commit_count 双倍累加（SQLite 单写者 + WAL 快照失效兜底，此处为显式守卫）。
	var srcCount int
	var srcDeleted sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT pr_commit_count, deleted_at FROM fix_groups WHERE id=?`, sourceID).Scan(&srcCount, &srcDeleted)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if srcDeleted.Valid {
		return false, nil // source 已被并发合并软删，放弃本次合并
	}
	// links 随迁
	if _, err := tx.ExecContext(ctx,
		`UPDATE fix_links SET owner_id=? WHERE owner_type='group' AND owner_id=?`, targetID, sourceID); err != nil {
		return false, err
	}
	// 去重（同 target 只留一条）：保留策略 source='dev' 优先、其次 created_at 最早。
	// 勿用 MIN(id)——UUID 字典序无序，同 target 有人工+AI 两条时会随机删掉一条（且 fix_links 物理删除无回收站）。
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM fix_links WHERE owner_type='group' AND owner_id=? AND id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (
					PARTITION BY target_type, target_id
					ORDER BY (source='dev') DESC, created_at ASC, id ASC
				) AS rn
				FROM fix_links WHERE owner_type='group' AND owner_id=?
			) WHERE rn > 1)`,
		targetID, targetID); err != nil {
		return false, err
	}
	// PR 随迁
	if _, err := tx.ExecContext(ctx,
		`UPDATE upstream_prs SET fix_group_id=? WHERE fix_group_id=? AND deleted_at IS NULL`, targetID, sourceID); err != nil {
		return false, err
	}
	// 先软删 source：否则下一步把 target 代表 pr_url 刷成 source 的 PR 地址时，
	// 与仍存活的 source 行撞 (library_id, pr_url) 部分唯一索引。
	if _, err := tx.ExecContext(ctx,
		`UPDATE fix_groups SET deleted_at=strftime('%s','now') WHERE id=?`, sourceID); err != nil {
		return false, err
	}
	// target 代表 PR 信息刷新为最新 PR + commit 合计（计数用事务内重读的 source 值，不二次查表）
	if _, err := tx.ExecContext(ctx, `
		UPDATE fix_groups SET
			pr_url=COALESCE((SELECT p.pr_url FROM upstream_prs p WHERE p.fix_group_id=? AND p.deleted_at IS NULL ORDER BY p.created_at DESC LIMIT 1), pr_url),
			pr_number=COALESCE((SELECT CAST(substr(p.pr_url, instr(p.pr_url,'merge_requests/')+15) AS INTEGER) FROM upstream_prs p WHERE p.fix_group_id=? AND p.deleted_at IS NULL AND p.pr_url LIKE '%merge_requests/%' ORDER BY p.created_at DESC LIMIT 1), pr_number),
			pr_base_branch=COALESCE((SELECT p.target_branch FROM upstream_prs p WHERE p.fix_group_id=? AND p.deleted_at IS NULL ORDER BY p.created_at DESC LIMIT 1), pr_base_branch),
			pr_commit_count=pr_commit_count+?
		WHERE id=?`, targetID, targetID, targetID, srcCount, targetID); err != nil {
		return false, err
	}
	// 并组后按组内最新 PR 状态重算 target 组状态（与 SetGroupStatusFromPR 同规则，同事务内生效）
	var latestPRStatus string
	switch err := tx.QueryRowContext(ctx, `
		SELECT status FROM upstream_prs WHERE fix_group_id=? AND deleted_at IS NULL
		ORDER BY created_at DESC LIMIT 1`, targetID).Scan(&latestPRStatus); {
	case err == sql.ErrNoRows: // 组内无 PR（纯 commit 组人工并组），不动状态
	case err != nil:
		return false, err
	default:
		if err := setGroupStatusFromPR(ctx, tx, targetID, latestPRStatus); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}
