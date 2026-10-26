// 修复轮次 fix_rounds 全生命周期测试（internal/store/rounds.go）：
// 创建取号/校验、编辑已复核轮次重置回「待测试复核」、复核状态机（失败须意见）、
// 软删后最新轮状态回退、挂载对象存在性校验、轮次→对象反查。
package store_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"scanfix/internal/store"
)

// mustRoundFinding 造一个批次内白盒问题作轮次挂载对象。
func mustRoundFinding(t *testing.T, s *store.Store, batchID, key string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := s.UpsertFindings(ctx, batchID, []store.FindingIngest{{FindingKey: key, Title: "问题 " + key}}); err != nil {
		t.Fatal(err)
	}
	f := findingByKey(t, s, batchID, key)
	if f == nil {
		t.Fatalf("问题 %s 未入库", key)
	}
	return f.ID
}

func TestRoundCreateNumberingAndValidation(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	fid := mustRoundFinding(t, s, batchID, "R01")

	// 非法 owner_type 拒绝
	if _, err := s.CreateRound(ctx, "nonsense", fid, store.RoundInput{}, "dev1"); err == nil {
		t.Fatal("非法 owner_type 应报错")
	}
	// 非法修复类别拒绝
	if _, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "瞎填"}, "dev1"); err == nil {
		t.Fatal("非法 fix_type 应报错")
	}
	// URL 超长兜底拒绝
	if _, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{IssueURL: strings.Repeat("x", 501)}, "dev1"); err == nil {
		t.Fatal("超长链接应报错")
	}

	// 第一轮：轮次号 1、状态固定「待测试复核」、复核字段空、URL 去首尾空白
	id1, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{
		FixType: "lib", FixPlan: "改 A.ts", FixResult: "已改",
		IssueURL: "  https://issue/1 ", PRURL: " https://pr/1 ",
	}, "dev1")
	if err != nil {
		t.Fatalf("创建第一轮失败: %v", err)
	}
	rounds, err := s.ListRounds(ctx, "whitebox_finding", fid)
	if err != nil || len(rounds) != 1 {
		t.Fatalf("列轮次失败: err=%v len=%d", err, len(rounds))
	}
	r := rounds[0]
	if r.ID != id1 || r.RoundNo != 1 || r.Status != "待测试复核" {
		t.Fatalf("第一轮属性不符: %+v", r)
	}
	if r.IssueURL != "https://issue/1" || r.PRURL != "https://pr/1" {
		t.Fatalf("URL 应去首尾空白: %+v", r)
	}
	if r.ReviewNote != "" || r.ReviewedBy != "" || r.ReviewedAt != 0 {
		t.Fatalf("新轮次复核字段应为空: %+v", r)
	}
	if r.CreatedBy != "dev1" || r.CreatedAt == 0 {
		t.Fatalf("归因字段不符: %+v", r)
	}

	// 第二轮：轮次号 MAX+1 = 2，列表按轮次号升序
	if _, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "用例"}, "dev1"); err != nil {
		t.Fatal(err)
	}
	rounds, _ = s.ListRounds(ctx, "whitebox_finding", fid)
	if len(rounds) != 2 || rounds[0].RoundNo != 1 || rounds[1].RoundNo != 2 {
		t.Fatalf("轮次号应递增: %+v", rounds)
	}

	// 无轮次的对象：LatestRoundStatus 返回空串
	fid2 := mustRoundFinding(t, s, batchID, "R02")
	if st, err := s.LatestRoundStatus(ctx, "whitebox_finding", fid2); err != nil || st != "" {
		t.Fatalf("无轮次应返回空串: st=%q err=%v", st, err)
	}
	if st, _ := s.LatestRoundStatus(ctx, "whitebox_finding", fid); st != "待测试复核" {
		t.Fatalf("最新轮状态应待测试复核: %q", st)
	}
}

