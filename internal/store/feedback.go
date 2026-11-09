// 验收反馈与复核：库/验收问题反馈主题 + 只追加消息 + 多轮状态机。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	FeedbackPendingReview = "待复核"
	FeedbackPendingVendor = "待供应商反馈"
	FeedbackReviewed      = "已复核"
)

const feedbackBodyMax = 10000

// FeedbackMessage 一条反馈消息；不提供编辑/删除，author_role 记录发言时角色。
type FeedbackMessage struct {
	ID         string `json:"id"`
	ThreadID   string `json:"thread_id"`
	Body       string `json:"body"`
	Author     string `json:"author"`
	AuthorRole string `json:"author_role"`
	CreatedAt  int64  `json:"created_at"`
}

// FeedbackThread 反馈主题；验收问题引用为文本 id，删除问题后清空引用但保留反馈历史。
type FeedbackThread struct {
	ID                string            `json:"id"`
	FeedbackNo        int               `json:"feedback_no"` // 库内创建序号（按 created_at,rowid 递增，不随回复/删除改写）
	LibraryID         string            `json:"library_id"`
	AcceptanceIssueID string            `json:"acceptance_issue_id"`
	Status            string            `json:"status"`
	Assignee          string            `json:"assignee"`
	CreatedBy         string            `json:"created_by"`
	ReviewedBy        string            `json:"reviewed_by"`
	ReviewedAt        int64             `json:"reviewed_at"`
	CreatedAt         int64             `json:"created_at"`
	UpdatedAt         int64             `json:"updated_at"`
	Messages          []FeedbackMessage `json:"messages"`
}

func feedbackBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return "", fmt.Errorf("反馈内容不能为空")
	}
	if utf8.RuneCountInString(body) > feedbackBodyMax {
		return "", fmt.Errorf("反馈内容不能超过 %d 字", feedbackBodyMax)
	}
	return body, nil
}

const feedbackThreadCols = `id,(SELECT COUNT(*) FROM feedback_threads f2
	WHERE f2.library_id=feedback_threads.library_id
	AND (f2.created_at<feedback_threads.created_at OR (f2.created_at=feedback_threads.created_at AND f2.rowid<=feedback_threads.rowid))) AS feedback_no,library_id,acceptance_issue_id,status,assignee,created_by,reviewed_by,COALESCE(reviewed_at,0),created_at,updated_at`

func scanFeedbackThread(sc interface{ Scan(...any) error }) (*FeedbackThread, error) {
	var t FeedbackThread
	if err := sc.Scan(&t.ID, &t.FeedbackNo, &t.LibraryID, &t.AcceptanceIssueID, &t.Status, &t.Assignee,
		&t.CreatedBy, &t.ReviewedBy, &t.ReviewedAt, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, err
	}
	return &t, nil
}

