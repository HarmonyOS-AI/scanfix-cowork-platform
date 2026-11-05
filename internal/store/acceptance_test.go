// 项目验收 store 层测试：验收状态三态、验收问题 CRUD、删库级联、删批次清默认批次、聚合与导出筛选。
package store_test

import (
	"context"
	"testing"

	"scanfix/internal/store"
)

func TestAcceptanceStatusLifecycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "acc-lib")

	// 无行 = 未验收
	if a, err := s.GetLibraryAcceptance(ctx, libID); err != nil || a != nil {
		t.Fatalf("初始应为无记录: %v %v", a, err)
	}
	// 非法状态拒绝
	if _, err := s.SetAcceptance(ctx, libID, "待定", "t1"); err == nil {
		t.Fatal("非法状态应报错")
	}
	// 置通过：记验收人/时间
	a, err := s.SetAcceptance(ctx, libID, store.AccStatusPass, "t1")
	if err != nil || a.Status != store.AccStatusPass || a.AcceptedBy != "t1" || a.AcceptedAt == 0 {
		t.Fatalf("置通过失败: %+v %v", a, err)
	}
	// 打回不通过：清空验收人/时间（拍板 #6：已通过的库允许改）
	a, err = s.SetAcceptance(ctx, libID, store.AccStatusFail, "t2")
	if err != nil || a.Status != store.AccStatusFail || a.AcceptedBy != "" || a.AcceptedAt != 0 {
		t.Fatalf("打回未清空: %+v %v", a, err)
	}
	// 再通过：更新为最新验收人
	if a, err = s.SetAcceptance(ctx, libID, store.AccStatusPass, "t2"); err != nil || a.AcceptedBy != "t2" {
		t.Fatalf("再次通过应更新验收人: %+v %v", a, err)
	}
	// upsert 幂等：不产生多行
	if n := countAlive(t, s, "library_acceptances"); n != 1 {
		t.Fatalf("验收状态应只有一行, got %d", n)
	}
}

func TestAcceptanceIssueCRUD(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libID := mustLib(t, s, "acc-issue-lib")

	if _, err := s.CreateAcceptanceIssue(ctx, libID, "  ", "t1"); err == nil {
		t.Fatal("空描述应报错")
	}
	issue, err := s.CreateAcceptanceIssue(ctx, libID, "  启动页偶现白屏  ", "t1")
	if err != nil || issue.Description != "启动页偶现白屏" || issue.Closed {
		t.Fatalf("创建失败: %+v %v", issue, err)
	}
	// 更新描述 + 闭环
	up, err := s.UpdateAcceptanceIssue(ctx, issue.ID, strPtr("复测通过"), boolPtr(true), "t2")
	if err != nil || up.Description != "复测通过" || !up.Closed || up.UpdatedBy != "t2" {
		t.Fatalf("更新失败: %+v %v", up, err)
	}
	// 空描述更新拒绝
	if _, err := s.UpdateAcceptanceIssue(ctx, issue.ID, strPtr("  "), nil, "t1"); err == nil {
		t.Fatal("更新为空描述应报错")
	}
	// 不存在的行返回 nil, nil
	if got, err := s.UpdateAcceptanceIssue(ctx, "no-such-id", nil, boolPtr(false), "t1"); got != nil || err != nil {
		t.Fatalf("不存在行应 nil: %v %v", got, err)
	}
	// 归属解析
	if lib, err := s.IssueLibraryID(ctx, issue.ID); err != nil || lib != libID {
		t.Fatalf("归属解析失败: %q %v", lib, err)
	}
	// 软删
	if ok, err := s.DeleteAcceptanceIssue(ctx, issue.ID); err != nil || !ok {
		t.Fatalf("软删失败: %v %v", ok, err)
	}
	if got, _ := s.GetAcceptanceIssue(ctx, issue.ID); got != nil {
		t.Fatal("软删后不应可取")
	}
	if ok, _ := s.DeleteAcceptanceIssue(ctx, issue.ID); ok {
		t.Fatal("重复删除应返回 false")
	}
	// 库不存在返回 nil, nil（api 层 404）
	if got, err := s.CreateAcceptanceIssue(ctx, "no-such-lib", "x", "t1"); got != nil || err != nil {
		t.Fatalf("不存在的库应 nil,nil: %v %v", got, err)
	}
	if got, err := s.SetAcceptance(ctx, "no-such-lib", store.AccStatusPass, "t1"); got != nil || err != nil {
		t.Fatalf("不存在的库置状态应 nil,nil: %v %v", got, err)
	}
}

