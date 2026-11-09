// 图片附件 API（模仿姊妹工程 attachments）：
// GET /api/attachments?owner_type=&owner_id= 列表（登录+可见）
// POST /api/attachments?owner_type=&owner_id= 上传（dev/test + 库写门；feedback_message 走反馈责任人/平台验收门）
// GET /api/attachments/{id}/file 读取（登录+可见）；DELETE /api/attachments/{id}（同上传门禁，软删）
package api

import (
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// 允许的图片 MIME 类型（从文件头检测，不信扩展名）。
// 上传白名单保持 jpeg/png/gif；附件 ZIP 原样打包，不再经过 Excel 嵌图。
var allowedImageTypes = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/gif": true,
}

// attachOwnerLib 附件挂载对象 → 归属库 id（fix_round 两跳：轮次 → 挂载对象 → 库；"" = 对象不存在）。
func (s *Server) attachOwnerLib(r *http.Request, ownerType, ownerID string) (string, error) {
	if ownerType == "fix_round" {
		ot, oid, err := s.st.RoundOwnerRef(r.Context(), ownerID)
		if err != nil || ot == "" {
			return "", err
		}
		ownerType, ownerID = ot, oid
	}
	if ownerType == "feedback_message" {
		return s.st.FeedbackMessageLibraryID(r.Context(), ownerID)
	}
	return s.st.TargetLibraryID(r.Context(), ownerType, ownerID)
}

// attachGate 附件权限门：write=false 校验可见（读），write=true 还要 dev/test 角色 + 库可写。
// 返回 false 时已写响应。
func (s *Server) attachGate(w http.ResponseWriter, r *http.Request, ownerType, ownerID string, write bool) bool {
	id := auth.FromContext(r.Context())
	if !store.AttachmentOwnerTypes[ownerType] || ownerID == "" {
		writeErr(w, 400, "owner_type/owner_id 非法")
		return false
	}
	if write && !id.CanConfirmAsDev() && !id.CanConfirmAsTest() {
		writeErr(w, 403, "只读角色不能执行写操作")
		return false
	}
	libID, err := s.attachOwnerLib(r, ownerType, ownerID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if libID == "" {
		writeErr(w, 404, "资源不存在")
		return false
	}
	vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return false
	}
	if !libVisible(id, vendorID) {
		s.denyAudit(r, id, "read", libID, "attachment", ownerID)
		writeErr(w, 404, "资源不存在")
		return false
	}
	if write && ownerType == "feedback_message" {
		// 反馈图片不走通用库写门：供应商还必须是对应责任人，平台仅 test/admin。
		lib, err := s.st.GetLibrary(r.Context(), libID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return false
		}
		if !canFeedbackWrite(id, lib) {
			if id.IsVendor() {
				s.denyAudit(r, id, "write", libID, "attachment", ownerID)
			}
			writeErr(w, 403, "无权为该反馈上传图片")
			return false
		}
		return true
	}
	if write && !id.CanWriteLibrary(vendorID) {
		if id.IsVendor() {
			s.denyAudit(r, id, "write", libID, "attachment", ownerID)
		}
		writeErr(w, 403, "无权操作该库的数据")
		return false
	}
	return true
}

// listAttachments GET /api/attachments?owner_type=&owner_id=
func (s *Server) listAttachments(w http.ResponseWriter, r *http.Request) {
	ownerType := r.URL.Query().Get("owner_type")
	ownerID := r.URL.Query().Get("owner_id")
	if !s.attachGate(w, r, ownerType, ownerID, false) {
		return
	}
	atts, err := s.st.ListAttachments(r.Context(), ownerType, ownerID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, atts)
}

// uploadAttachment POST /api/attachments?owner_type=&owner_id=（multipart/form-data，字段名 file）
func (s *Server) uploadAttachment(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	ownerType := r.URL.Query().Get("owner_type")
	ownerID := r.URL.Query().Get("owner_id")
	if !s.attachGate(w, r, ownerType, ownerID, true) {
		return
	}
	// body 上限 11MB（给 multipart 边界留开销），文件 ≤10MB
	r.Body = http.MaxBytesReader(w, r.Body, 11<<20)
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		writeErr(w, 400, "文件过大或格式错误（最大 10MB）")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "缺少 file 字段")
		return
	}
	defer file.Close()
	if header.Size > 10<<20 {
		writeErr(w, 400, "文件过大（最大 10MB）")
		return
	}
	// 内容类型从文件头检测
	buf := make([]byte, 512)
	n, _ := file.Read(buf)
	contentType := http.DetectContentType(buf[:n])
	if !allowedImageTypes[contentType] {
		writeErr(w, 400, "仅支持图片文件(jpg/png/gif)")
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		writeErr(w, 500, "文件读取失败")
		return
	}
	if err := os.MkdirAll(store.UploadDir, 0o755); err != nil {
		writeErr(w, 500, "创建上传目录失败")
		return
	}
	filename := uuid.NewString() + filepath.Ext(header.Filename)
	dstPath := store.AttachmentPath(filename)
	dst, err := os.Create(dstPath)
	if err != nil {
		writeErr(w, 500, "保存文件失败")
		return
	}
	defer dst.Close()
	written, err := io.Copy(dst, file)
	if err != nil {
		os.Remove(dstPath)
		writeErr(w, 500, "写入文件失败")
		return
	}
	a := &store.Attachment{
		OwnerType: ownerType, OwnerID: ownerID,
		Filename: filename, OriginalName: header.Filename,
		ContentType: contentType, Size: written, CreatedBy: id.Username,
	}
	if err := s.st.CreateAttachment(r.Context(), a); err != nil {
		os.Remove(dstPath)
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "attachment_upload", "attachment", a.ID, map[string]any{
		"owner_type": ownerType, "owner_id": ownerID, "name": a.OriginalName, "size": a.Size,
	})
	writeJSON(w, 201, a)
}

// serveAttachment GET /api/attachments/{id}/file
func (s *Server) serveAttachment(w http.ResponseWriter, r *http.Request) {
	a, err := s.st.GetAttachment(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if a == nil {
		writeErr(w, 404, "附件不存在")
		return
	}
	if !s.attachGate(w, r, a.OwnerType, a.OwnerID, false) {
		return
	}
	w.Header().Set("Content-Type", a.ContentType)
	// 附件需登录可见，不允许共享缓存（CDN/代理）存储
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, store.AttachmentPath(a.Filename))
}

// deleteAttachment DELETE /api/attachments/{id}（软删；磁盘文件保留）
func (s *Server) deleteAttachment(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	a, err := s.st.GetAttachment(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if a == nil {
		writeErr(w, 404, "附件不存在")
		return
	}
	if !s.attachGate(w, r, a.OwnerType, a.OwnerID, true) {
		return
	}
	if err := s.st.DeleteAttachment(r.Context(), a.ID); err == sql.ErrNoRows {
		writeErr(w, 404, "附件不存在")
		return
	} else if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.st.Audit(r.Context(), id.Username, "attachment_delete", "attachment", a.ID, map[string]any{
		"owner_type": a.OwnerType, "owner_id": a.OwnerID, "name": a.OriginalName,
	})
	writeJSON(w, 200, map[string]string{"status": "ok"})
}