func feedbackMessages(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, ids []string) (map[string][]FeedbackMessage, error) {
	out := map[string][]FeedbackMessage{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT id,thread_id,body,author,author_role,created_at FROM feedback_messages
		WHERE deleted_at IS NULL AND thread_id IN (SELECT value FROM json_each(?))
		ORDER BY created_at,id`, toJSON(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m FeedbackMessage
		if err := rows.Scan(&m.ID, &m.ThreadID, &m.Body, &m.Author, &m.AuthorRole, &m.CreatedAt); err != nil {
			return nil, err
		}
		out[m.ThreadID] = append(out[m.ThreadID], m)
	}
	return out, rows.Err()
}

// GetFeedbackThread 主题详情（不存在返回 nil,nil），消息按时间升序。
func (s *Store) GetFeedbackThread(ctx context.Context, id string) (*FeedbackThread, error) {
	t, err := scanFeedbackThread(s.DB.QueryRowContext(ctx,
		`SELECT `+feedbackThreadCols+` FROM feedback_threads WHERE id=? AND deleted_at IS NULL`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	mm, err := feedbackMessages(ctx, s.DB, []string{id})
	if err != nil {
		return nil, err
	}
	t.Messages = mm[id]
	if t.Messages == nil {
		t.Messages = []FeedbackMessage{}
	}
	return t, nil
}

// ListLibraryFeedback 反馈聚合：issueID 空=仅库级综合反馈，非空=仅该验收问题关联反馈，两类不混列。
// 列表按最新更新时间降序；序号只表达库内创建顺序，不随该排序改变。
func (s *Store) ListLibraryFeedback(ctx context.Context, libraryID, issueID string) ([]FeedbackThread, error) {
	q := `SELECT ` + feedbackThreadCols + ` FROM feedback_threads WHERE deleted_at IS NULL AND library_id=?`
	args := []any{libraryID}
	if issueID != "" {
		q += ` AND acceptance_issue_id=?`
		args = append(args, issueID)
	} else {
		q += ` AND acceptance_issue_id=''`
	}
	q += ` ORDER BY updated_at DESC,created_at DESC,rowid DESC`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	out := []FeedbackThread{}
	ids := []string{}
	for rows.Next() {
		t, err := scanFeedbackThread(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, *t)
		ids = append(ids, t.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mm, err := feedbackMessages(ctx, s.DB, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Messages = mm[out[i].ID]
		if out[i].Messages == nil {
			out[i].Messages = []FeedbackMessage{}
		}
	}
	return out, nil
}

// CreateFeedbackThread 新建主题和首条消息（单事务）；待复核人=指派的平台验收人→实际平台验收人→admin。
func (s *Store) CreateFeedbackThread(ctx context.Context, libraryID, issueID, body, author, role string) (*FeedbackThread, error) {
	body, err := feedbackBody(body)
	if err != nil {
		return nil, err
	}
	lib, err := s.GetLibrary(ctx, libraryID)
	if err != nil || lib == nil {
		return nil, err
	}
	if issueID != "" {
		var owner string
		err := s.DB.QueryRowContext(ctx, `SELECT library_id FROM acceptance_issues WHERE id=? AND deleted_at IS NULL`, issueID).Scan(&owner)
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("关联验收问题不存在")
		}
		if err != nil {
			return nil, err
		}
		if owner != libraryID {
			return nil, fmt.Errorf("关联验收问题不属于该库")
		}
	}
	// 供应商 test_owner 不能成为复核人；无平台验收人时留空，待办计算回退 admin。
	assignee := ""
	if a, err := s.GetLibraryAcceptance(ctx, libraryID); err != nil {
		return nil, err
	} else if a != nil {
		if a.AcceptedBy != "" {
			assignee = a.AcceptedBy
		}
		if a.Assignee != "" {
			assignee = a.Assignee
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	id, mid := newID(), newID()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO feedback_threads(id,library_id,acceptance_issue_id,status,assignee,created_by,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, id, libraryID, issueID, FeedbackPendingReview, assignee, author, now, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO feedback_messages(id,thread_id,body,author,author_role,created_at) VALUES(?,?,?,?,?,?)`,
		mid, id, body, author, role, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetFeedbackThread(ctx, id)
}

// ReplyFeedback 追加回复。平台可要求补充；供应商回复一律回到待复核并清掉上一轮复核结论。
func (s *Store) ReplyFeedback(ctx context.Context, id, body, author, role string, fromPlatform, needMore bool) (*FeedbackThread, error) {
	body, err := feedbackBody(body)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	cur, err := scanFeedbackThread(tx.QueryRowContext(ctx,
		`SELECT `+feedbackThreadCols+` FROM feedback_threads WHERE id=? AND deleted_at IS NULL`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO feedback_messages(id,thread_id,body,author,author_role,created_at) VALUES(?,?,?,?,?,?)`,
		newID(), id, body, author, role, now); err != nil {
		return nil, err
	}
	next := cur.Status
	reviewedBy, reviewedAt := cur.ReviewedBy, cur.ReviewedAt
	if !fromPlatform {
		next, reviewedBy, reviewedAt = FeedbackPendingReview, "", int64(0)
	} else if needMore {
		next, reviewedBy, reviewedAt = FeedbackPendingVendor, "", int64(0)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE feedback_threads SET status=?,reviewed_by=?,reviewed_at=?,updated_at=? WHERE id=?`,
		next, reviewedBy, nzi64(reviewedAt), now, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetFeedbackThread(ctx, id)
}

// ReviewFeedback 完成复核并追加复核意见（必填，单事务）。
func (s *Store) ReviewFeedback(ctx context.Context, id, body, author, role string) (*FeedbackThread, error) {
	body, err := feedbackBody(body)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	_, err = scanFeedbackThread(tx.QueryRowContext(ctx,
		`SELECT `+feedbackThreadCols+` FROM feedback_threads WHERE id=? AND deleted_at IS NULL`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO feedback_messages(id,thread_id,body,author,author_role,created_at) VALUES(?,?,?,?,?,?)`,
		newID(), id, body, author, role, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE feedback_threads SET status=?,reviewed_by=?,reviewed_at=?,updated_at=? WHERE id=?`,
		FeedbackReviewed, author, now, now, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetFeedbackThread(ctx, id)
}

// FeedbackThreadLibraryID 主题 → 库（读/写权限与审计归属用）。
func (s *Store) FeedbackThreadLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx, `SELECT library_id FROM feedback_threads WHERE id=? AND deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}

// FeedbackMessageLibraryID 消息附件 → 库。
func (s *Store) FeedbackMessageLibraryID(ctx context.Context, id string) (string, error) {
	var libID string
	err := s.DB.QueryRowContext(ctx, `SELECT t.library_id FROM feedback_messages m
		JOIN feedback_threads t ON t.id=m.thread_id AND t.deleted_at IS NULL
		WHERE m.id=? AND m.deleted_at IS NULL`, id).Scan(&libID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return libID, err
}
