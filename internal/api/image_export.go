// 含图片 Excel 的异步生成器：由 exporttask 单 worker 调用，避免嵌图工作簿拖垮在线请求。
package api

import (
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"time"

	"github.com/xuri/excelize/v2"

	"scanfix/internal/store"
)

type imageExportCell struct {
	row, col int
	path     string
}

type imageExportSheet struct {
	name    string
	headers []string
	rows    [][]string
	images  []imageExportCell
}

// BuildImageXLSX 实现 exporttask.ImageXLSXBuilder；返回下载文件名。
func (s *Server) BuildImageXLSX(ctx context.Context, dest, source string, f store.ExportFilter, attachments []store.ExportAttachment) (string, error) {
	byOwner := map[string][]store.ExportAttachment{}
	for _, a := range attachments {
		byOwner[a.OwnerID] = append(byOwner[a.OwnerID], a)
	}
	ordered, err := s.st.ExportOrderedCaseIDs(ctx, source, f)
	if err != nil {
		return "", err
	}
	var sheets []imageExportSheet
	switch source {
	case "batch":
		d, err := s.st.ExportBatch(ctx, f.BatchID)
		if err != nil {
			return "", err
		}
		sheets = []imageExportSheet{
			{name: "白盒问题", headers: whiteboxFullHeaders, rows: d.Whitebox},
			{name: "白盒Demo", headers: batchDemoHeaders, rows: d.Demos, images: imageCells(batchDemoHeaders, d.Demos, ordered["whitebox_demo"], byOwner)},
			{name: "黑盒用例", headers: blackboxFullHeaders, rows: d.Blackbox, images: imageCells(blackboxFullHeaders, d.Blackbox, ordered["blackbox_case"], byOwner)},
			{name: "灰盒用例", headers: batchGrayboxHeaders, rows: d.Graybox, images: imageCells(batchGrayboxHeaders, d.Graybox, ordered["graybox_case"], byOwner)},
			{name: "确认问题", headers: batchConfirmedHeaders, rows: d.Confirmed},
		}
	case "blackbox":
		rows, err := s.st.ExportBlackboxRows(ctx, f)
		if err != nil {
			return "", err
		}
		sheets = []imageExportSheet{{name: "Sheet1", headers: blackboxFullHeaders, rows: rows,
			images: imageCells(blackboxFullHeaders, rows, ordered["blackbox_case"], byOwner)}}
	case "demo", "graybox":
		typ := store.CaseDemo
		headers, owner := demoFullHeaders, "whitebox_demo"
		if source == "graybox" {
			typ, headers, owner = store.CaseGraybox, grayboxFullHeaders, "graybox_case"
		}
		rows, err := s.st.ExportCaseRows(ctx, typ, f)
		if err != nil {
			return "", err
		}
		sheets = []imageExportSheet{{name: "Sheet1", headers: headers, rows: rows,
			images: imageCells(headers, rows, ordered[owner], byOwner)}}
	default:
		return "", fmt.Errorf("不支持的含图片表格类型 %q", source)
	}
	if err := writeImageWorkbook(ctx, dest, sheets); err != nil {
		return "", err
	}
	cn := store.ExportSourceLabel(source)
	if source == "batch" {
		if libID, err := s.st.BatchLibraryID(ctx, f.BatchID); err == nil {
			if lib, err := s.st.GetLibrary(ctx, libID); err == nil && lib != nil {
				cn += "-" + lib.Name
			}
		}
		if b, err := s.st.GetBatch(ctx, f.BatchID); err == nil && b != nil {
			cn += "-" + b.BranchName
		}
	} else {
		scope, _ := s.exportNameScope(ctx, f.LibraryID, f.Vendor)
		cn += scope
	}
	return fmt.Sprintf("scanfix-%s-含图片-%s.xlsx", safeFilePart(cn), time.Now().Format("20060102-1504")), nil
}

