// 图片附件 attachments 元数据 CRUD 测试（internal/store/attachments.go）。
// 文件本体不落盘（UploadDir 仅路径拼接），此处只测元数据的登记/列表/单查/软删。
package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"scanfix/internal/store"
)

func TestAttachmentsCRUD(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	fid := mustRoundFinding(t, s, batchID, "A01")

	// 登记两条附件（同对象）
	a1 := &store.Attachment{
		OwnerType: "whitebox_finding", OwnerID: fid,
		Filename: "store-1.png", OriginalName: "截图一.png", ContentType: "image/png",
		Size: 1234, CreatedBy: "dev1",
	}
	if err := s.CreateAttachment(ctx, a1); err != nil {
		t.Fatalf("登记附件失败: %v", err)
	}
	if a1.ID == "" {
		t.Fatal("登记后应回填 id")
	}
	a2 := &store.Attachment{
		OwnerType: "whitebox_finding", OwnerID: fid,
		Filename: "store-2.png", OriginalName: "截图二.png", ContentType: "image/png",
		Size: 56, CreatedBy: "test1",
	}
	if err := s.CreateAttachment(ctx, a2); err != nil {
		t.Fatal(err)
	}

	// 列表：两条，字段逐一回读（created_at 可能同秒，不依赖顺序）
	list, err := s.ListAttachments(ctx, "whitebox_finding", fid)
	if err != nil || len(list) != 2 {
		t.Fatalf("列附件失败: err=%v len=%d", err, len(list))
	}
	byID := map[string]store.Attachment{}
	for _, a := range list {
		byID[a.ID] = a
	}
	got := byID[a1.ID]
	if got.OriginalName != "截图一.png" || got.Filename != "store-1.png" ||
		got.ContentType != "image/png" || got.Size != 1234 || got.CreatedBy != "dev1" || got.CreatedAt == 0 {
		t.Fatalf("附件字段回读不符: %+v", got)
	}
	if byID[a2.ID].CreatedBy != "test1" || byID[a2.ID].Size != 56 {
		t.Fatalf("第二条附件字段不符: %+v", byID[a2.ID])
	}

	// 他对象/他类型的列表互不可见
	if other, _ := s.ListAttachments(ctx, "blackbox_case", fid); len(other) != 0 {
		t.Fatalf("不同 owner_type 不应串列: %+v", other)
	}

	// 单查：命中字段齐全；不存在 → nil,nil 不报错
	one, err := s.GetAttachment(ctx, a1.ID)
	if err != nil || one == nil {
		t.Fatalf("单查附件失败: one=%v err=%v", one, err)
	}
	if one.OwnerType != "whitebox_finding" || one.OwnerID != fid || one.OriginalName != "截图一.png" {
		t.Fatalf("单查字段不符: %+v", one)
	}
	if miss, err := s.GetAttachment(ctx, "no-such-id"); err != nil || miss != nil {
		t.Fatalf("不存在附件应返回 nil,nil: %v %v", miss, err)
	}

	// 软删：列表少一条；重复删除 → sql.ErrNoRows；单查不可见
	if err := s.DeleteAttachment(ctx, a1.ID); err != nil {
		t.Fatalf("删除附件失败: %v", err)
	}
	if list, _ = s.ListAttachments(ctx, "whitebox_finding", fid); len(list) != 1 || list[0].ID != a2.ID {
		t.Fatalf("删后应只剩第二条: %+v", list)
	}
	if err := s.DeleteAttachment(ctx, a1.ID); err != sql.ErrNoRows {
		t.Fatalf("重复删除应 ErrNoRows: %v", err)
	}
	if gone, err := s.GetAttachment(ctx, a1.ID); err != nil || gone != nil {
		t.Fatalf("已删附件单查应为 nil: %v %v", gone, err)
	}
	if n := countAlive(t, s, "attachments"); n != 1 {
		t.Fatalf("存活附件=%d, want 1", n)
	}
}

func TestAttachmentPath(t *testing.T) {
	// 存储路径 = UploadDir + 文件名（存储文件名不外发，读取走 /api/attachments/{id}/file）
	if got := store.AttachmentPath("x/y.png"); got != filepath.Join(store.UploadDir, "x", "y.png") {
		t.Fatalf("AttachmentPath 不符: %q", got)
	}
}