func TestAcceptanceListScopeAndCascade(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	lib1 := mustLib(t, s, "acc-l1")
	lib2 := mustLib(t, s, "acc-l2")
	b1 := mustBatch(t, s, lib1, "br_0.72_0824")

	if _, err := s.SetAcceptance(ctx, lib1, store.AccStatusPass, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAcceptanceIssue(ctx, lib1, "问题A", "t1"); err != nil {
		t.Fatal(err)
	}
	// 全量（我方不过滤）
	rows, err := s.ListAcceptance(ctx, store.LibScope{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("应返回 2 库: %v %v", rows, err)
	}
	// 供应商空集 = 恒假（无行）
	empty, err := s.ListAcceptance(ctx, store.LibScope{Scoped: true})
	if err != nil || len(empty) != 0 {
		t.Fatalf("空集应为 0 行: %v %v", empty, err)
	}
	// 供应商只见本方库
	scoped, err := s.ListAcceptance(ctx, store.LibScope{IDs: []string{lib2}, Scoped: true})
	if err != nil || len(scoped) != 1 || scoped[0].ID != lib2 {
		t.Fatalf("供应商 scope 过滤失败: %+v %v", scoped, err)
	}
	// lib1 聚合：验收通过 + 1 问题 + 批次摘要（ListLibraries 按 created_at DESC，lib2 后建在前）
	r1 := rows[0]
	if r1.ID == lib2 {
		r1 = rows[1]
	}
	if r1.ID != lib1 || r1.AccStatus != store.AccStatusPass || len(r1.Issues) != 1 || len(r1.Batches) != 1 {
		t.Fatalf("lib1 聚合错误: %+v", r1)
	}
	// 验收状态修改时间带出（页面统一「更新时间」来源之一）
	if r1.AccUpdatedAt == 0 {
		t.Fatalf("已验收库 AccUpdatedAt 应 > 0: %+v", r1)
	}
	// 无问题库 issues/batches 为空数组非 null
	var r2 store.AccLibRow
	for _, r := range rows {
		if r.ID == lib2 {
			r2 = r
		}
	}
	if r2.AccUpdatedAt != 0 {
		t.Fatalf("未验收库 AccUpdatedAt 应为 0: %+v", r2)
	}
	if r2.Issues == nil || r2.Batches == nil {
		t.Fatal("无问题库 issues/batches 应为空数组")
	}
	// 删批次置空默认批次引用
	if _, err := s.UpdateLibrary(ctx, lib1, store.LibraryInput{DefaultBatchID: strPtr(b1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteBatch(ctx, b1); err != nil {
		t.Fatal(err)
	}
	l1, _ := s.GetLibrary(ctx, lib1)
	if l1.DefaultBatchID != "" {
		t.Fatalf("删批次后默认批次应置空, got %q", l1.DefaultBatchID)
	}
	// 删库级联软删验收两表
	if _, err := s.SetAcceptance(ctx, lib2, store.AccStatusPass, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAcceptanceIssue(ctx, lib2, "问题B", "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteLibrary(ctx, lib2); err != nil {
		t.Fatal(err)
	}
	if n := countAlive(t, s, "library_acceptances"); n != 1 {
		t.Fatalf("级联后验收状态应剩 1 行(lib1), got %d", n)
	}
	if n := countAlive(t, s, "acceptance_issues"); n != 1 {
		t.Fatalf("级联后验收问题应剩 1 行, got %d", n)
	}
}

// TestDefaultBatchValidation 默认批次校验：批次不存在 / 他库批次 → 拒绝（设计 §6）。
func TestDefaultBatchValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	lib1 := mustLib(t, s, "acc-dbv-1")
	lib2 := mustLib(t, s, "acc-dbv-2")
	b2 := mustBatch(t, s, lib2, "br_0.72_0824")

	if _, err := s.UpdateLibrary(ctx, lib1, store.LibraryInput{DefaultBatchID: strPtr("no-such-batch")}); err == nil || err.Error() != "默认批次不存在" {
		t.Fatalf("不存在批次应拒绝: %v", err)
	}
	if _, err := s.UpdateLibrary(ctx, lib1, store.LibraryInput{DefaultBatchID: strPtr(b2)}); err == nil || err.Error() != "默认批次不属于该库" {
		t.Fatalf("他库批次应拒绝: %v", err)
	}
	// 合法设置 + 空串清空
	if _, err := s.UpdateLibrary(ctx, lib2, store.LibraryInput{DefaultBatchID: strPtr(b2)}); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.GetLibrary(ctx, lib2); l.DefaultBatchID != b2 {
		t.Fatalf("合法批次应保存: %q", l.DefaultBatchID)
	}
	if _, err := s.UpdateLibrary(ctx, lib2, store.LibraryInput{DefaultBatchID: strPtr("")}); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.GetLibrary(ctx, lib2); l.DefaultBatchID != "" {
		t.Fatalf("空串应清空: %q", l.DefaultBatchID)
	}
	// 不传字段（nil）不动既有值
	if _, err := s.UpdateLibrary(ctx, lib2, store.LibraryInput{DefaultBatchID: strPtr(b2)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateLibrary(ctx, lib2, store.LibraryInput{}); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.GetLibrary(ctx, lib2); l.DefaultBatchID != b2 {
		t.Fatalf("nil 字段不应清空既有值: %q", l.DefaultBatchID)
	}
}

func TestAcceptanceExportRows(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libA := mustLib(t, s, "acc-ex-a")
	libB := mustLib(t, s, "acc-ex-b")
	if _, err := s.UpdateLibrary(ctx, libA, store.LibraryInput{Tags: strPtr("第一批,高优先")}); err != nil {
		t.Fatal(err)
	}
	bA := mustBatch(t, s, libA, "br_0.72_0824")
	if _, err := s.UpdateLibrary(ctx, libA, store.LibraryInput{DefaultBatchID: strPtr(bA)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAcceptance(ctx, libA, store.AccStatusPass, "tester"); err != nil {
		t.Fatal(err)
	}
	iA, _ := s.CreateAcceptanceIssue(ctx, libA, "白屏", "tester")
	_, _ = s.UpdateAcceptanceIssue(ctx, iA.ID, nil, boolPtr(true), "tester")
	if _, err := s.CreateAcceptanceIssue(ctx, libA, "卡顿", "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAcceptanceIssue(ctx, libB, "崩溃", "tester"); err != nil {
		t.Fatal(err)
	}

	// 全量：libA 2 行 + libB 1 行
	rows, err := s.ExportAcceptanceRows(ctx, store.AccExportFilter{}, store.LibScope{})
	if err != nil || len(rows) != 3 {
		t.Fatalf("全量应 3 行: %d %v", len(rows), err)
	}
	if len(rows[0]) != len(store.AccExportHeaders) {
		t.Fatalf("列数应与表头一致: %d vs %d", len(rows[0]), len(store.AccExportHeaders))
	}
	// 类型筛选
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Type: "rn"}, store.LibScope{}); len(rows) != 0 {
		t.Fatalf("类型不匹配应 0 行: %d", len(rows))
	}
	// 标签任一命中
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Tags: "高优先"}, store.LibScope{}); len(rows) != 2 {
		t.Fatalf("标签命中 libA 应 2 行: %d", len(rows))
	}
	// 验收状态筛选（libB 未验收）
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Status: store.AccStatusPass}, store.LibScope{}); len(rows) != 2 {
		t.Fatalf("通过筛选应 2 行: %d", len(rows))
	}
	// 测试验收人精确匹配（libA=tester、libB 未验收无验收人）
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{AccBy: "tester"}, store.LibScope{}); len(rows) != 2 {
		t.Fatalf("accby=tester 应 2 行: %d", len(rows))
	}
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{AccBy: "tester2"}, store.LibScope{}); len(rows) != 0 {
		t.Fatalf("accby 不命中应 0 行: %d", len(rows))
	}
	// 状态多选（前端 msHTML 逗号拼接）：通过+未验收 → libA 2 行 + libB 1 行；非法值报错防静默空导出
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Status: "通过,未验收"}, store.LibScope{}); len(rows) != 3 {
		t.Fatalf("多选状态应 3 行: %d", len(rows))
	}
	if _, err := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Status: "通过,待定"}, store.LibScope{}); err == nil {
		t.Fatal("非法状态值应报错")
	}
	// 闭环筛选：只出命中问题行，无问题库不补行
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Closed: "closed"}, store.LibScope{}); len(rows) != 1 {
		t.Fatalf("已闭环应 1 行: %d", len(rows))
	}
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Closed: "open"}, store.LibScope{}); len(rows) != 2 {
		t.Fatalf("未闭环应 2 行（卡顿+崩溃）: %d", len(rows))
	}
	// 关键字：库名或问题描述
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Q: "acc-ex-b"}, store.LibScope{}); len(rows) != 1 {
		t.Fatalf("库名关键字应 1 行: %d", len(rows))
	}
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Q: "崩溃"}, store.LibScope{}); len(rows) != 1 {
		t.Fatalf("问题描述关键字应 1 行: %d", len(rows))
	}
	// 供应商可见集
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{}, store.LibScope{IDs: []string{libB}, Scoped: true}); len(rows) != 1 {
		t.Fatalf("供应商 scope 应只见本方库: %d", len(rows))
	}
}

