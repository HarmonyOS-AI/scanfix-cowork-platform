// 导出数据查询测试（internal/store/export.go）：白盒 34 列 / 黑盒 42 列 / demo 26 列 / 灰盒 25 列 /
// 确认问题 15 列 / 独立用例导出前补 3 列上下文 / 工作台库导出 17 列。
// 断言列数与关键列值（问题类型映射、文件:行号、修复轮次摘要、PR 三列、综合状态派生）。
package store_test

import (
	"context"
	"strings"
	"testing"

	"scanfix/internal/store"
)

// exportFixture 一批挂满数据的导出场景：1 已确认白盒问题（关联组+已合入 PR+已复核轮次）、
// 1 黑盒用例（测试不通过+关联问题+附件）、1 demo、1 灰盒。
type exportFixture struct {
	libID, batchID string
	findingID      string
	finding        *store.Finding
	prURL          string
}

func newExportFixture(t *testing.T) (*store.Store, exportFixture) {
	t.Helper()
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	ctx := context.Background()
	fx := exportFixture{libID: libID, batchID: batchID}

	// 白盒问题：crash + 文件行号 + raw 里的 AI 修复建议
	if _, err := s.UpsertFindings(ctx, batchID, []store.FindingIngest{{
		FindingKey: "C03-M01-P01-005", Title: "空指针崩溃", ProblemType: "crash",
		ChecklistCategory: "内存安全", File: "src/a.ts", Line: 12, Symbol: "foo",
		Description: "详细描述", Raw: `{"fix_plan":{"primary_fix":{"change":"加空指针判断"}}}`,
	}}); err != nil {
		t.Fatal(err)
	}
	fx.finding = findingByKey(t, s, batchID, "C03-M01-P01-005")
	fx.findingID = fx.finding.ID
	// 开发确认「是问题」
	if ok, err := s.DevConfirm(ctx, fx.findingID, "是问题", "崩溃", "L1", "备注", "空引用根因",
		"", "", "", "", "判空修复", "dev1"); err != nil || !ok {
		t.Fatalf("开发确认失败: ok=%v err=%v", ok, err)
	}
	// 修复轮次（带关联链接）+ 复核修复成功
	rid, err := s.CreateRound(ctx, "whitebox_finding", fx.findingID, store.RoundInput{
		FixType: "lib", FixResult: "已修复", IssueURL: "https://issue/9", PRURL: "https://pr/9",
	}, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewRound(ctx, rid, "修复成功", "", "test1"); err != nil {
		t.Fatal(err)
	}
	// 修复组 + 组级 dev 关联 + 已合入 PR
	gid, err := s.CreatePRGroup(ctx, libID, "修复空指针", "https://gitcode.test/example-scan/demo-lib/merge_requests/1", 1, "br_rnoh0.72", 2)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddGroupLink(ctx, gid, "whitebox_finding", fx.findingID); err != nil || !ok {
		t.Fatalf("组关联失败: ok=%v err=%v", ok, err)
	}
	fx.prURL = "https://gitcode.test/example-scan/demo-lib/merge_requests/1"
	if _, err := s.DB.Exec(`
		INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,status,submitted_by,submitted_at,created_at)
		VALUES('pr-1',?,?,?,'已合入','dev1',1000,1000)`, libID, gid, fx.prURL); err != nil {
		t.Fatal(err)
	}

	// 黑盒用例：L0 + 步骤 JSON + 测试不通过 + 关联问题 + 附件
	if _, err := s.UpsertBlackboxCases(ctx, batchID, []store.BlackboxIngest{{
		CaseKey: "F-01-01", ModuleCode: "F-01", ModuleName: "启动模块", Title: "冷启动", Level: "L0",
		TestSteps: `[{"action":"打开应用","checkpoint":"首页显示"}]`, ExpectedResult: "正常启动",
	}}); err != nil {
		t.Fatal(err)
	}
	bb := mustBlackbox(t, s, batchID, "F-01-01")
	if ok, err := s.CaseConfirm(ctx, "blackbox", bb, "test", "不通过", "启动闪退", "", "", "", "", "", "", "", "", "", "test1"); err != nil || !ok {
		t.Fatalf("黑盒测试确认失败: ok=%v err=%v", ok, err)
	}
	if _, err := s.CaseToIssue(ctx, "blackbox", bb, store.CaseToIssueInput{FindingID: fx.findingID}, true, "test1"); err != nil {
		t.Fatalf("黑盒关联问题失败: %v", err)
	}
	if err := s.CreateAttachment(ctx, &store.Attachment{
		OwnerType: "blackbox_case", OwnerID: bb, Filename: "bb-1.png",
		OriginalName: "闪退.png", ContentType: "image/png", Size: 10, CreatedBy: "test1",
	}); err != nil {
		t.Fatal(err)
	}

	// 白盒 Demo（产物直关联问题）+ 灰盒（raw 带 class_name）
	if _, err := s.UpsertDemos(ctx, batchID, []store.DemoIngest{{
		CaseKey: "BUG-DEMO-0001", Title: "崩溃演示", FindingID: fx.findingID,
		CompileStatus: "success", HapPath: "outputs/x.hap",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertGrayboxCases(ctx, batchID, []store.GrayboxIngest{{
		CaseKey: "GB-C01-001", ClassCode: "C01", Title: "灰盒一", Raw: `{"class_name":"Foo.bar"}`,
	}}); err != nil {
		t.Fatal(err)
	}
	return s, fx
}

// mustBlackbox 取批次内某 key 的黑盒用例 id。
func mustBlackbox(t *testing.T, s *store.Store, batchID, key string) string {
	t.Helper()
	cs, err := s.ListCases(context.Background(), batchID, "blackbox")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.CaseKey == key {
			return c.ID
		}
	}
	t.Fatalf("黑盒用例 %s 不存在", key)
	return ""
}

func TestExportWhiteboxRows(t *testing.T) {
	s, fx := newExportFixture(t)
	ctx := context.Background()

	rows, err := s.ExportWhiteboxRows(ctx, store.FindingFilter{BatchID: fx.batchID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("白盒导出: len=%d err=%v", len(rows), err)
	}
	r := rows[0]
	if len(r) != 34 {
		t.Fatalf("白盒导出应为 34 列: %d", len(r))
	}
	// 已知信息列
	if r[0] != "VOD-SCAN" || r[1] != "C03-M01-P01-005" || r[2] != "demo-lib" || r[4] != "br_rnoh0.72_0824" {
		t.Fatalf("来源/编号/库/分支列不符: %q %q %q %q", r[0], r[1], r[2], r[4])
	}
	if r[5] != "平台方" {
		t.Fatalf("无归属供应商应显示平台方: %q", r[5])
	}
	if r[8] != "崩溃" || r[9] != "内存安全" {
		t.Fatalf("问题类型映射/检查单不符: %q %q", r[8], r[9])
	}
	if r[10] != "空指针崩溃\n详细描述" {
		t.Fatalf("标题应拼描述: %q", r[10])
	}
	if r[11] != "src/a.ts:12" || r[12] != "foo" {
		t.Fatalf("文件:行号/符号列不符: %q %q", r[11], r[12])
	}
	if r[13] != "加空指针判断" {
		t.Fatalf("AI 修复建议应从 raw 提取: %q", r[13])
	}
	// 开发填写列
	if r[14] != "是问题" || r[15] != "崩溃" || r[16] != "L1" || r[17] != "空引用根因" || r[22] != "判空修复" {
		t.Fatalf("开发确认列不符: %q %q %q %q %q", r[14], r[15], r[16], r[17], r[22])
	}
	if r[24] != "dev1" || r[25] == "" {
		t.Fatalf("开发确认人/时间不符: %q %q", r[24], r[25])
	}
	// 修复轮次摘要 + 关联链接列
	if !strings.Contains(r[26], "第1轮｜修复成功｜已修复") {
		t.Fatalf("轮次摘要列不符: %q", r[26])
	}
	if r[27] != "第1轮 https://issue/9" || r[28] != "第1轮 https://pr/9" {
		t.Fatalf("轮次关联链接列不符: %q %q", r[27], r[28])
	}
	// PR 三列：已提交/链接/已合入
	if r[29] != "是" || r[30] != fx.prURL || r[31] != "是" {
		t.Fatalf("PR 三列不符: %q %q %q", r[29], r[30], r[31])
	}
	// 综合状态：最新 PR 已合入 → 已合入（修复成功轮次不影响）
	if r[32] != "已合入" {
		t.Fatalf("综合状态应为已合入: %q", r[32])
	}
	if r[33] == "" {
		t.Fatal("更新时间列应非空")
	}

	// 综合状态筛选与列表页同口径：筛「待修复」应滤掉该已合入行
	rows, err = s.ExportWhiteboxRows(ctx, store.FindingFilter{BatchID: fx.batchID, Derived: []string{"待修复"}})
	if err != nil || len(rows) != 0 {
		t.Fatalf("Derived=待修复 应滤掉已合入行: len=%d err=%v", len(rows), err)
	}
	rows, err = s.ExportWhiteboxRows(ctx, store.FindingFilter{BatchID: fx.batchID, Derived: []string{"已合入"}})
	if err != nil || len(rows) != 1 {
		t.Fatalf("Derived=已合入 应保留: len=%d err=%v", len(rows), err)
	}
}

func TestExportBlackboxRows(t *testing.T) {
	s, fx := newExportFixture(t)
	ctx := context.Background()

	rows, imgs, err := s.ExportBlackboxRows(ctx, store.ExportFilter{BatchID: fx.batchID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("黑盒导出: len=%d err=%v", len(rows), err)
	}
	r := rows[0]
	if len(r) != 42 {
		t.Fatalf("黑盒导出应为 42 列: %d", len(r))
	}
	if r[1] != "F-01-01" || r[2] != "demo-lib" {
		t.Fatalf("编号/库列不符: %q %q", r[1], r[2])
	}
	if r[7] != "F-01 启动模块" || r[8] != "L0" {
		t.Fatalf("模块/等级列不符: %q %q", r[7], r[8])
	}
	if r[10] != "1. 打开应用 → 首页显示" {
		t.Fatalf("测试步骤应格式化: %q", r[10])
	}
	if r[11] != "正常启动" || r[12] != "不通过" || r[13] != "启动闪退" || r[15] != "test1" {
		t.Fatalf("预期/测试列不符: %q %q %q %q", r[11], r[12], r[13], r[15])
	}
	// 测试图片计数 + 嵌图路径（行 0 → 1 张）
	if r[14] != "1 张" {
		t.Fatalf("测试图片计数列不符: %q", r[14])
	}
	if len(imgs[0]) != 1 || !strings.HasSuffix(imgs[0][0], "bb-1.png") {
		t.Fatalf("嵌图路径不符: %+v", imgs)
	}
	// 关联问题列：命中方式=关联；测试不通过时带关联问题类型
	if r[17] != "空指针崩溃" || r[18] != "是（关联）" || r[19] != "崩溃" {
		t.Fatalf("关联问题列不符: %q %q %q", r[17], r[18], r[19])
	}
	if r[20] != "src/a.ts:12" {
		t.Fatalf("关联问题文件列不符: %q", r[20])
	}
	// 关联问题的 PR 三列
	if r[39] != "是" || r[40] != fx.prURL || r[41] != "是" {
		t.Fatalf("PR 三列不符: %q %q %q", r[39], r[40], r[41])
	}
}

func TestExportBatchSheets(t *testing.T) {
	s, fx := newExportFixture(t)
	ctx := context.Background()

	d, err := s.ExportBatch(ctx, fx.batchID)
	if err != nil {
		t.Fatal(err)
	}
	// 5 个 sheet 的列数契约
	if len(d.Whitebox) != 1 || len(d.Whitebox[0]) != 34 {
		t.Fatalf("白盒 sheet: 行=%d 列=%d", len(d.Whitebox), len(d.Whitebox[0]))
	}
	if len(d.Demos) != 1 || len(d.Demos[0]) != 26 {
		t.Fatalf("demo sheet: 行=%d 列=%d", len(d.Demos), len(d.Demos[0]))
	}
	if len(d.Blackbox) != 1 || len(d.Blackbox[0]) != 42 {
		t.Fatalf("黑盒 sheet: 行=%d 列=%d", len(d.Blackbox), len(d.Blackbox[0]))
	}
	if len(d.Graybox) != 1 || len(d.Graybox[0]) != 25 {
		t.Fatalf("灰盒 sheet: 行=%d 列=%d", len(d.Graybox), len(d.Graybox[0]))
	}
	if len(d.Confirmed) != 1 || len(d.Confirmed[0]) != 15 {
		t.Fatalf("确认问题 sheet: 行=%d 列=%d", len(d.Confirmed), len(d.Confirmed[0]))
	}

	// demo sheet 关键列：产物直关联问题标注「产物」
	dr := d.Demos[0]
	if dr[0] != "BUG-DEMO-0001" || dr[1] != "崩溃演示" {
		t.Fatalf("demo 编号/标题不符: %q %q", dr[0], dr[1])
	}
	if dr[2] != "C03-M01-P01-005（产物）" {
		t.Fatalf("demo 产物关联列不符: %q", dr[2])
	}
	if dr[3] != "success" || dr[4] != "outputs/x.hap" {
		t.Fatalf("demo 编译/HAP 列不符: %q %q", dr[3], dr[4])
	}

	// 灰盒 sheet 关键列：归属类「名称（编码）」
	gr := d.Graybox[0]
	if gr[0] != "GB-C01-001" || gr[1] != "Foo.bar（C01）" || gr[2] != "灰盒一" {
		t.Fatalf("灰盒列不符: %q %q %q", gr[0], gr[1], gr[2])
	}

	// 确认问题 sheet：关联用例数/修复组/PR 状态/综合状态
	cr := d.Confirmed[0]
	if cr[0] != "C03-M01-P01-005" || cr[2] != "崩溃" || cr[3] != "L1" {
		t.Fatalf("确认问题列不符: %q %q %q", cr[0], cr[2], cr[3])
	}
	if cr[6] != "dev1" || cr[7] == "" {
		t.Fatalf("确认人/时间列不符: %q %q", cr[6], cr[7])
	}
	if cr[8] != "1" {
		t.Fatalf("关联用例数应为 1（黑盒 related）: %q", cr[8])
	}
	if !strings.Contains(cr[9], "第1轮｜修复成功") {
		t.Fatalf("修复轮次列不符: %q", cr[9])
	}
	if cr[12] != "修复空指针（待确认）" {
		t.Fatalf("修复组列不符: %q", cr[12])
	}
	if cr[13] != "已合入" || cr[14] != "已合入" {
		t.Fatalf("PR 状态/综合状态列不符: %q %q", cr[13], cr[14])
	}
}

func TestExportCaseRowsIndependent(t *testing.T) {
	s, fx := newExportFixture(t)
	ctx := context.Background()

	// demo 独立导出：前补 库名/扫描批次/归属方 三列上下文
	rows, _, err := s.ExportCaseRows(ctx, store.CaseDemo, store.ExportFilter{BatchID: fx.batchID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("demo 独立导出: len=%d err=%v", len(rows), err)
	}
	r := rows[0]
	if len(r) != 29 {
		t.Fatalf("demo 独立导出应为 3+26=29 列: %d", len(r))
	}
	if r[0] != "demo-lib" || r[1] != "br_rnoh0.72_0824" || r[2] != "平台方" {
		t.Fatalf("上下文三列不符: %q %q %q", r[0], r[1], r[2])
	}
	if r[3] != "BUG-DEMO-0001" {
		t.Fatalf("用例编号列不符: %q", r[3])
	}

	// 灰盒独立导出
	rows, _, err = s.ExportCaseRows(ctx, store.CaseGraybox, store.ExportFilter{BatchID: fx.batchID})
	if err != nil || len(rows) != 1 || len(rows[0]) != 28 {
		t.Fatalf("灰盒独立导出应为 3+25=28 列: %+v err=%v", rows, err)
	}
	// 不支持的类型报错
	if _, _, err := s.ExportCaseRows(ctx, store.CaseBlackbox, store.ExportFilter{}); err == nil {
		t.Fatal("blackbox 走 ExportBlackboxRows，ExportCaseRows 应报错")
	}
}

func TestExportLibraryRows(t *testing.T) {
	s, _ := newExportFixture(t)
	ctx := context.Background()

	rows, err := s.ExportLibraryRows(ctx, store.LibExportFilter{}, store.LibScope{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("库导出: len=%d err=%v", len(rows), err)
	}
	r := rows[0]
	if len(r) != 18 {
		t.Fatalf("库导出应为 18 列: %d", len(r))
	}
	if r[0] != "demo-lib" || r[3] != "平台方" {
		t.Fatalf("库名/归属方列不符: %q %q", r[0], r[3])
	}
	if !strings.Contains(r[8], "br_rnoh0.72_0824") {
		t.Fatalf("分支列不符: %q", r[8])
	}
	// 白盒问题进度 1/1/1（有效/已确认/总数，2026-10-28 三段口径）
	if r[10] != "1/1/1" {
		t.Fatalf("问题确认进度不符: %q", r[10])
	}

	// 关键字过滤命中/不命中
	rows, _ = s.ExportLibraryRows(ctx, store.LibExportFilter{Q: "demo"}, store.LibScope{})
	if len(rows) != 1 {
		t.Fatalf("关键字 demo 应命中: len=%d", len(rows))
	}
	rows, _ = s.ExportLibraryRows(ctx, store.LibExportFilter{Q: "不存在的东西"}, store.LibScope{})
	if len(rows) != 0 {
		t.Fatalf("不命中关键字应为空: len=%d", len(rows))
	}
	// 分支过滤
	rows, _ = s.ExportLibraryRows(ctx, store.LibExportFilter{Branch: "0.72"}, store.LibScope{})
	if len(rows) != 1 {
		t.Fatalf("分支过滤应命中: len=%d", len(rows))
	}
	rows, _ = s.ExportLibraryRows(ctx, store.LibExportFilter{Branch: "0.99"}, store.LibScope{})
	if len(rows) != 0 {
		t.Fatalf("分支过滤不命中应为空: len=%d", len(rows))
	}
}

// TestExportLibraryTagExactMatch 库列表导出标签筛选精确匹配（同前端 libHasTag 口径；「vue2,vue3」不含「vue」）。
func TestExportLibraryTagExactMatch(t *testing.T) {
	s, fx := newExportFixture(t)
	ctx := context.Background()
	if _, err := s.UpdateLibrary(ctx, fx.libID, store.LibraryInput{Tags: strPtr("vue2,vue3")}); err != nil {
		t.Fatal(err)
	}
	// 子串「vue」不应命中（页面口径不命中，导出必须一致——存量子串匹配回归）
	if rows, _ := s.ExportLibraryRows(ctx, store.LibExportFilter{Tags: "vue"}, store.LibScope{}); len(rows) != 0 {
		t.Fatalf("子串标签不应命中: %d", len(rows))
	}
	// 精确命中 + 空白容忍
	if rows, _ := s.ExportLibraryRows(ctx, store.LibExportFilter{Tags: " vue3 ,rn "}, store.LibScope{}); len(rows) != 1 {
		t.Fatalf("精确标签应命中: %d", len(rows))
	}
}

// TestExportVendorColumn 归属方列：库分配给供应商后导出显示公司名。
func TestExportVendorColumn(t *testing.T) {
	s, fx := newExportFixture(t)
	ctx := context.Background()
	v, err := s.CreateVendor(ctx, "导出公司", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignLibrariesVendor(ctx, []string{fx.libID}, v.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ExportWhiteboxRows(ctx, store.FindingFilter{BatchID: fx.batchID})
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	if rows[0][5] != "导出公司" {
		t.Fatalf("归属方列应显示供应商名: %q", rows[0][5])
	}
	// Vendor 过滤：_ours 不命中已分配库
	rows, _ = s.ExportWhiteboxRows(ctx, store.FindingFilter{BatchID: fx.batchID, Vendor: "_ours"})
	if len(rows) != 0 {
		t.Fatalf("_ours 过滤不应命中已分配库: len=%d", len(rows))
	}
	rows, _ = s.ExportWhiteboxRows(ctx, store.FindingFilter{BatchID: fx.batchID, Vendor: v.ID})
	if len(rows) != 1 {
		t.Fatalf("按供应商过滤应命中: len=%d", len(rows))
	}
}

// TestExportLibraryRowsTriple 库列表导出与工作台同口径（2026-10-28 用户查）：
// 用例列=测:不通过/已测/总 + 开:库问题/已确认/总；白盒问题确认=有效/已确认/总数。
func TestExportLibraryRowsTriple(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-EX")
	if _, err := s.CaseConfirm(ctx, "demo", caseID, "test", "不通过", "现象", "", "", "", "", "", "", "", "", "", "test1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CaseConfirm(ctx, "demo", caseID, "dev", "不通过", "", "", "", "", "", "", "", "", "", "库问题", "dev1"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ExportLibraryRows(ctx, store.LibExportFilter{}, store.LibScope{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("应只有本库一行: %d", len(rows))
	}
	r := rows[0]
	if r[10] != "0/0/0" {
		t.Fatalf("白盒问题确认列应为 0/0/0: %s", r[10])
	}
	if r[11] != "测 1/1/1\n开 1/1/1" {
		t.Fatalf("白盒用例列应为 测 1/1/1 开 1/1/1: %q", r[11])
	}
}