func TestRoundOwnerExists(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	fid := mustRoundFinding(t, s, batchID, "R01")

	// 存在的白盒问题 → true
	ok, err := s.RoundOwnerExists(ctx, "whitebox_finding", fid)
	if err != nil || !ok {
		t.Fatalf("存在的挂载对象应为 true: ok=%v err=%v", ok, err)
	}
	// 合法类型但 id 不存在 → false（不报错）
	if ok, err := s.RoundOwnerExists(ctx, "blackbox_case", "no-such-id"); err != nil || ok {
		t.Fatalf("不存在 id 应为 false: ok=%v err=%v", ok, err)
	}
	// 非法类型 → false
	if ok, err := s.RoundOwnerExists(ctx, "whatever", fid); err != nil || ok {
		t.Fatalf("非法类型应为 false: ok=%v err=%v", ok, err)
	}
}

// TestRoundEditResetsReview 核心状态流转：编辑已复核轮次必须重置回「待测试复核」并清空复核字段。
func TestRoundEditResetsReview(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	fid := mustRoundFinding(t, s, batchID, "R01")

	id, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "lib", FixPlan: "旧方案"}, "dev1")
	if err != nil {
		t.Fatal(err)
	}
	// 测试复核为「修复失败」+ 意见
	if err := s.ReviewRound(ctx, id, "修复失败", "复现仍崩溃", "test1"); err != nil {
		t.Fatalf("复核失败: %v", err)
	}
	r := mustListOneRound(t, s, fid)
	if r.Status != "修复失败" || r.ReviewNote != "复现仍崩溃" || r.ReviewedBy != "test1" || r.ReviewedAt == 0 {
		t.Fatalf("复核字段应写入: %+v", r)
	}

	// 开发编辑该轮 → 状态重置、复核字段清空（内容变了需重新复核）
	if err := s.UpdateRound(ctx, id, store.RoundInput{FixType: "lib", FixPlan: "新方案", FixResult: "重修完成"}); err != nil {
		t.Fatalf("编辑轮次失败: %v", err)
	}
	r = mustListOneRound(t, s, fid)
	if r.Status != "待测试复核" {
		t.Fatalf("编辑已复核轮次应重置回待测试复核: %q", r.Status)
	}
	if r.ReviewNote != "" || r.ReviewedBy != "" || r.ReviewedAt != 0 {
		t.Fatalf("编辑后复核字段应清空: %+v", r)
	}
	if r.FixPlan != "新方案" || r.FixResult != "重修完成" {
		t.Fatalf("编辑内容应写入: %+v", r)
	}
	if r.CreatedBy != "dev1" {
		t.Fatalf("编辑不应改创建归因: %+v", r)
	}

	// 编辑不存在的轮次 → sql.ErrNoRows
	if err := s.UpdateRound(ctx, "no-such-id", store.RoundInput{}); err != sql.ErrNoRows {
		t.Fatalf("编辑不存在轮次应 ErrNoRows: %v", err)
	}
	// 编辑非法类别 → 校验错误
	if err := s.UpdateRound(ctx, id, store.RoundInput{FixType: "乱写"}); err == nil {
		t.Fatal("非法 fix_type 编辑应报错")
	}
}

func TestReviewRoundGuards(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	fid := mustRoundFinding(t, s, batchID, "R01")
	id, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "lib"}, "dev1")
	if err != nil {
		t.Fatal(err)
	}

	// 非法状态拒绝
	if err := s.ReviewRound(ctx, id, "待测试复核", "", "test1"); err == nil {
		t.Fatal("非法复核状态应报错")
	}
	// 修复失败必须填意见（空白去 trim 后也算空）
	if err := s.ReviewRound(ctx, id, "修复失败", "   ", "test1"); err == nil {
		t.Fatal("修复失败无意见应报错")
	}
	// 修复失败带意见成功，意见去空白
	if err := s.ReviewRound(ctx, id, "修复失败", "  仍复现  ", "test1"); err != nil {
		t.Fatalf("修复失败复核失败: %v", err)
	}
	r := mustListOneRound(t, s, fid)
	if r.Status != "修复失败" || r.ReviewNote != "仍复现" {
		t.Fatalf("复核意见应去空白写入: %+v", r)
	}
	// 修复成功无需意见
	if err := s.ReviewRound(ctx, id, "修复成功", "", "test2"); err != nil {
		t.Fatalf("修复成功复核失败: %v", err)
	}
	r = mustListOneRound(t, s, fid)
	if r.Status != "修复成功" || r.ReviewedBy != "test2" {
		t.Fatalf("修复成功应覆盖状态与复核人: %+v", r)
	}
	// 复核不存在的轮次 → sql.ErrNoRows
	if err := s.ReviewRound(ctx, "no-such-id", "修复成功", "", "test1"); err != sql.ErrNoRows {
		t.Fatalf("复核不存在轮次应 ErrNoRows: %v", err)
	}
}

