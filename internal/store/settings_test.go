// 平台级键值设置测试（internal/store/settings.go）：问题类型枚举的默认值兜底、
// 去空去重保序写入、追加单个类型。
package store_test

import (
	"context"
	"reflect"
	"testing"

	"scanfix/internal/store"
)

func TestProblemTypesDefaultAndSet(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// 未配置 → 内置默认（返回副本，改返回值不影响内置）
	got, err := s.GetProblemTypes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, store.DefaultDevProblemTypes) {
		t.Fatalf("默认枚举不符: %v", got)
	}
	got[0] = "篡改"
	again, _ := s.GetProblemTypes(ctx)
	if again[0] == "篡改" {
		t.Fatal("默认值应返回副本，外部篡改不应影响")
	}

	// 写入：去空白、去重、保序
	if err := s.SetProblemTypes(ctx, []string{"崩溃", " 功能异常 ", "崩溃", "", "  ", "卡顿"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetProblemTypes(ctx)
	if !reflect.DeepEqual(got, []string{"崩溃", "功能异常", "卡顿"}) {
		t.Fatalf("去空去重保序不符: %v", got)
	}

	// 全空 → 拒绝且不落库
	if err := s.SetProblemTypes(ctx, []string{"", "  "}); err == nil {
		t.Fatal("全空枚举应报错")
	}
	got, _ = s.GetProblemTypes(ctx)
	if !reflect.DeepEqual(got, []string{"崩溃", "功能异常", "卡顿"}) {
		t.Fatalf("拒绝后枚举不应变化: %v", got)
	}

	// 覆盖写
	if err := s.SetProblemTypes(ctx, []string{"兼容性"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProblemTypes(ctx); !reflect.DeepEqual(got, []string{"兼容性"}) {
		t.Fatalf("覆盖写不符: %v", got)
	}
}

func TestAppendProblemType(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// 空名拒绝
	if _, _, err := s.AppendProblemType(ctx, "  "); err == nil {
		t.Fatal("空类型名应报错")
	}
	// 追加新类型：added=true，返回最新枚举（默认值 + 新值）
	types, added, err := s.AppendProblemType(ctx, "安全")
	if err != nil || !added {
		t.Fatalf("追加失败: added=%v err=%v", added, err)
	}
	want := append(append([]string{}, store.DefaultDevProblemTypes...), "安全")
	if !reflect.DeepEqual(types, want) {
		t.Fatalf("追加后枚举不符: %v", want)
	}
	// 再读应持久化
	if got, _ := s.GetProblemTypes(ctx); !reflect.DeepEqual(got, want) {
		t.Fatalf("追加后读取不符: %v", got)
	}
	// 已存在（含首尾空白）→ added=false，枚举不变
	types, added, err = s.AppendProblemType(ctx, " 安全 ")
	if err != nil || added {
		t.Fatalf("重复追加应 added=false: added=%v err=%v", added, err)
	}
	if !reflect.DeepEqual(types, want) {
		t.Fatalf("重复追加不应改变枚举: %v", types)
	}
}
