// 修复轮次（模仿姊妹工程 fix_rounds）：多态挂载 4 类发现条目/问题单。
// 开发新增/编辑/删除轮次（编辑已复核轮次会重置回「待测试复核」）；测试复核最新一轮。
// 问题（whitebox_finding）最新轮状态反哺综合状态（见 deriveFindingStatus）。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// FixRound 修复轮次。
type FixRound struct {
	ID         string `json:"id"`
	OwnerType  string `json:"owner_type"`
	OwnerID    string `json:"owner_id"`
	RoundNo    int    `json:"round_no"`
	FixType    string `json:"fix_type"`   // lib/用例/无需修复/未修复
	FixPlan    string `json:"fix_plan"`   // 修复方案
	FixResult  string `json:"fix_result"` // 修复结果
	IssueURL   string `json:"issue_url"`  // 关联 issue 链接（手填）
	PRURL      string `json:"pr_url"`     // 关联 PR（下拉选或手填）
	Status     string `json:"status"`     // 待测试复核/修复成功/修复失败
	ReviewNote string `json:"review_note"`
	ReviewedBy string `json:"reviewed_by"`
	ReviewedAt int64  `json:"reviewed_at"`
	CreatedBy  string `json:"created_by"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

// RoundOwnerTypes 合法挂载对象（与 fix_links.target_type 四类条目同集）。
var RoundOwnerTypes = map[string]bool{
	"whitebox_finding": true, "whitebox_demo": true, "blackbox_case": true, "graybox_case": true,
}

const roundCols = `id, owner_type, owner_id, round_no,
	COALESCE(fix_type,''), COALESCE(fix_plan,''), COALESCE(fix_result,''),
	COALESCE(issue_url,''), COALESCE(pr_url,''), status,
	COALESCE(review_note,''), COALESCE(reviewed_by,''), COALESCE(reviewed_at,0),
	COALESCE(created_by,''), created_at, updated_at`

func scanRound(rows *sql.Rows) (FixRound, error) {
	var r FixRound
	err := rows.Scan(&r.ID, &r.OwnerType, &r.OwnerID, &r.RoundNo,
		&r.FixType, &r.FixPlan, &r.FixResult, &r.IssueURL, &r.PRURL, &r.Status,
		&r.ReviewNote, &r.ReviewedBy, &r.ReviewedAt, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

// ListRounds 某对象的全部轮次（按轮次号升序）。
func (s *Store) ListRounds(ctx context.Context, ownerType, ownerID string) ([]FixRound, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+roundCols+` FROM fix_rounds WHERE owner_type=? AND owner_id=? AND deleted_at IS NULL ORDER BY round_no`,
		ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FixRound{}
	for rows.Next() {
		r, err := scanRound(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RoundOwnerExists 挂载对象存在性校验（防悬空轮次）。
func (s *Store) RoundOwnerExists(ctx context.Context, ownerType, ownerID string) (bool, error) {
	tbl := map[string]string{
		"whitebox_finding": "whitebox_findings", "whitebox_demo": "whitebox_demos",
		"blackbox_case": "blackbox_cases", "graybox_case": "graybox_cases",
	}[ownerType]
	if tbl == "" {
		return false, nil
	}
	var n int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM `+tbl+` WHERE id=? AND deleted_at IS NULL`, ownerID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// RoundInput 新增/编辑轮次的可填字段。
type RoundInput struct {
	FixType   string `json:"fix_type"`
	FixPlan   string `json:"fix_plan"`
	FixResult string `json:"fix_result"`
	IssueURL  string `json:"issue_url"`
	PRURL     string `json:"pr_url"`
}

// valid 字段校验（修复类别枚举；URL 长度兜底）。
func (in RoundInput) valid() error {
	switch in.FixType {
	case "", "lib", "用例", "无需修复", "未修复":
	default:
		return fmt.Errorf("修复类别非法: %s", in.FixType)
	}
	if len(in.IssueURL) > 500 || len(in.PRURL) > 500 {
		return fmt.Errorf("链接过长")
	}
	return nil
}

// CreateRound 新增一轮（轮次号 MAX+1，状态固定「待测试复核」，复核字段清空）。
func (s *Store) CreateRound(ctx context.Context, ownerType, ownerID string, in RoundInput, by string) (string, error) {
	if !RoundOwnerTypes[ownerType] {
		return "", fmt.Errorf("owner_type 非法: %s", ownerType)
	}
	if err := in.valid(); err != nil {
		return "", err
	}
	var no int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(round_no),0)+1 FROM fix_rounds WHERE owner_type=? AND owner_id=? AND deleted_at IS NULL`,
		ownerType, ownerID).Scan(&no); err != nil {
		return "", err
	}
	id := newID()
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO fix_rounds(id, owner_type, owner_id, round_no, fix_type, fix_plan, fix_result, issue_url, pr_url, status, created_by)
		VALUES(?,?,?,?,?,?,?,?,?, '待测试复核', ?)`,
		id, ownerType, ownerID, no, nz(in.FixType), nz(in.FixPlan), nz(in.FixResult),
		nz(strings.TrimSpace(in.IssueURL)), nz(strings.TrimSpace(in.PRURL)), by)
	return id, err
}

