// Excel 导出：GET /api/export/{whitebox,blackbox,demo,graybox,libraries,batch}.xlsx，
// 支持 ?batch_id= / ?library_id= / ?vendor= 限定范围，登录即可下载。
// 列序统一（2026-10-14 用户定）：已知信息 → 测试填写 → 开发填写 → 修复轮次 → PR/综合状态。
package api

import (
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	_ "golang.org/x/image/webp"

	"scanfix/internal/auth"
	"scanfix/internal/store"
)

// safeFilePart 文件名片段净化：保留中英文/数字/.-_，其余（含空格、斜杠）替换为 -。
func safeFilePart(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
}

// 导出表头统一列序（2026-10-14 用户定）：已知信息（产物/上下文）→ 测试填写 → 开发填写 → 修复轮次 → PR/综合状态。
// 批次全量导出（单工作簿 5 sheet）与独立导出共用同一套表头（demo/灰盒独立导出前补 3 列上下文）。
var whiteboxFullHeaders = []string{
	// 已知信息（产物列带血缘前缀，与人工确认字段区分：扫描类型≠开发判定问题类型、AI 修复建议≠修复方案(开发)）
	"来源", "编号", "库名", "库地址", "批次分支", "归属方", "开发责任人", "测试责任人",
	"扫描类型", "Checklist 分类", "问题描述", "文件/行号", "函数", "AI 修复建议",
	// 开发填写（白盒问题仅开发单侧确认，终版单一口径——无测试确认列）
	"开发判定是否是问题",
	"开发判定问题类型", "问题等级", "根因分析", "相关资料", "类型分析", "影响分析",
	"修复优先级分析", "修复方案(开发)", "补充说明", "开发确认人", "开发确认时间",
	// 修复轮次 → 关联链接（轮次内填的 issue/PR，逐轮归并）→ PR/状态
	"修复轮次", "关联issue链接", "关联PR链接",
	"是否已提交PR", "PR链接", "PR是否已合入",
	"综合状态", "更新时间",
}

var batchDemoHeaders = []string{
	"用例编号", "标题", "关联问题", "编译状态", "HAP 路径",
	"测试执行结果", "测试现象", "测试图片", "测试操作人", "测试时间",
	"开发确认结果", "确认类型",
	"开发判定问题类型", "问题等级", "根因分析", "相关资料", "类型分析", "影响分析",
	"修复优先级分析", "修复方案(开发)", "补充说明", "开发操作人", "开发时间",
	"修复轮次", "关联issue链接", "关联PR链接",
}

var batchGrayboxHeaders = []string{
	"用例编号", "归属类", "标题", "关联问题",
	"测试执行结果", "测试现象", "测试图片", "测试操作人", "测试时间",
	"开发确认结果", "确认类型",
	"开发判定问题类型", "问题等级", "根因分析", "相关资料", "类型分析", "影响分析",
	"修复优先级分析", "修复方案(开发)", "补充说明", "开发操作人", "开发时间",
	"修复轮次", "关联issue链接", "关联PR链接",
}

var blackboxFullHeaders = []string{
	// 已知信息（用例等级≠开发判定的问题等级，命名区分）
	"来源", "编号", "库名", "库地址", "测试责任人", "开发责任人",
	"用例描述", "模块", "用例等级", "Demo编译", "测试步骤", "预期结果",
	// 测试填写
	"测试执行结果", "测试现象", "测试图片", "测试操作人", "测试时间",
	// 关联问题（系统按 case_issue_links 关联关系推导 + 产物字段）
	"关联问题", "命中历史问题", "关联问题扫描类型", "文件/行号", "函数", "关联问题 AI 修复建议",
	// 开发填写
	"开发确认结果", "确认类型",
	"开发判定问题类型", "问题等级", "根因分析", "相关资料", "类型分析", "影响分析",
	"修复优先级分析", "修复方案(开发)", "补充说明", "开发操作人", "开发时间",
	// 修复轮次 → 关联链接 → PR
	"修复轮次", "关联issue链接", "关联PR链接",
	"是否已提交PR", "PR链接", "PR是否已合入",
}

