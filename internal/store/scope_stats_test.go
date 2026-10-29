package store_test

import (
	"context"
	"reflect"
	"sort"
	"testing"
)

// TestLibraryIDsByStatsFilter 统计页类型/标签/开发/测试责任人单条件与组合筛选。
func TestLibraryIDsByStatsFilter(t *testing.T) {
	s := newTestStore(t)
	rn := mustLib(t, s, "stats-rn")
	flutter := mustLib(t, s, "stats-flutter")
	sdk := mustLib(t, s, "stats-sdk")
	deleted := mustLib(t, s, "stats-deleted")
	seed := func(id, typ, tags, dev, test string, deletedAt bool) {
		t.Helper()
		var del any
		if deletedAt {
			del = 1
		}
		if _, err := s.DB.Exec(`UPDATE libraries SET project_type=?,tags=?,dev_owner=?,test_owner=?,deleted_at=? WHERE id=?`, typ, tags, dev, test, del, id); err != nil {
			t.Fatal(err)
		}
	}
	seed(rn, "rn", "第一批, 高1", "张三", "李四", false)
	seed(flutter, "flutter", "第二批,高1", "王五", "赵六", false)
	seed(sdk, "sdk", "第一批", "张三", "赵六", false)
	seed(deleted, "rn", "第一批", "张三", "李四", true)

	for _, tc := range []struct {
		name, typ, tag, dev, test string
		want                      []string
	}{
		{"类型 RN", "rn", "", "", "", []string{rn}},
		{"类型 Flutter", "flutter", "", "", "", []string{flutter}},
		{"类型 SDK", "sdk", "", "", "", []string{sdk}},
		{"标签精确且兼容空格", "", "高1", "", "", []string{rn, flutter}},
		{"标签不做子串误配", "", "第一", "", "", []string{}},
		{"开发责任人", "", "", "张三", "", []string{rn, sdk}},
		{"测试责任人", "", "", "", "赵六", []string{flutter, sdk}},
		{"组合条件", "rn", "第一批", "张三", "李四", []string{rn}},
		{"组合无匹配", "rn", "第一批", "不存在", "李四", []string{}},
		{"软删库不纳入", "", "第一批", "", "", []string{rn, sdk}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.LibraryIDsByStatsFilter(context.Background(), tc.typ, tc.tag, tc.dev, tc.test)
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(got)
			want := append([]string{}, tc.want...)
			sort.Strings(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("筛选结果=%v，期望 %v", got, want)
			}
		})
	}
}
