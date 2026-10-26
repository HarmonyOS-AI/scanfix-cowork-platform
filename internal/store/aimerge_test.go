// AI 同修复并组判定缓存测试（internal/store/aimerge.go）：
// pair 字典序归一、判定结论缓存读写（判否也缓存）、同 pair 覆盖更新、按组清理。
package store_test

import (
	"context"
	"testing"

	"scanfix/internal/store"
)

func TestNormAIMergePair(t *testing.T) {
	// 字典序归一：(a,b) 与 (b,a) 应归到同一对
	if a, b := store.NormAIMergePair("g-b", "g-a"); a != "g-a" || b != "g-b" {
		t.Fatalf("应字典序归一: %q %q", a, b)
	}
	if a, b := store.NormAIMergePair("g-a", "g-b"); a != "g-a" || b != "g-b" {
		t.Fatalf("已有序应原样: %q %q", a, b)
	}
}

func TestAIMergeVerdictCache(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// 无缓存 → nil,nil
	if v, err := s.GetAIMergeVerdict(ctx, "g1", "g2"); err != nil || v != nil {
		t.Fatalf("无缓存应 nil,nil: %v %v", v, err)
	}

	// 判同落缓存（故意反向传参，验证读侧归一）
	if err := s.SaveAIMergeVerdict(ctx, "g2", "g1", "100|200", 1, "同一崩溃修复"); err != nil {
		t.Fatal(err)
	}
	v, err := s.GetAIMergeVerdict(ctx, "g1", "g2")
	if err != nil || v == nil {
		t.Fatalf("缓存应可读: %v %v", v, err)
	}
	if v.GroupA != "g1" || v.GroupB != "g2" {
		t.Fatalf("pair 应归一存储: %+v", v)
	}
	if v.Verdict != 1 || v.Reason != "同一崩溃修复" || v.PairState != "100|200" || v.JudgedAt == 0 {
		t.Fatalf("缓存字段不符: %+v", v)
	}

	// 判否也落缓存（避免每轮同步重复调 AI）
	if err := s.SaveAIMergeVerdict(ctx, "g1", "g3", "100|300", 0, "根因不同"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.GetAIMergeVerdict(ctx, "g3", "g1"); v == nil || v.Verdict != 0 || v.Reason != "根因不同" {
		t.Fatalf("判否结论应缓存: %+v", v)
	}

	// 同 pair 覆盖更新（状态变化后重判的新结论）
	if err := s.SaveAIMergeVerdict(ctx, "g1", "g2", "101|200", 0, "标题相似但文件不同"); err != nil {
		t.Fatal(err)
	}
	v, _ = s.GetAIMergeVerdict(ctx, "g2", "g1")
	if v == nil || v.Verdict != 0 || v.PairState != "101|200" || v.Reason != "标题相似但文件不同" {
		t.Fatalf("同 pair 应覆盖更新: %+v", v)
	}

	// 按组清理：涉及 g1 的两行全删，与 g1 无关的保留
	if err := s.SaveAIMergeVerdict(ctx, "g4", "g5", "4|5", 1, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAIMergeVerdictsOf(ctx, "g1"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.GetAIMergeVerdict(ctx, "g1", "g2"); v != nil {
		t.Fatalf("涉及被并组的缓存应清: %+v", v)
	}
	if v, _ := s.GetAIMergeVerdict(ctx, "g1", "g3"); v != nil {
		t.Fatalf("group_b 侧的缓存也应清: %+v", v)
	}
	if v, _ := s.GetAIMergeVerdict(ctx, "g4", "g5"); v == nil {
		t.Fatal("无关 pair 缓存应保留")
	}
}