// UpdateRound 编辑轮次：重置回「待测试复核」并清复核字段（内容变了需重新复核）。
func (s *Store) UpdateRound(ctx context.Context, id string, in RoundInput) error {
	if err := in.valid(); err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, `
		UPDATE fix_rounds SET fix_type=?, fix_plan=?, fix_result=?, issue_url=?, pr_url=?,
		       status='待测试复核', review_note=NULL, reviewed_by=NULL, reviewed_at=NULL
		WHERE id=? AND deleted_at IS NULL`,
		nz(in.FixType), nz(in.FixPlan), nz(in.FixResult),
		nz(strings.TrimSpace(in.IssueURL)), nz(strings.TrimSpace(in.PRURL)), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeleteRound 软删一轮。
func (s *Store) DeleteRound(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE fix_rounds SET deleted_at=? WHERE id=? AND deleted_at IS NULL`, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ReviewRound 测试复核：status 仅 修复成功/修复失败；失败必须填意见（喂给下一轮重修参考）。
func (s *Store) ReviewRound(ctx context.Context, id, status, note, by string) error {
	if status != "修复成功" && status != "修复失败" {
		return fmt.Errorf("复核状态非法: %s", status)
	}
	if status == "修复失败" && strings.TrimSpace(note) == "" {
		return fmt.Errorf("修复失败必须填写复核意见")
	}
	res, err := s.DB.ExecContext(ctx, `
		UPDATE fix_rounds SET status=?, review_note=?, reviewed_by=?, reviewed_at=?
		WHERE id=? AND deleted_at IS NULL`,
		status, nz(strings.TrimSpace(note)), by, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// RoundOwnerRef 轮次 → 挂载对象（api 权限门解析归属库用；"" = 轮次不存在）。
func (s *Store) RoundOwnerRef(ctx context.Context, id string) (ownerType, ownerID string, err error) {
	err = s.DB.QueryRowContext(ctx,
		`SELECT owner_type, owner_id FROM fix_rounds WHERE id=? AND deleted_at IS NULL`, id).
		Scan(&ownerType, &ownerID)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	return ownerType, ownerID, err
}

// roundsTextBatch 各对象的修复轮次摘要（ownerID → 多行文本，每行「第N轮｜状态｜修复结果（复核意见：…）」；
// 导出单列展示多轮修复过程。空 ids 返回空 map（调用方始终显式传 id 集，防全表扫）。
func (s *Store) roundsTextBatch(ctx context.Context, ownerType string, ownerIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ownerIDs) == 0 {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT owner_id, round_no, status, COALESCE(fix_result,''), COALESCE(review_note,''),
		       COALESCE(reviewed_by,''), COALESCE(reviewed_at,0)
		FROM fix_rounds
		WHERE owner_type=? AND deleted_at IS NULL AND owner_id IN (SELECT value FROM json_each(?))
		ORDER BY owner_id, round_no`, ownerType, toJSON(ownerIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var oid, st, res, note, rvBy string
		var no int
		var rvAt int64
		if err := rows.Scan(&oid, &no, &st, &res, &note, &rvBy, &rvAt); err != nil {
			return nil, err
		}
		line := fmt.Sprintf("第%d轮｜%s", no, st)
		if res != "" {
			line += "｜" + res
		}
		if rvBy != "" || note != "" {
			seg := "（复核"
			if rvBy != "" {
				seg += " " + rvBy
				if rvAt > 0 {
					seg += "·" + time.Unix(rvAt, 0).Format("01-02 15:04")
				}
			}
			if note != "" {
				seg += "：" + note
			}
			line += seg + "）"
		}
		if out[oid] != "" {
			out[oid] += "\n"
		}
		out[oid] += line
	}
	return out, rows.Err()
}

// roundsLinksBatch 各对象轮次的关联链接（ownerID → [关联issue 多行, 关联PR 多行]，每行「第N轮 URL」；
// 导出拆独立两列用，不混入轮次摘要文本）。空 ids 返回空 map。
func (s *Store) roundsLinksBatch(ctx context.Context, ownerType string, ownerIDs []string) (map[string][2]string, error) {
	out := map[string][2]string{}
	if len(ownerIDs) == 0 {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT owner_id, round_no, COALESCE(issue_url,''), COALESCE(pr_url,'')
		FROM fix_rounds
		WHERE owner_type=? AND deleted_at IS NULL AND owner_id IN (SELECT value FROM json_each(?))
		ORDER BY owner_id, round_no`, ownerType, toJSON(ownerIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	add := func(cur, line string) string {
		if cur == "" {
			return line
		}
		return cur + "\n" + line
	}
	for rows.Next() {
		var oid, iu, pu string
		var no int
		if err := rows.Scan(&oid, &no, &iu, &pu); err != nil {
			return nil, err
		}
		pair := out[oid]
		if iu != "" {
			pair[0] = add(pair[0], fmt.Sprintf("第%d轮 %s", no, iu))
		}
		if pu != "" {
			pair[1] = add(pair[1], fmt.Sprintf("第%d轮 %s", no, pu))
		}
		out[oid] = pair
	}
	return out, rows.Err()
}

// LatestRoundStatus 某对象最新一轮的状态（无轮次返回 ""）。综合状态派生用。
func (s *Store) LatestRoundStatus(ctx context.Context, ownerType, ownerID string) (string, error) {
	var st string
	err := s.DB.QueryRowContext(ctx, `
		SELECT status FROM fix_rounds WHERE owner_type=? AND owner_id=? AND deleted_at IS NULL
		ORDER BY round_no DESC LIMIT 1`, ownerType, ownerID).Scan(&st)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return st, err
}

// latestRoundStatusBatch 批量取各问题的最新轮状态（findingID → status；问题总表派生用，防 N+1）。
// 空切片=全部问题（漏斗场景）；ids 走 json_each 传参（避免 IN 占位符超 SQLite 变量上限）。
func (s *Store) latestRoundStatusBatch(ctx context.Context, findingIDs []string) (map[string]string, error) {
	out := map[string]string{}
	filter := ""
	args := []any{}
	if len(findingIDs) > 0 {
		filter = ` AND r.owner_id IN (SELECT value FROM json_each(?))`
		args = append(args, toJSON(findingIDs))
	}
	// 相关子查询取每 owner 的最大 round_no 行
	rows, err := s.DB.QueryContext(ctx, `
		SELECT r.owner_id, r.status FROM fix_rounds r
		WHERE r.owner_type='whitebox_finding' AND r.deleted_at IS NULL`+filter+`
		  AND r.round_no = (SELECT MAX(r2.round_no) FROM fix_rounds r2
		    WHERE r2.owner_type=r.owner_type AND r2.owner_id=r.owner_id AND r2.deleted_at IS NULL)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}