func boolPtr(b bool) *bool { return &b }

// TestPickAccBatch 默认批次挑选（与前端 pickAccBatch 同规则；夹具对齐 test/frontend_pure.test.js 同名用例）。
func TestPickAccBatch(t *testing.T) {
	bs := []store.AccBatchInfo{
		{ID: "b1", BatchDate: "0824", Confirmed: 3, Complete: true, CreatedAt: 100},
		{ID: "b2", BatchDate: "0909", Confirmed: 3, Complete: false, CreatedAt: 200},
		{ID: "b3", BatchDate: "0915", Confirmed: 0, Complete: false, CreatedAt: 300},
	}
	pick := func(defaultID string, batches []store.AccBatchInfo) *store.AccBatchInfo {
		return store.PickAccBatch(defaultID, batches)
	}
	// 库属性优先（哪怕不是最优批次）
	if b := pick("b3", bs); b.ID != "b3" {
		t.Fatalf("库属性应优先: %s", b.ID)
	}
	// 无属性：确认并列 3，日期新者 b2 胜出（规则序 确认>日期>完整）
	if b := pick("", bs); b.ID != "b2" {
		t.Fatalf("确认并列应日期新者胜: %s", b.ID)
	}
	// 确认数压倒日期：confirmed=0 的 b3 日期最新也不选
	if b := pick("", []store.AccBatchInfo{bs[1], bs[2]}); b.ID != "b2" {
		t.Fatalf("确认数应压倒日期: %s", b.ID)
	}
	// 确认并列、日期新者胜
	b4 := store.AccBatchInfo{ID: "b4", BatchDate: "0920", Confirmed: 3, Complete: false, CreatedAt: 50}
	if b := pick("", []store.AccBatchInfo{bs[0], b4}); b.ID != "b4" {
		t.Fatalf("日期新者应胜: %s", b.ID)
	}
	// 四类完整压倒创建时间（同确认数同日期，规则序 确认>日期>完整>创建时间）
	b5 := store.AccBatchInfo{ID: "b5", BatchDate: "0701", Confirmed: 1, Complete: false, CreatedAt: 999}
	b6 := store.AccBatchInfo{ID: "b6", BatchDate: "0701", Confirmed: 1, Complete: true, CreatedAt: 10}
	if b := pick("", []store.AccBatchInfo{b5, b6}); b.ID != "b6" {
		t.Fatalf("四类完整应压倒创建时间: %s", b.ID)
	}
	// 全并列（确认/日期/完整相同）创建时间新者胜
	b7 := store.AccBatchInfo{ID: "b7", BatchDate: "0701", Confirmed: 1, Complete: false, CreatedAt: 400}
	if b := pick("", []store.AccBatchInfo{b5, b7}); b.ID != "b5" {
		t.Fatalf("全并列应创建时间新者胜: %s", b.ID)
	}
	// 无批次 → nil
	if b := pick("", []store.AccBatchInfo{}); b != nil {
		t.Fatalf("空切片应 nil: %+v", b)
	}
	if b := pick("", nil); b != nil {
		t.Fatalf("nil 应返回 nil: %+v", b)
	}
	// batch_date 非纯数字（如 9.28/0.72 混写）不炸，回退 created_at
	odd := []store.AccBatchInfo{
		{ID: "x1", BatchDate: "a.b", Confirmed: 0, Complete: false, CreatedAt: 10},
		{ID: "x2", BatchDate: "", Confirmed: 0, Complete: false, CreatedAt: 20},
	}
	if b := pick("", odd); b.ID != "x2" {
		t.Fatalf("非数字日期应回退 created_at: %s", b.ID)
	}
}

