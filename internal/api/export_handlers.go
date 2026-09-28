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

// 批次全量导出（单工作簿 5 sheet，todo/20260924.md M10）的表头：
// 白盒问题/黑盒在原契约列后追加平台列，契约列本身不动（「修复建议」=VOD-SCAN 产物，追加的「修复方案(开发)」=平台确认）。
var batchWhiteboxHeaders = append(append([]string{}, whiteboxHeaders...),
	"开发判定问题类型", "问题等级", "根因分析", "相关资料", "类型分析", "影响分析",
	"修复优先级分析", "修复方案(开发)", "说明")

var batchDemoHeaders = []string{
	"用例编号", "标题", "关联问题", "编译状态", "HAP 路径",
	"测试执行结果", "测试备注", "开发确认结果", "确认类型", "开发备注", "操作人时间",
}

var batchBlackboxHeaders = append(append([]string{}, blackboxHeaders...),
	"等级", "测试步骤", "预期结果")

var batchGrayboxHeaders = []string{
	"用例编号", "归属类", "标题",
	"测试执行结果", "测试备注", "开发确认结果", "确认类型", "开发备注", "关联问题",
}

var batchConfirmedHeaders = []string{
	"编号", "标题", "问题类型", "等级", "根因", "修复方案",
	"关联用例数", "修复组", "PR 状态",
}

// exportBatch GET /api/export/batch.xlsx?batch_id=（批次全量单工作簿 5 sheet）
func (s *Server) exportBatch(w http.ResponseWriter, r *http.Request) {
	batchID := r.URL.Query().Get("batch_id")
	if batchID == "" {
		writeErr(w, 400, "batch_id 必填")
		return
	}
	data, err := s.st.ExportBatch(r.Context(), batchID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.writeXLSXMulti(w, "batch", []xlsxSheet{
		{name: "白盒问题", headers: batchWhiteboxHeaders, rows: data.Whitebox},
		{name: "白盒Demo", headers: batchDemoHeaders, rows: data.Demos},
		{name: "黑盒用例", headers: batchBlackboxHeaders, rows: data.Blackbox},
		{name: "灰盒用例", headers: batchGrayboxHeaders, rows: data.Graybox},
		{name: "确认问题", headers: batchConfirmedHeaders, rows: data.Confirmed},
	})}

// exportLibraries GET /api/export/libraries.xlsx（工作台库列表导出；筛选参数与筛选条同口径：type/owner/tags/branch/pusher/q）
var libraryHeaders = []string{
	"库名", "类型", "库地址", "标签", "开发负责人", "测试负责人",
	"扫描批次", "推送人", "白盒问题确认(已确认/总数)",
	"白盒用例(测/开)", "黑盒用例(测/开)", "灰盒用例(测/开)",
	"待确认修复组", "PR评审中", "PR已合入", "PR已关闭",
}

func (s *Server) exportLibraries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rows, err := s.st.ExportLibraryRows(r.Context(), store.LibExportFilter{
		Type: q.Get("type"), Owner: q.Get("owner"), Tags: q.Get("tags"),
		Branch: q.Get("branch"), Pusher: q.Get("pusher"), Q: q.Get("q"),
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.writeXLSX(w, "libraries", libraryHeaders, rows)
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
	s.writeXLSXMulti(w, name, []xlsxSheet{{name: "Sheet1", headers: headers, rows: rows}})
}

// xlsxSheet 单 sheet 数据（批次全量导出多 sheet 用）。
type xlsxSheet struct {
	name    string
	headers []string
	rows    [][]string
}

// writeXLSXMulti 多 sheet 版 writeXLSX（单 sheet 是 n=1 的特例）。
func (s *Server) writeXLSXMulti(w http.ResponseWriter, name string, sheets []xlsxSheet) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	first := f.GetSheetName(0)

	for si, sh := range sheets {
		sheet := sh.name
		if si == 0 {
			// 复用默认首个 sheet，改名
			if sheet != first {
				_ = f.SetSheetName(first, sheet)
			}
		} else {
			if _, err := f.NewSheet(sheet); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
		}
		head := make([]any, len(sh.headers))
		for i, h := range sh.headers {
			head[i] = h
		}
		if err := f.SetSheetRow(sheet, "A1", &head); err != nil {
			writeErr(w, 500, err.Error())
			return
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
		widths := make([]float64, len(sh.headers))
		for i, h := range sh.headers {
			widths[i] = dispWidth(h)
		}
		for _, row := range sh.rows {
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
