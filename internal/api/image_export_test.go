package api

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"scanfix/internal/store"
)

const onePixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

func TestImageXLSXTaskGeneratesEmbeddedWorkbook(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	store.UploadDir = t.TempDir()
	png, err := base64.StdEncoding.DecodeString(onePixelPNG)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.UploadDir, "real.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.st.CreateAttachment(ctx, &store.Attachment{OwnerType: "whitebox_demo", OwnerID: env.demoA,
		Filename: "real.png", OriginalName: "真机截图.png", Size: int64(len(png))}); err != nil {
		t.Fatal(err)
	}
	admin := env.as(t, "admin")
	code, body := env.do(t, "POST", "/api/export-tasks", admin,
		map[string]string{"source": "batch", "output_type": "xlsx", "batch_id": env.batchA})
	if code != 202 {
		t.Fatalf("创建含图片表格任务=%d %s", code, body)
	}
	var task store.ExportTask
	_ = json.Unmarshal(body, &task)
	if task.OutputType != store.ExportOutputXLSX || !strings.Contains(task.Name, "含图片") {
		t.Fatalf("任务输出类型/名称错误: %+v", task)
	}
	if done, err := env.exporter.RunOnce(ctx); err != nil || !done {
		t.Fatalf("含图片表格执行失败: %v", err)
	}
	got, _ := env.st.GetExportTask(ctx, task.ID)
	if got.Status != "succeeded" || got.OutputType != store.ExportOutputXLSX || !strings.Contains(got.FileName, "含图片") || !strings.Contains(got.FileName, "lib-a") {
		t.Fatalf("含图片表格未完成: %+v", got)
	}
	zr, err := zip.OpenReader(got.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	media, drawings := 0, 0
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "xl/media/") {
			media++
		}
		if strings.HasPrefix(f.Name, "xl/drawings/drawing") && strings.HasSuffix(f.Name, ".xml") {
			drawings++
		}
	}
	if media == 0 || drawings == 0 {
		t.Fatalf("工作簿没有实际嵌图: media=%d drawings=%d", media, drawings)
	}
	code, body = env.do(t, "GET", "/api/export-tasks/"+task.ID+"/file", admin, nil)
	if code != 200 || len(body) < 2 || string(body[:2]) != "PK" {
		t.Fatalf("含图片表格下载不是 xlsx: code=%d bytes=%d", code, len(body))
	}
}

func TestImageXLSXRejectsUnknownOutputType(t *testing.T) {
	env := newHTTPEnv(t)
	admin := env.as(t, "admin")
	code, _ := env.do(t, "POST", "/api/export-tasks", admin, map[string]string{"source": "demo", "output_type": "pdf", "batch_id": env.batchA})
	if code != 400 {
		t.Fatalf("未知产物类型应 400: %d", code)
	}
}

func TestImageCellsStableAcrossSameKeyBatches(t *testing.T) {
	env := newHTTPEnv(t)
	ctx := context.Background()
	branch := "br_same_key"
	b, err := env.st.CreateBatch(ctx, env.libA, store.BatchInput{BranchName: &branch}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.st.DB.ExecContext(ctx, `UPDATE scan_batches SET created_at=1000 WHERE id IN (?,?)`, env.batchA, b.ID); err != nil {
		t.Fatal(err)
	}
	// 两批次同 created_at、同 case_key；id 是唯一 tiebreaker，图片必须逐行跟随该顺序。
	if _, err := env.st.DB.ExecContext(ctx, `INSERT INTO whitebox_demos(id,batch_id,case_key,title) VALUES('aaa-demo',?,'BUG-DEMO-0001','另一批')`, b.ID); err != nil {
		t.Fatal(err)
	}
	ordered, err := env.st.ExportOrderedCaseIDs(ctx, "demo", store.ExportFilter{LibraryID: env.libA})
	if err != nil {
		t.Fatal(err)
	}
	ids := ordered["whitebox_demo"]
	if len(ids) != 2 || ids[0] != "aaa-demo" || ids[1] != env.demoA {
		t.Fatalf("同编号批次排序不确定: %v", ids)
	}
	byOwner := map[string][]store.ExportAttachment{
		"aaa-demo": {{OwnerID: "aaa-demo", Filename: "aaa.png"}},
		env.demoA:  {{OwnerID: env.demoA, Filename: "original.png"}},
	}
	cells := imageCells(batchDemoHeaders, [][]string{{"row0"}, {"row1"}}, ids, byOwner)
	if len(cells) != 2 || filepath.Base(cells[0].path) != "aaa.png" || filepath.Base(cells[1].path) != "original.png" {
		t.Fatalf("图片未按唯一顺序逐行映射: %+v", cells)
	}
}