var batchConfirmedHeaders = []string{
	"编号", "标题", "开发判定问题类型", "问题等级", "根因分析", "修复方案(开发)",
	"开发确认人", "开发确认时间", "关联用例数", "修复轮次", "关联issue链接", "关联PR链接", "修复组", "PR 状态", "综合状态",
}

// demo/灰盒独立导出表头 = 库名/扫描批次/归属方上下文 + 批次导出对应 sheet 列集（独立导出可跨库跨批次跨归属方）。
var demoFullHeaders = append([]string{"库名", "扫描批次", "归属方"}, batchDemoHeaders...)
var grayboxFullHeaders = append([]string{"库名", "扫描批次", "归属方"}, batchGrayboxHeaders...)

// exportBatch GET /api/export/batch.xlsx?batch_id=（批次全量单工作簿 5 sheet；批次归属守卫 404）
func (s *Server) exportBatch(w http.ResponseWriter, r *http.Request) {
	batchID := r.URL.Query().Get("batch_id")
	if batchID == "" {
		writeErr(w, 400, "batch_id 必填")
		return
	}
	// 批次归属守卫（G4：供应商拿不到别家批次的导出）
	id := auth.FromContext(r.Context())
	libID, err := s.st.BatchLibraryID(r.Context(), batchID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if libID == "" {
		writeErr(w, 404, "批次不存在")
		return
	}
	vendorID, _, err := s.st.LibraryVendorID(r.Context(), libID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !libVisible(id, vendorID) {
		s.denyAudit(r, id, "read", libID, "scan_batch", batchID)
		writeErr(w, 404, "批次不存在")
		return
	}
	data, err := s.st.ExportBatch(r.Context(), batchID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cn, en := "批次导出", "batch"
	if lib, err := s.st.GetLibrary(r.Context(), libID); err == nil && lib != nil {
		cn += "-" + lib.Name
		en += "-" + lib.Name
	}
	if bt, err := s.st.GetBatch(r.Context(), batchID); err == nil && bt != nil {
		cn += "-" + bt.BranchName
		en += "-" + bt.BranchName
	}
	s.writeXLSXMulti(w, cn, en, []xlsxSheet{
		{name: "白盒问题", headers: whiteboxFullHeaders, rows: data.Whitebox},
		{name: "白盒Demo", headers: batchDemoHeaders, rows: data.Demos,
			images: sheetImages(batchDemoHeaders, data.DemoImages)},
		{name: "黑盒用例", headers: blackboxFullHeaders, rows: data.Blackbox,
			images: sheetImages(blackboxFullHeaders, data.BlackboxImages)},
		{name: "灰盒用例", headers: batchGrayboxHeaders, rows: data.Graybox,
			images: sheetImages(batchGrayboxHeaders, data.GrayboxImages)},
		{name: "确认问题", headers: batchConfirmedHeaders, rows: data.Confirmed},
	})
}

// exportLibraries GET /api/export/libraries.xlsx（工作台库列表导出；筛选参数与筛选条同口径：type/owner/tags/branch/pusher/q）
var libraryHeaders = []string{
	"库名", "库类型", "库地址", "归属方", "标签", "开发责任人", "测试责任人", "评审人",
	"扫描批次", "推送人", "白盒问题确认(有效/已确认/总数)",
	"白盒用例(测:不通过/已测/总;开:库问题/已确认/总)", "黑盒用例(测:不通过/已测/总;开:库问题/已确认/总)", "灰盒用例(测:不通过/已测/总;开:库问题/已确认/总)",
	"待确认修复组", "PR评审中", "PR已合入", "PR已关闭",
}

func (s *Server) exportLibraries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	rows, err := s.st.ExportLibraryRows(r.Context(), store.LibExportFilter{
		Type: q.Get("type"), Owner: q.Get("owner"), Tags: q.Get("tags"),
		Branch: q.Get("branch"), Pusher: q.Get("pusher"), Q: q.Get("q"),
	}, sc)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.writeXLSX(w, "库列表", "libraries", libraryHeaders, rows)
}

// exportNameScope 导出文件名的范围后缀：按库/归属方筛选时把上下文写进文件名。
func (s *Server) exportNameScope(ctx context.Context, libraryID, vendor string) (cn, en string) {
	if libraryID != "" {
		if lib, err := s.st.GetLibrary(ctx, libraryID); err == nil && lib != nil {
			return "-" + lib.Name, "-" + lib.Name
		}
	}
	switch {
	case vendor == "_ours":
		return "-平台方", "-ours"
	case vendor != "":
		if v, err := s.st.GetVendor(ctx, vendor); err == nil && v != nil {
			return "-" + v.Name, "-" + v.Name
		}
	}
	return "", ""
}

// exportWhitebox GET /api/export/whitebox.xlsx（筛选参数与问题总表一致：跟随当前筛选全量导出；可见集 ∩ 请求参数）
func (s *Server) exportWhitebox(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	f := parseFindingFilter(r)
	f.Scope = sc
	rows, err := s.st.ExportWhiteboxRows(r.Context(), f)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cn, en := s.exportNameScope(r.Context(), f.LibraryID, f.Vendor)
	s.writeXLSX(w, "问题总表"+cn, "whitebox"+en, whiteboxFullHeaders, rows)
}

// exportBlackbox GET /api/export/blackbox.xlsx
func (s *Server) exportBlackbox(w http.ResponseWriter, r *http.Request) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	f := exportFilter(r)
	f.Scope = sc
	rows, rimgs, err := s.st.ExportBlackboxRows(r.Context(), f)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cn, en := s.exportNameScope(r.Context(), f.LibraryID, f.Vendor)
	s.writeXLSX(w, "黑盒用例"+cn, "blackbox"+en, blackboxFullHeaders, rows,
		sheetImages(blackboxFullHeaders, rimgs)...)
}

// exportDemo GET /api/export/demo.xlsx（列集 = 库名/扫描批次 + 批次导出「白盒Demo」sheet）
func (s *Server) exportDemo(w http.ResponseWriter, r *http.Request) {
	s.exportCases(w, r, store.CaseDemo, "白盒Demo", "demo", demoFullHeaders)
}

// exportGraybox GET /api/export/graybox.xlsx（列集 = 库名/扫描批次 + 批次导出「灰盒用例」sheet）
func (s *Server) exportGraybox(w http.ResponseWriter, r *http.Request) {
	s.exportCases(w, r, store.CaseGraybox, "灰盒用例", "graybox", grayboxFullHeaders)
}

// exportCases demo/灰盒独立导出共用流程（可见集 ∩ 请求参数，同白盒/黑盒口径）。
func (s *Server) exportCases(w http.ResponseWriter, r *http.Request, typ store.CaseType, cnName, enName string, headers []string) {
	sc, err := s.visibleScope(r.Context(), auth.FromContext(r.Context()))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	f := exportFilter(r)
	f.Scope = sc
	rows, rimgs, err := s.st.ExportCaseRows(r.Context(), typ, f)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cn, en := s.exportNameScope(r.Context(), f.LibraryID, f.Vendor)
	s.writeXLSX(w, cnName+cn, enName+en, headers, rows, sheetImages(headers, rimgs)...)
}

func exportFilter(r *http.Request) store.ExportFilter {
	return store.ExportFilter{
		BatchID:   r.URL.Query().Get("batch_id"),
		LibraryID: r.URL.Query().Get("library_id"),
		Vendor:    r.URL.Query().Get("vendor"),
	}
}

// writeXLSX 生成 xlsx 流式写响应：表头加粗 + 冻结首行 + 近似自动列宽。
// cn/en 为文件名主题（中文给浏览器 filename*，en 作 ASCII 兜底）。images 可选（用例 sheet 嵌图）。
func (s *Server) writeXLSX(w http.ResponseWriter, cn, en string, headers []string, rows [][]string, images ...xlsxImage) {
	s.writeXLSXMulti(w, cn, en, []xlsxSheet{{name: "Sheet1", headers: headers, rows: rows, images: images}})
}

// xlsxImage 单元格嵌图（row=数据行 0 基；col=列 0 基；path=磁盘文件）。
type xlsxImage struct {
	row, col int
	path     string
}

// xlsxSheet 单 sheet 数据（批次全量导出多 sheet 用）。
type xlsxSheet struct {
	name    string
	headers []string
	rows    [][]string
	images  []xlsxImage // 可选：嵌入「测试图片」列的真机截图
}

// sheetImages 把 store 的 RowImages（行→文件路径）映射成 xlsxImage（找「测试图片」列；文件不存在跳过）。
func sheetImages(headers []string, ri store.RowImages) []xlsxImage {
	imgCol := -1
	for i, h := range headers {
		if h == "测试图片" {
			imgCol = i
		}
	}
	if imgCol < 0 || len(ri) == 0 {
		return nil
	}
	out := []xlsxImage{}
	for rowIdx, paths := range ri {
		for _, p := range paths {
			if _, err := os.Stat(p); err != nil {
				continue
			}
			out = append(out, xlsxImage{row: rowIdx, col: imgCol, path: p})
		}
	}
	return out
}

// imageDims 读图片像素尺寸（失败返回 0,0，嵌图时不缩放）。
func imageDims(path string) (int, int) {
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

// writeXLSXMulti 多 sheet 版 writeXLSX（单 sheet 是 n=1 的特例）。
func (s *Server) writeXLSXMulti(w http.ResponseWriter, cn, en string, sheets []xlsxSheet) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	first := f.GetSheetName(0)
	imgFail := 0 // 嵌图失败累计（excelize 不支持 webp 等格式；不中断导出，写文件前 slog.Warn 留痕）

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
		// 嵌入「测试图片」（每格最多 4 张并排，行高拉高；缩放至 ≤110×66 保宽高比）
		if len(sh.images) > 0 {
			byRow := map[int][]xlsxImage{}
			for _, im := range sh.images {
				byRow[im.row] = append(byRow[im.row], im)
			}
			for rowIdx, imgs := range byRow {
				rowNum := rowIdx + 2
				_ = f.SetRowHeight(sheet, rowNum, 72)
				for j, im := range imgs {
					sc := 1.0
					if w0, h0 := imageDims(im.path); w0 > 0 && h0 > 0 {
						sc = math.Min(110.0/float64(w0), 66.0/float64(h0))
						if sc > 1 {
							sc = 1
						}
					}
					cell, _ := excelize.CoordinatesToCellName(im.col+1, rowNum)
					if err := f.AddPicture(sheet, cell, im.path, &excelize.GraphicOptions{
						OffsetX: 2 + j*115, OffsetY: 3, ScaleX: sc, ScaleY: sc, LockAspectRatio: true,
					}); err != nil {
						imgFail++
					}
				}
			}
		}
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

	// 文件名：scanfix-<中文主题>-<日期>-<时分>.xlsx；中文走 RFC 5987 filename*，ASCII 兜底给老客户端
	if imgFail > 0 {
		slog.Warn("导出嵌图部分失败（可能是不支持的图片格式）", "export", en, "failed", imgFail)
	}
	ts := time.Now().Format("20060102-1504")
	cnFile := fmt.Sprintf("scanfix-%s-%s.xlsx", safeFilePart(cn), ts)
	enFile := fmt.Sprintf("scanfix-%s-%s.xlsx", safeFilePart(en), ts)
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s", enFile, url.PathEscape(cnFile)))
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