// imageCells 按现有导出行序映射图片，保持旧版每格最多 4 张的兼容行为。
func imageCells(headers []string, rows [][]string, ids []string, byOwner map[string][]store.ExportAttachment) []imageExportCell {
	col := -1
	for i, h := range headers {
		if h == "测试图片" {
			col = i
		}
	}
	if col < 0 {
		return nil
	}
	out := []imageExportCell{}
	for i := range rows {
		if i >= len(ids) {
			break
		}
		for j, a := range byOwner[ids[i]] {
			if j >= 4 {
				break
			}
			out = append(out, imageExportCell{row: i, col: col, path: store.AttachmentPath(a.Filename)})
		}
	}
	return out
}

func exportImageDims(path string) (int, int) {
	fh, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer fh.Close()
	cfg, _, err := image.DecodeConfig(fh)
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

func writeImageWorkbook(ctx context.Context, dest string, sheets []imageExportSheet) error {
	f := excelize.NewFile()
	defer f.Close()
	first := f.GetSheetName(0)
	for si, sh := range sheets {
		if err := ctx.Err(); err != nil {
			return err
		}
		sheet := sh.name
		if si == 0 {
			if sheet != first {
				_ = f.SetSheetName(first, sheet)
			}
		} else if _, err := f.NewSheet(sheet); err != nil {
			return err
		}
		head := make([]any, len(sh.headers))
		for i, h := range sh.headers {
			head[i] = h
		}
		if err := f.SetSheetRow(sheet, "A1", &head); err != nil {
			return err
		}
		bold, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
		if err == nil {
			endCol, _ := excelize.ColumnNumberToName(len(sh.headers))
			_ = f.SetCellStyle(sheet, "A1", endCol+"1", bold)
		}
		for i, row := range sh.rows {
			cells := make([]any, len(row))
			for j, v := range row {
				cells[j] = v
			}
			cell, _ := excelize.CoordinatesToCellName(1, i+2)
			if err := f.SetSheetRow(sheet, cell, &cells); err != nil {
				return err
			}
		}
		_ = f.SetPanes(sheet, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"})
		byRow := map[int][]imageExportCell{}
		for _, im := range sh.images {
			byRow[im.row] = append(byRow[im.row], im)
		}
		imgSeen := 0
		for rowIdx, imgs := range byRow {
			rowNum := rowIdx + 2
			_ = f.SetRowHeight(sheet, rowNum, 72)
			for j, im := range imgs {
				imgSeen++
				if imgSeen%20 == 0 {
					if err := ctx.Err(); err != nil {
						return err
					}
				}
				sc := 1.0
				if w0, h0 := exportImageDims(im.path); w0 > 0 && h0 > 0 {
					sc = math.Min(110.0/float64(w0), 66.0/float64(h0))
					if sc > 1 {
						sc = 1
					}
				}
				cell, _ := excelize.CoordinatesToCellName(im.col+1, rowNum)
				// 文件不可读/格式不支持时保持原兼容行为：跳过该图片，不中断整个工作簿。
				_ = f.AddPicture(sheet, cell, im.path, &excelize.GraphicOptions{
					OffsetX: 2 + j*115, OffsetY: 3, ScaleX: sc, ScaleY: sc, LockAspectRatio: true,
				})
			}
		}
		widths := make([]float64, len(sh.headers))
		for i, h := range sh.headers {
			widths[i] = dispWidth(h)
		}
		for _, row := range sh.rows {
			for j, v := range row {
				if j < len(widths) && dispWidth(v) > widths[j] {
					widths[j] = dispWidth(v)
				}
			}
		}
		for i, wd := range widths {
			if wd > 60 {
				wd = 60
			}
			col, _ := excelize.ColumnNumberToName(i + 1)
			_ = f.SetColWidth(sheet, col, col, wd+2)
		}
	}
	fh, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Write(fh); err != nil {
		_ = fh.Close()
		return err
	}
	return fh.Close()
}
