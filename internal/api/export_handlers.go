// Excel 导出（二期）：GET /api/export/whitebox.xlsx /blackbox.xlsx，
// 支持 ?batch_id= / ?library_id= 限定范围，登录即可下载。列契约对齐 VOD-SCAN export.py。
package api

import (
	"fmt"
	"net/http"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"scanfix/internal/store"
)

// 列契约：VOD-SCAN src/vodscan_web/whitebox/export.py
// （WHITEBOX 实测 20 列——其文件头注释自称 21 有误；BLACKBOX 21 列）。
var whiteboxHeaders = []string{
	"来源", "编号", "库名", "库地址", "问题类型（崩溃/功能异常）", "Checklist 分类",
	"问题描述", "文件/行号", "函数", "AI判定是否是问题", "测试判定是否是问题",
	"开发责任人", "测试责任人", "修复建议",
	"是否已提交issue", "issue链接", "issue是否已关闭",
	"是否已提交PR", "PR链接", "PR是否已合入",
}

var blackboxHeaders = []string{
	"来源", "编号", "库名", "库地址", "测试责任人", "问题类型（崩溃/功能类型）",
	"用例编号", "问题描述", "测试判定是否命中历史问题", "文件/行号", "函数",
	"用例描述", "AI判定是否是问题", "开发责任人", "修复建议",
	"是否已提交issue", "issue链接", "issue是否已关闭",
	"是否已提交PR", "PR链接", "PR是否已合入",
}

// exportWhitebox GET /api/export/whitebox.xlsx（筛选参数与问题总表一致：跟随当前筛选全量导出）
func (s *Server) exportWhitebox(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.ExportWhiteboxRows(r.Context(), parseFindingFilter(r))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.writeXLSX(w, "whitebox", whiteboxHeaders, rows)
}

// exportBlackbox GET /api/export/blackbox.xlsx
func (s *Server) exportBlackbox(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.ExportBlackboxRows(r.Context(), exportFilter(r))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.writeXLSX(w, "blackbox", blackboxHeaders, rows)
}

func exportFilter(r *http.Request) store.ExportFilter {
	return store.ExportFilter{
		BatchID:   r.URL.Query().Get("batch_id"),
		LibraryID: r.URL.Query().Get("library_id"),
	}
}

// writeXLSX 生成 xlsx 流式写响应：表头加粗 + 冻结首行 + 近似自动列宽。
func (s *Server) writeXLSX(w http.ResponseWriter, name string, headers []string, rows [][]string) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	sheet := f.GetSheetName(0)

	head := make([]any, len(headers))
	for i, h := range headers {
		head[i] = h
	}
	if err := f.SetSheetRow(sheet, "A1", &head); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	bold, err := f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err == nil {
		endCol, _ := excelize.ColumnNumberToName(len(headers))
		_ = f.SetCellStyle(sheet, "A1", endCol+"1", bold)
	}
	for i, row := range rows {
		cells := make([]any, len(row))
		for j, v := range row {
			cells[j] = v
		}
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		if err := f.SetSheetRow(sheet, cell, &cells); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	// 冻结首行
	_ = f.SetPanes(sheet, &excelize.Panes{
		Freeze:      true,
		YSplit:      1,
		TopLeftCell: "A2",
		ActivePane:  "bottomLeft",
	})
	// 近似自动列宽（CJK 按 2 计，封顶 60）
	widths := make([]float64, len(headers))
	for i, h := range headers {
		widths[i] = dispWidth(h)
	}
	for _, row := range rows {
		for j, v := range row {
			if j < len(widths) {
				if d := dispWidth(v); d > widths[j] {
					widths[j] = d
				}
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

	filename := fmt.Sprintf("%s-%s.xlsx", name, time.Now().Format("20060102"))
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))
	if err := f.Write(w); err != nil {
		// 头已写出则只能记日志级放弃（此处无日志组件，静默关闭即可）
		return
	}
}

// dispWidth 显示宽度：CJK 等宽字符按 2，其余按 1。
func dispWidth(s string) float64 {
	w := 0.0
	for _, r := range s {
		if r == '\n' {
			continue
		}
		if unicode.Is(unicode.Han, r) || utf8.RuneLen(r) > 1 {
			w += 2
		} else {
			w++
		}
	}
	return w
}