// TestDeleteRoundLatestFallback 软删最新一轮后，LatestRoundStatus 回退到上一轮。
func TestDeleteRoundLatestFallback(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	fid := mustRoundFinding(t, s, batchID, "R01")

	id1, _ := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "lib"}, "dev1")
	if err := s.ReviewRound(ctx, id1, "修复成功", "", "test1"); err != nil {
		t.Fatal(err)
	}
	id2, _ := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "lib", FixPlan: "第二轮"}, "dev1")
	// 最新轮 = 第 2 轮（待测试复核）
	if st, _ := s.LatestRoundStatus(ctx, "whitebox_finding", fid); st != "待测试复核" {
		t.Fatalf("最新轮应为第 2 轮: %q", st)
	}

	// RoundOwnerRef：存在 → 返回挂载对象
	ot, oid, err := s.RoundOwnerRef(ctx, id2)
	if err != nil || ot != "whitebox_finding" || oid != fid {
		t.Fatalf("RoundOwnerRef 不符: %q %q err=%v", ot, oid, err)
	}

	// 软删第 2 轮 → 列表只剩第 1 轮，最新状态回退为「修复成功」
	if err := s.DeleteRound(ctx, id2); err != nil {
		t.Fatalf("删除轮次失败: %v", err)
	}
	rounds, _ := s.ListRounds(ctx, "whitebox_finding", fid)
	if len(rounds) != 1 || rounds[0].RoundNo != 1 {
		t.Fatalf("删后应只剩第 1 轮: %+v", rounds)
	}
	if st, _ := s.LatestRoundStatus(ctx, "whitebox_finding", fid); st != "修复成功" {
		t.Fatalf("删最新轮后应回退到上一轮状态: %q", st)
	}
	// 已删轮次 RoundOwnerRef 返回空
	if ot, oid, err := s.RoundOwnerRef(ctx, id2); err != nil || ot != "" || oid != "" {
		t.Fatalf("已删轮次 RoundOwnerRef 应为空: %q %q err=%v", ot, oid, err)
	}
	// 重复删除 → sql.ErrNoRows
	if err := s.DeleteRound(ctx, id2); err != sql.ErrNoRows {
		t.Fatalf("重复删除应 ErrNoRows: %v", err)
	}
	// 删第 1 轮后重新创建：轮次号按存活行 MAX+1，全删后从 1 重新取号（软删行不占位）
	if err := s.DeleteRound(ctx, id1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{}, "dev1"); err != nil {
		t.Fatal(err)
	}
	rounds, _ = s.ListRounds(ctx, "whitebox_finding", fid)
	if len(rounds) != 1 || rounds[0].RoundNo != 1 {
		t.Fatalf("全删后重建轮次号应为存活 MAX+1=1: %+v", rounds)
	}
}

// mustListOneRound 断言对象恰有一条存活轮次并返回之。
func mustListOneRound(t *testing.T, s *store.Store, ownerID string) store.FixRound {
	t.Helper()
	rounds, err := s.ListRounds(context.Background(), "whitebox_finding", ownerID)
	if err != nil || len(rounds) != 1 {
		t.Fatalf("应恰有一条轮次: err=%v rounds=%+v", err, rounds)
	}
	return rounds[0]
}
