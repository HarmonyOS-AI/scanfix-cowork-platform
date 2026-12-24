// 项目验收：库验收状态（1:1）+ 验收问题（N:1）+ 验收页聚合与导出。
// 编辑角色为 admin/我方 test（api 层把关，本层不做角色判断）；数据口径见 todo/20261104-acceptance.md。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// 验收状态三态（2026-11-04 拍板）。
const (
	AccStatusNone = "未验收"
	AccStatusPass = "通过"
	AccStatusFail = "不通过"
)

func validAccStatus(s string) bool {
	return s == AccStatusNone || s == AccStatusPass || s == AccStatusFail
}

// LibraryAcceptance 库验收状态（与 libraries 1:1）。
type LibraryAcceptance struct {
	ID         string `json:"id"`
	LibraryID  string `json:"library_id"`
	Status     string `json:"status"`
	Assignee   string `json:"assignee"` // 指派的测试验收人（admin 批量指派；空=未指派）
	AcceptedBy string `json:"accepted_by"`
	AcceptedAt int64  `json:"accepted_at"`
	CreatedBy  string `json:"created_by"`
	UpdatedBy  string `json:"updated_by"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

// AcceptanceIssue 验收问题（闭环不单独记人/时间，闭环变化即刷 updated_at/updated_by）。
type AcceptanceIssue struct {
	ID          string `json:"id"`
	LibraryID   string `json:"library_id"`
	Description string `json:"description"`
	IssueType   string `json:"issue_type"`   // 交付件问题 / 用例问题
	Branch      string `json:"branch"`       // 用例问题：分支（自由文本）
	Demo        string `json:"demo"`         // 用例问题：demo（自由文本，黑盒/白盒/灰盒 仅为候选）
	CaseNo      string `json:"case_no"`      // 用例问题：用例编号（自由文本）
	Verdict     string `json:"verdict"`      // 验收判定：是问题 / 非问题；统计仅算“是问题”
	VerdictNote string `json:"verdict_note"` // 判定理由：非问题必填
	Closed      bool   `json:"closed"`
	CreatedBy   string `json:"created_by"`
	UpdatedBy   string `json:"updated_by"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

// AccIssueTypes 问题类型合法取值（issue_type 控制 UI 行为，保持严格枚举；
// branch/demo/case_no 均为自由文本，黑盒/白盒/灰盒等枚举仅作前端下拉候选）。
var accIssueTypes = map[string]bool{"交付件问题": true, "用例问题": true}

// AccIssueInput 验收问题新建/编辑字段（issue_type 空=默认交付件问题；branch/demo/case_no 仅用例问题使用，均为自由文本）。
type AccIssueInput struct {
	Description string
	IssueType   string
	Branch      string
	Demo        string
	CaseNo      string
	Verdict     string
	VerdictNote string
}

// accIssueTypeOf 归一问题类型（空=交付件问题；非法值报错）。
func accIssueTypeOf(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "交付件问题", nil
	}
	if !accIssueTypes[s] {
		return "", fmt.Errorf("issue_type 非法，应为 交付件问题|用例问题")
	}
	return s, nil
}

// accVerdictOf 归一验收判定（空=是问题，兼容老数据和老客户端）。
func accVerdictOf(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "是问题", nil
	}
	if s != "是问题" && s != "非问题" {
		return "", fmt.Errorf("verdict 非法，应为 是问题|非问题")
	}
	return s, nil
}

// AccIssueUpdate 验收问题更新（指针 nil=保留原值；闭环快捷操作只传 Closed）。
type AccIssueUpdate struct {
	Description *string
	IssueType   *string
	Branch      *string
	Demo        *string
	CaseNo      *string
	Verdict     *string
	VerdictNote *string
	Closed      *bool
}

const accCols = `a.id,a.library_id,a.status,a.assignee,a.accepted_by,COALESCE(a.accepted_at,0),a.created_by,a.updated_by,a.created_at,a.updated_at`

