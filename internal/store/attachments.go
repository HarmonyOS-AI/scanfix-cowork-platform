// 图片附件（模仿姊妹工程 issue_attachments）：多态挂载 4+1 详情页问题附图 + fix_round 复核附图 + 反馈消息图片。
// 文件本体存 UploadDir（data/uploads/，main 启动时按 DB 路径推导赋值），本表存元数据。
package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"time"
)

// UploadDir 附件文件存储目录（main 启动时赋值：<db 目录>/uploads）。
var UploadDir = filepath.Join("data", "uploads")

// AttachmentOwnerTypes 合法挂载对象（4+1 详情条目 + 修复轮次复核附图）。
var AttachmentOwnerTypes = map[string]bool{
	"whitebox_finding": true, "whitebox_demo": true, "blackbox_case": true,
	"graybox_case": true, "fix_round": true, "feedback_message": true,
}

// Attachment 图片附件元数据。
type Attachment struct {
	ID           string `json:"id"`
	OwnerType    string `json:"owner_type"`
	OwnerID      string `json:"owner_id"`
	Filename     string `json:"-"` // 存储文件名（不外发，走 /api/attachments/{id}/file 读取）
	OriginalName string `json:"original_name"`
	ContentType  string `json:"content_type"`
	Size         int64  `json:"size"`
	CreatedBy    string `json:"created_by"`
	CreatedAt    int64  `json:"created_at"`
}

// AttachmentPath 附件磁盘路径。
func AttachmentPath(filename string) string {
	return filepath.Join(UploadDir, filename)
}

// attachmentsByOwners 各对象附件（ownerID → 附件列表，按时间升序；导出嵌图按行取文件路径用）。
func (s *Store) attachmentsByOwners(ctx context.Context, ownerType string, ownerIDs []string) (map[string][]Attachment, error) {
	out := map[string][]Attachment{}
	if len(ownerIDs) == 0 {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT owner_id, id, filename, original_name, COALESCE(content_type,''), size,
		       COALESCE(created_by,''), created_at
		FROM attachments
		WHERE owner_type=? AND deleted_at IS NULL AND owner_id IN (SELECT value FROM json_each(?))
		ORDER BY owner_id, created_at`, ownerType, toJSON(ownerIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var oid string
		var a Attachment
		if err := rows.Scan(&oid, &a.ID, &a.Filename, &a.OriginalName,
			&a.ContentType, &a.Size, &a.CreatedBy, &a.CreatedAt); err != nil {
			return nil, err
		}
		out[oid] = append(out[oid], a)
	}
	return out, rows.Err()
}

// CreateAttachment 登记附件元数据。
func (s *Store) CreateAttachment(ctx context.Context, a *Attachment) error {
	a.ID = newID()
	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO attachments(id, owner_type, owner_id, filename, original_name, content_type, size, created_by)
		VALUES(?,?,?,?,?,?,?,?)`,
		a.ID, a.OwnerType, a.OwnerID, a.Filename, a.OriginalName, a.ContentType, a.Size, a.CreatedBy)
	return err
}

// ListAttachments 某对象的附件列表（按时间升序）。
func (s *Store) ListAttachments(ctx context.Context, ownerType, ownerID string) ([]Attachment, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, owner_type, owner_id, filename, original_name, COALESCE(content_type,''), size,
		       COALESCE(created_by,''), created_at
		FROM attachments WHERE owner_type=? AND owner_id=? AND deleted_at IS NULL ORDER BY created_at`,
		ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Attachment{}
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.ID, &a.OwnerType, &a.OwnerID, &a.Filename, &a.OriginalName,
			&a.ContentType, &a.Size, &a.CreatedBy, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAttachment 单个附件（读取/删除用；"" = 不存在）。
func (s *Store) GetAttachment(ctx context.Context, id string) (*Attachment, error) {
	var a Attachment
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, owner_type, owner_id, filename, original_name, COALESCE(content_type,''), size,
		       COALESCE(created_by,''), created_at
		FROM attachments WHERE id=? AND deleted_at IS NULL`, id).
		Scan(&a.ID, &a.OwnerType, &a.OwnerID, &a.Filename, &a.OriginalName,
			&a.ContentType, &a.Size, &a.CreatedBy, &a.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// DeleteAttachment 软删附件（文件本体保留在磁盘，软删口径与全库一致）。
func (s *Store) DeleteAttachment(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE attachments SET deleted_at=? WHERE id=? AND deleted_at IS NULL`, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