// TestAcceptanceExportTagExactMatch 标签筛选精确匹配（同前端 libHasTag 口径；「vue2,vue3」不含「vue」）。
func TestAcceptanceExportTagExactMatch(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libA := mustLib(t, s, "acc-tag-a")
	libB := mustLib(t, s, "acc-tag-b")
	if _, err := s.UpdateLibrary(ctx, libA, store.LibraryInput{Tags: strPtr("vue2,vue3")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAcceptanceIssue(ctx, libA, "问题A", "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAcceptanceIssue(ctx, libB, "问题B", "t1"); err != nil {
		t.Fatal(err)
	}
	// 子串「vue」不应命中（页面口径 0 行，导出必须一致）
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Tags: "vue"}, store.LibScope{}); len(rows) != 0 {
		t.Fatalf("子串标签不应命中: %d", len(rows))
	}
	// 精确命中 + 空白容忍
	if rows, _ := s.ExportAcceptanceRows(ctx, store.AccExportFilter{Tags: " vue3 ,rn "}, store.LibScope{}); len(rows) != 1 {
		t.Fatalf("精确标签应命中 1 行: %d", len(rows))
	}
}

// TestAcceptanceExportDefaultBatchColumn 导出「默认批次」列与页面组头同规则：库属性优先，未设置按候选规则。
func TestAcceptanceExportDefaultBatchColumn(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	libA := mustLib(t, s, "acc-batch-a")
	bOld := mustBatchDate(t, s, libA, "br_0.70_0701", "0701")
	mustBatchDate(t, s, libA, "br_0.72_0909", "0909")
	// 两批次都无确认信息：候选规则「批次日期新」胜出（确定性，不依赖 created_at）
	if _, err := s.CreateAcceptanceIssue(ctx, libA, "问题A", "t1"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ExportAcceptanceRows(ctx, store.AccExportFilter{}, store.LibScope{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("导出应 1 行: %d %v", len(rows), err)
	}
	if rows[0][3] != "br_0.72_0909" {
		t.Fatalf("未设置时应显示候选批次(日期新): %q", rows[0][3])
	}
	// 设置默认批次为旧批次：库属性优先
	if _, err := s.UpdateLibrary(ctx, libA, store.LibraryInput{DefaultBatchID: strPtr(bOld)}); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.ExportAcceptanceRows(ctx, store.AccExportFilter{}, store.LibScope{})
	if rows[0][3] != "br_0.70_0701" {
		t.Fatalf("库属性默认批次应优先: %q", rows[0][3])
	}
}

// mustBatchDate 建带 batch_date 的批次（默认批次挑选测试夹具）。
func mustBatchDate(t *testing.T, s *store.Store, libID, branch, date string) string {
	t.Helper()
	b, err := s.CreateBatch(context.Background(), libID, store.BatchInput{BranchName: &branch, BatchDate: &date}, "tester")
	if err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	return b.ID
}