func scanAcceptance(sc interface{ Scan(...any) error }) (*LibraryAcceptance, error) {
	var a LibraryAcceptance
	if err := sc.Scan(&a.ID, &a.LibraryID, &a.Status, &a.Assignee, &a.AcceptedBy, &a.AcceptedAt,
		&a.CreatedBy, &a.UpdatedBy, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	return &a, nil
}

// GetLibraryAcceptance 单库验收状态（无行返回 nil, nil——未验收即无记录）。
func (s *Store) GetLibraryAcceptance(ctx context.Context, libraryID string) (*LibraryAcceptance, error) {
	row := s.DB.QueryRowContext(ctx,
		`SELECT `+accCols+` FROM library_acceptances a WHERE a.library_id=? AND a.deleted_at IS NULL`, libraryID)
	a, err := scanAcceptance(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// SetAcceptance 设置库验收状态（upsert；「通过」记验收人/时间，改回其他态清空。拍板 #6：已通过的库允许再改）。
// 库不存在返回 (nil, nil)（api 层 404）。
func (s *Store) SetAcceptance(ctx context.Context, libraryID, status, by string) (*LibraryAcceptance, error) {
	if !validAccStatus(status) {
		return nil, fmt.Errorf("status 非法，应为 未验收|通过|不通过")
	}
	// 库存在性守卫（避免对已删库写状态）
	if l, err := s.GetLibrary(ctx, libraryID); err != nil {
		return nil, err
	} else if l == nil {
		return nil, nil
	}
	// 单语句 upsert：并发首写不撞 UNIQUE。软删死行仅在库删除后出现，库永不复活（UUID 新库不同 id），
	// 不会被死行挡路；且前置守卫已挡已删库，DO UPDATE 不会触达死行。
	accAt := any(nil)
	accBy := ""
	if status == AccStatusPass {
		accAt = time.Now().Unix()
		accBy = by
	}
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO library_acceptances(id,library_id,status,accepted_by,accepted_at,created_by,updated_by)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(library_id) DO UPDATE SET status=excluded.status, accepted_by=excluded.accepted_by,
		  accepted_at=excluded.accepted_at, updated_by=excluded.updated_by`,
		newID(), libraryID, status, accBy, accAt, by, by); err != nil {
		return nil, err
	}
	return s.GetLibraryAcceptance(ctx, libraryID)
}

// BulkAssignAcceptance 批量指派测试验收人（参考工作台 BulkAssignOwners 的逐库计数模式）。
// 未验收库预指派（建 status=未验收 的行）；已有行只改 assignee（status/accepted_by/accepted_at 不动，
// 指派独立于验收动作，打回后指派仍在）；assignee 空串=清除指派；库不存在/已删不计入返回数。
func (s *Store) BulkAssignAcceptance(ctx context.Context, libraryIDs []string, assignee string, by string) (int, error) {
	n := 0
	for _, id := range libraryIDs {
		res, err := s.DB.ExecContext(ctx, `
			INSERT INTO library_acceptances(id,library_id,assignee,created_by,updated_by)
			SELECT ?, l.id, ?, ?, ? FROM libraries l WHERE l.id=? AND l.deleted_at IS NULL
			ON CONFLICT(library_id) DO UPDATE SET assignee=excluded.assignee, updated_by=excluded.updated_by`,
			newID(), assignee, by, by, id)
		if err != nil {
			return n, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, nil
}

// IssueLibraryID 验收问题 → 库（"" = 不存在；policy 解析与写门审计用）。
func (s *Store) IssueLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx,
		`SELECT library_id FROM acceptance_issues WHERE id=? AND deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// CreateAcceptanceIssue 新建验收问题（issue_type 空=交付件问题；用例问题可带 branch/demo/case_no）。
func (s *Store) CreateAcceptanceIssue(ctx context.Context, libraryID string, in AccIssueInput, by string) (*AcceptanceIssue, error) {
	in.Description = strings.TrimSpace(in.Description)
	if in.Description == "" {
		return nil, fmt.Errorf("问题描述不能为空")
	}
	issueType, err := accIssueTypeOf(in.IssueType)
	if err != nil {
		return nil, err
	}
	verdict, err := accVerdictOf(in.Verdict)
	if err != nil {
		return nil, err
	}
	in.VerdictNote = strings.TrimSpace(in.VerdictNote)
	if verdict == "非问题" && in.VerdictNote == "" {
		return nil, fmt.Errorf("非问题必须填写判定理由")
	}
	if issueType != "用例问题" {
		in.Branch, in.Demo, in.CaseNo = "", "", ""
	}
	in.Demo = strings.TrimSpace(in.Demo) // 自由文本：枚举仅为前端下拉候选，后端不校验
	if l, err := s.GetLibrary(ctx, libraryID); err != nil {
		return nil, err
	} else if l == nil {
		return nil, nil // 库不存在（api 层 404，对齐仓库 404 约定）
	}
	id := newID()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT INTO acceptance_issues(id,library_id,description,issue_type,branch,demo,case_no,verdict,verdict_note,closed,created_by,updated_by)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, libraryID, in.Description, issueType, strings.TrimSpace(in.Branch), in.Demo, strings.TrimSpace(in.CaseNo),
		verdict, in.VerdictNote, b2i(verdict == "非问题"), by, by); err != nil {
		return nil, err
	}
	return s.GetAcceptanceIssue(ctx, id)
}

// GetAcceptanceIssue 单条验收问题（不存在返回 nil, nil）。
func (s *Store) GetAcceptanceIssue(ctx context.Context, id string) (*AcceptanceIssue, error) {
	row := s.DB.QueryRowContext(ctx, `
		SELECT i.id,i.library_id,i.description,i.issue_type,i.branch,i.demo,i.case_no,i.verdict,i.verdict_note,i.closed,i.created_by,i.updated_by,i.created_at,i.updated_at
		FROM acceptance_issues i WHERE i.id=? AND i.deleted_at IS NULL`, id)
	var a AcceptanceIssue
	var closed int
	if err := row.Scan(&a.ID, &a.LibraryID, &a.Description, &a.IssueType, &a.Branch, &a.Demo, &a.CaseNo, &a.Verdict, &a.VerdictNote, &closed, &a.CreatedBy, &a.UpdatedBy, &a.CreatedAt, &a.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	a.Closed = closed != 0
	return &a, nil
}

// UpdateAcceptanceIssue 更新验收问题（各字段可选，nil=保留原值；触碰 updated_by；不存在的行返回 nil）。
func (s *Store) UpdateAcceptanceIssue(ctx context.Context, id string, in AccIssueUpdate, by string) (*AcceptanceIssue, error) {
	cur, err := s.GetAcceptanceIssue(ctx, id)
	if err != nil || cur == nil {
		return cur, err
	}
	if in.Description != nil {
		if *in.Description = strings.TrimSpace(*in.Description); *in.Description == "" {
			return nil, fmt.Errorf("问题描述不能为空")
		}
		cur.Description = *in.Description
	}
	if in.VerdictNote != nil {
		cur.VerdictNote = strings.TrimSpace(*in.VerdictNote)
	}
	if in.Verdict != nil {
		v, err := accVerdictOf(*in.Verdict)
		if err != nil {
			return nil, err
		}
		previous := cur.Verdict
		cur.Verdict = v
		switch {
		case v == "非问题":
			cur.Closed = true // 非问题关闭；普通闭环/重开不再适用
		case previous == "非问题" && v == "是问题":
			cur.Closed = false // 改回有效问题，重新进入待处理
		}
	}
	if cur.Verdict == "非问题" && cur.VerdictNote == "" {
		return nil, fmt.Errorf("非问题必须填写判定理由")
	}
	if in.Closed != nil {
		if cur.Verdict == "非问题" {
			if !*in.Closed && in.Verdict == nil {
				return nil, fmt.Errorf("非问题不能直接重开，请先将判定改为是问题")
			}
			// 本次已明确改为非问题时，closed=false 不覆盖系统的非问题关闭。
		} else {
			cur.Closed = *in.Closed
		}
	}
	if in.IssueType != nil {
		t, err := accIssueTypeOf(*in.IssueType)
		if err != nil {
			return nil, err
		}
		cur.IssueType = t
	}
	if in.Branch != nil {
		cur.Branch = strings.TrimSpace(*in.Branch)
	}
	if in.Demo != nil {
		cur.Demo = strings.TrimSpace(*in.Demo) // 自由文本：枚举仅为前端下拉候选，后端不校验
	}
	if in.CaseNo != nil {
		cur.CaseNo = strings.TrimSpace(*in.CaseNo)
	}
	if cur.IssueType != "用例问题" {
		cur.Branch, cur.Demo, cur.CaseNo = "", "", ""
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE acceptance_issues SET description=?,issue_type=?,branch=?,demo=?,case_no=?,verdict=?,verdict_note=?,closed=?,updated_by=? WHERE id=? AND deleted_at IS NULL`,
		cur.Description, cur.IssueType, cur.Branch, cur.Demo, cur.CaseNo, cur.Verdict, cur.VerdictNote, b2i(cur.Closed), by, id); err != nil {
		return nil, err
	}
	return s.GetAcceptanceIssue(ctx, id)
}

// DeleteAcceptanceIssue 软删验收问题（误录删除；返回是否实际删除）；关联反馈保留并清空问题引用。
func (s *Store) DeleteAcceptanceIssue(ctx context.Context, id string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE acceptance_issues SET deleted_at=strftime('%s','now') WHERE id=? AND deleted_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE feedback_threads SET acceptance_issue_id='',updated_at=strftime('%s','now') WHERE acceptance_issue_id=? AND deleted_at IS NULL`, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------- 验收页聚合（列表一次取齐，前端分组渲染） ----------

// AccBatchInfo 批次摘要（默认批次挑选与组头显示用）。
type AccBatchInfo struct {
	ID               string `json:"id"`
	LibraryID        string `json:"library_id"`
	BranchName       string `json:"branch_name"`
	FrameworkVersion string `json:"framework_version"`
	BatchDate        string `json:"batch_date"`
	CreatedAt        int64  `json:"created_at"`
	Items            int    `json:"items"`     // 四类条目总数
	Confirmed        int    `json:"confirmed"` // 有开发/测试确认信息的条目数
	Complete         bool   `json:"complete"`  // 四类扫描数据完整（各 >0）
}

// AccLibRow 验收页一个库的聚合：库基本信息 + 验收状态 + 批次摘要 + 问题列表。
type AccLibRow struct {
	Library
	AccStatus    string            `json:"acc_status"`
	AccAssignee  string            `json:"acc_assignee"`   // 指派的测试验收人（空=未指派）
	AccBy        string            `json:"acc_by"`         // 页面/导出「测试验收人」口径：指派优先，回退实际验收人
	AccUpdatedAt int64             `json:"acc_updated_at"` // 验收状态最后修改时间（页面统一「更新时间」列的来源之一）
	AcceptedBy   string            `json:"accepted_by"`
	AcceptedAt   int64             `json:"accepted_at"`
	Batches      []AccBatchInfo    `json:"batches"`
	Issues       []AcceptanceIssue `json:"issues"`
}

// ListAcceptance 验收页全量数据（可见集过滤；一次 3 查询取齐库/验收/问题/批次摘要）。
func (s *Store) ListAcceptance(ctx context.Context, sc LibScope) ([]AccLibRow, error) {
	libs, err := s.ListLibraries(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := make([]AccLibRow, 0, len(libs))
	accByLib := map[string]*LibraryAcceptance{}
	issuesByLib := map[string][]AcceptanceIssue{}
	batchesByLib := map[string][]AccBatchInfo{}
	if len(libs) > 0 {
		// 验收状态
		args := []any{}
		cond := `a.deleted_at IS NULL` + sc.SQL("a.library_id", &args)
		rows, err := s.DB.QueryContext(ctx,
			`SELECT `+accCols+` FROM library_acceptances a WHERE `+cond, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			a, err := scanAcceptance(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			accByLib[a.LibraryID] = a
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		// 验收问题（闭环置顶的排序交给前端；这里按更新时间倒序）
		args = []any{}
		cond = `i.deleted_at IS NULL` + sc.SQL("i.library_id", &args)
		rows, err = s.DB.QueryContext(ctx, `
			SELECT i.id,i.library_id,i.description,i.issue_type,i.branch,i.demo,i.case_no,i.verdict,i.verdict_note,i.closed,i.created_by,i.updated_by,i.created_at,i.updated_at
			FROM acceptance_issues i WHERE `+cond+` ORDER BY i.updated_at DESC`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a AcceptanceIssue
			var closed int
			if err := rows.Scan(&a.ID, &a.LibraryID, &a.Description, &a.IssueType, &a.Branch, &a.Demo, &a.CaseNo, &a.Verdict, &a.VerdictNote, &closed, &a.CreatedBy, &a.UpdatedBy, &a.CreatedAt, &a.UpdatedAt); err != nil {
				rows.Close()
				return nil, err
			}
			a.Closed = closed != 0
			issuesByLib[a.LibraryID] = append(issuesByLib[a.LibraryID], a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		// 批次摘要：先取可见批次基础列，再用 4 条按 batch_id 覆盖索引单遍聚合替代「382 批 × 12 个相关子查询」
		args = []any{}
		cond = `b.deleted_at IS NULL` + sc.SQL("b.library_id", &args)
		rows, err = s.DB.QueryContext(ctx, `
			SELECT b.id,b.library_id,b.branch_name,COALESCE(b.framework_version,''),COALESCE(b.batch_date,''),b.created_at
			FROM scan_batches b WHERE `+cond+` ORDER BY b.created_at DESC`, args...)
		if err != nil {
			return nil, err
		}
		type baseBatch struct {
			id, libID, branch, fw, date string
			created                     int64
		}
		baseBatches := []baseBatch{}
		for rows.Next() {
			var bb baseBatch
			if err := rows.Scan(&bb.id, &bb.libID, &bb.branch, &bb.fw, &bb.date, &bb.created); err != nil {
				rows.Close()
				return nil, err
			}
			baseBatches = append(baseBatches, bb)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}

		type bAgg struct{ wf, wd, bb, gb, wfc, wdc, bbc, gbc int }
		aggByBatch := map[string]*bAgg{}
		aggOf := func(bid string) *bAgg {
			a := aggByBatch[bid]
			if a == nil {
				a = &bAgg{}
				aggByBatch[bid] = a
			}
			return a
		}
		// scanCols=0 表示总数+确认数两列；其余类别同理，仅用内部分表名常量
		frows, err := s.DB.QueryContext(ctx, `SELECT batch_id, COUNT(*), COALESCE(SUM(dev_confirmed_at IS NOT NULL OR test_confirmed_at IS NOT NULL),0) FROM whitebox_findings INDEXED BY idx_wf_stats_cov WHERE deleted_at IS NULL GROUP BY batch_id`)
		if err != nil {
			return nil, err
		}
		for frows.Next() {
			var bid string
			var total, conf int
			if err := frows.Scan(&bid, &total, &conf); err != nil {
				frows.Close()
				return nil, err
			}
			a := aggOf(bid)
			a.wf, a.wfc = total, conf
		}
		frows.Close()
		if err := frows.Err(); err != nil {
			return nil, err
		}
		for _, ct := range []struct {
			table, ix string
			set       func(*bAgg, int, int)
		}{
			{"whitebox_demos", "idx_wd_stats_cov", func(a *bAgg, t, c int) { a.wd, a.wdc = t, c }},
			{"blackbox_cases", "idx_bb_stats_cov", func(a *bAgg, t, c int) { a.bb, a.bbc = t, c }},
			{"graybox_cases", "idx_gb_stats_cov", func(a *bAgg, t, c int) { a.gb, a.gbc = t, c }},
		} {
			crows, err := s.DB.QueryContext(ctx, `SELECT batch_id, COUNT(*), COALESCE(SUM(dev_at IS NOT NULL OR test_at IS NOT NULL),0) FROM `+ct.table+` INDEXED BY `+ct.ix+` WHERE deleted_at IS NULL GROUP BY batch_id`)
			if err != nil {
				return nil, err
			}
			for crows.Next() {
				var bid string
				var total, conf int
				if err := crows.Scan(&bid, &total, &conf); err != nil {
					crows.Close()
					return nil, err
				}
				ct.set(aggOf(bid), total, conf)
			}
			crows.Close()
			if err := crows.Err(); err != nil {
				return nil, err
			}
		}
		for _, bb := range baseBatches {
			b := AccBatchInfo{ID: bb.id, LibraryID: bb.libID, BranchName: bb.branch, FrameworkVersion: bb.fw, BatchDate: bb.date, CreatedAt: bb.created}
			if a := aggByBatch[bb.id]; a != nil {
				b.Items = a.wf + a.wd + a.bb + a.gb
				b.Confirmed = a.wfc + a.wdc + a.bbc + a.gbc
				b.Complete = a.wf > 0 && a.wd > 0 && a.bb > 0 && a.gb > 0
			}
			batchesByLib[bb.libID] = append(batchesByLib[bb.libID], b)
		}
	}
	for _, l := range libs {
		row := AccLibRow{Library: l, Batches: batchesByLib[l.ID], Issues: issuesByLib[l.ID]}
		if a := accByLib[l.ID]; a != nil {
			row.AccStatus = a.Status
			row.AccAssignee = a.Assignee
			if a.Assignee != "" {
				row.AccBy = a.Assignee // 指派优先：当前负责验收的人
			} else {
				row.AccBy = a.AcceptedBy // 未指派回退实际验收人（置通过记录、打回清空）
			}
			row.AccUpdatedAt = a.UpdatedAt
			row.AcceptedBy = a.AcceptedBy
			row.AcceptedAt = a.AcceptedAt
		} else {
			row.AccStatus = AccStatusNone
		}
		if row.Batches == nil {
			row.Batches = []AccBatchInfo{}
		}
		if row.Issues == nil {
			row.Issues = []AcceptanceIssue{}
		}
		out = append(out, row)
	}
	return out, nil
}

// ---------- 导出 ----------

// AccExportFilter 验收导出筛选（与前端筛选条同口径：类型/标签/开发责任人/测试验收人/验收状态/闭环/验收判定/关键字）。
type AccExportFilter struct {
	Type     string
	Tags     string // 逗号分隔，任一命中
	DevOwner string
	AccBy    string // 测试验收人（acc_by 统一口径精确匹配；空=不过滤）
	Status   string // 验收状态；空=全部
	Closed   string // ''=全部 / open=未闭环 / closed=已闭环；设置后只导出命中的问题行
	Verdict  string // ''=全部 / 是问题 / 非问题；设置后只导出命中记录及对应库
	Q        string // 库名/问题描述
}

// AccExportHeaders 验收导出表头（api 层与 store 层共用同一列集，防漂移）。
var AccExportHeaders = []string{
	"库名", "库类型", "库标签", "默认批次", "开发责任人", "测试责任人",
	"验收状态", "验收人", "验收通过时间",
	"问题类型", "问题描述", "分支", "demo", "用例编号",
	"验收判定", "判定理由", "是否闭环", "问题更新时间", "问题更新人",
}

// libTagHit 库标签筛选：切分+trim 后精确相等（同前端 libHasTag 口径；「vue2,vue3」不含「vue」）。
func libTagHit(libTags, filterTags string) bool {
	own := map[string]bool{}
	for _, t := range strings.Split(libTags, ",") {
		if t = strings.TrimSpace(t); t != "" {
			own[t] = true
		}
	}
	for _, t := range strings.Split(filterTags, ",") {
		if t = strings.TrimSpace(t); t != "" && own[t] {
			return true
		}
	}
	return false
}

func (f AccExportFilter) matchLib(l Library) bool {
	if f.Type != "" && l.ProjectType != f.Type {
		return false
	}
	if f.Tags != "" && !libTagHit(l.Tags, f.Tags) {
		return false
	}
	if f.DevOwner != "" && strings.TrimSpace(l.DevOwner) != strings.TrimSpace(f.DevOwner) {
		return false
	}
	return true
}

// statusSet 解析验收状态多选（前端 msHTML 逗号拼接；空=不过滤；非法值报错防静默空导出）。
func (f AccExportFilter) statusSet() (map[string]bool, error) {
	out := map[string]bool{}
	for _, s := range strings.Split(f.Status, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if !validAccStatus(s) {
			return nil, fmt.Errorf("status 非法，应为 未验收|通过|不通过")
		}
		out[s] = true
	}
	return out, nil
}

func accClosedWant(f AccExportFilter) int {
	switch f.Closed {
	case "open":
		return 0
	case "closed":
		return 1
	}
	return -1 // 不过滤
}

// accBatchDateNum 批次日期数值化（同前端 dateNum）：仅保留数字拼成整数，非数字回退 0。
func accBatchDateNum(s string) int64 {
	n := int64(0)
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n = n*10 + int64(r-'0')
		}
	}
	return n
}

// accBatchLess 挑批次比较器（同前端排序口径）：确认多 > 批次日期新 > 四类完整 > 创建时间新；
// 全并列时返回 false（保原序，即先出现者胜，对齐 JS 稳定排序取首）。
func accBatchLess(a, b AccBatchInfo) bool {
	if b.Confirmed != a.Confirmed {
		return b.Confirmed > a.Confirmed
	}
	if da, db := accBatchDateNum(a.BatchDate), accBatchDateNum(b.BatchDate); db != da {
		return db > da
	}
	if ca, cb := b2i(a.Complete), b2i(b.Complete); cb != ca {
		return cb > ca
	}
	return b.CreatedAt > a.CreatedAt
}

// PickAccBatch 默认批次挑选（与前端 pickAccBatch 同一规则，导出「默认批次」列与页面组头共用）：
// 库属性 default_batch_id 优先；未设置时按 确认信息多 > 批次日期新 > 四类完整 > 创建时间新 挑显示候选。
// 返回 nil 表示该库无批次可挑（无批次/空切片）。
func PickAccBatch(defaultBatchID string, bs []AccBatchInfo) *AccBatchInfo {
	if len(bs) == 0 {
		return nil
	}
	for i := range bs {
		if bs[i].ID == defaultBatchID {
			return &bs[i]
		}
	}
	best := 0
	for i := 1; i < len(bs); i++ {
		if accBatchLess(bs[best], bs[i]) {
			best = i
		}
	}
	return &bs[best]
}

// ValidAccStatus 验收状态是否合法（api 层导出参数预校验用，400 优于 store 内 500）。
func ValidAccStatus(s string) bool { return validAccStatus(s) }

// ExportAcceptanceRows 验收导出行（行=库×问题，无问题库补一行问题列留空；筛选同前端口径，sc 可见集过滤）。
func (s *Store) ExportAcceptanceRows(ctx context.Context, f AccExportFilter, sc LibScope) ([][]string, error) {
	statusSet, err := f.statusSet()
	if err != nil {
		return nil, err
	}
	if f.Verdict != "" {
		if _, err := accVerdictOf(f.Verdict); err != nil {
			return nil, err
		}
	}
	rows, err := s.ListAcceptance(ctx, sc)
	if err != nil {
		return nil, err
	}
	closedWant := accClosedWant(f)
	q := strings.ToLower(f.Q)
	out := [][]string{}
	for _, r := range rows {
		if !f.matchLib(r.Library) {
			continue
		}
		if f.Status != "" && !statusSet[r.AccStatus] {
			continue
		}
		if f.AccBy != "" && strings.TrimSpace(r.AccBy) != strings.TrimSpace(f.AccBy) {
			continue
		}
		if f.Verdict != "" {
			hit := false
			for _, is := range r.Issues {
				if is.Verdict == f.Verdict {
					hit = true
					break
				}
			}
			if !hit {
				continue // 判定筛选时只保留有对应记录的库
			}
		}
		head := []string{
			r.Name, r.ProjectType, r.Tags,
			accBatchDisplay(r), r.DevOwner, r.TestOwner,
			r.AccStatus, r.AccBy, accTimeStr(r.AcceptedAt),
		} // q 口径（同前端的「库名/问题描述」）：库名命中→整库导出；否则按问题描述逐行匹配
		qHitLib := q == "" || strings.Contains(strings.ToLower(r.Name), q)
		if len(r.Issues) == 0 {
			if closedWant >= 0 || f.Verdict != "" || !qHitLib {
				continue // 闭环/判定筛选或关键字不命中时无问题库不产出空行
			}
			out = append(out, head)
			continue
		}
		for _, is := range r.Issues {
			if closedWant >= 0 && b2i(is.Closed) != closedWant {
				continue
			}
			if f.Verdict != "" && is.Verdict != f.Verdict {
				continue
			}
			if !qHitLib && q != "" && !strings.Contains(strings.ToLower(is.Description), q) {
				continue
			}
			row := append(append([]string{}, head...),
				is.IssueType, is.Description, is.Branch, is.Demo, is.CaseNo,
				is.Verdict, is.VerdictNote, closedText(is.Closed), accTimeStr(is.UpdatedAt), is.UpdatedBy)
			out = append(out, row)
		}
	}
	return out, nil
}

// accBatchDisplay 导出「默认批次」列：与页面组头同规则（库属性优先，未设置按 PickAccBatch 挑显示候选）。
func accBatchDisplay(r AccLibRow) string {
	if b := PickAccBatch(r.DefaultBatchID, r.Batches); b != nil {
		return b.BranchName
	}
	return ""
}

func closedText(closed bool) string {
	if closed {
		return "已闭环"
	}
	return "未闭环"
}

func accTimeStr(at int64) string {
	if at <= 0 {
		return ""
	}
	return time.Unix(at, 0).Format("2006-01-02 15:04")
}
