// 自动发现命名推断纯函数测试：类型/标签、框架版本、基础分支、日期段校验。不起真 git / HTTP。
package gitfetch

import "testing"

// TestFilterDatedBranches 只保留结尾带合法 MMDD 的分支（分隔符 _/-/空格），并排除 APP_ 应用工程分支。
func TestFilterDatedBranches(t *testing.T) {
	in := []string{"br_rnoh0.72_0824", "master_0908", "br_3.27-0909", "master", "fix_0.72",
		"APP_demo_0101",   // APP_ 是应用工程分支，不是三方库扫描批次
		"myAPP_demo_0101", // 仅排除开头 APP_，不误伤中间包含该文本的库分支
		"br_x_1332",       // 13 月非法
		"br_x_0230",       // 合法
		"br_x_0231x",      // 日期段后还有字符，不匹配结尾
		"0824",            // 纯数字无分隔符，不匹配
	}
	got := filterDatedBranches(in)
	want := map[string]bool{"br_rnoh0.72_0824": true, "master_0908": true, "br_3.27-0909": true, "myAPP_demo_0101": true, "br_x_0230": true}
	if len(got) != len(want) {
		t.Fatalf("应留 %d 条，实际 %v", len(want), got)
	}
	for _, b := range got {
		if !want[b] {
			t.Errorf("不应保留 %q", b)
		}
	}
}

// TestBatchDateOf 取分支结尾 MMDD。
func TestBatchDateOf(t *testing.T) {
	if got := batchDateOf("br_rnoh0.72_0824"); got != "0824" {
		t.Errorf("batchDateOf = %q", got)
	}
	if got := batchDateOf("master"); got != "" {
		t.Errorf("无日期段应为空，实际 %q", got)
	}
}

// TestValidMMDD 月日合法性。
func TestValidMMDD(t *testing.T) {
	for _, ok := range []string{"0101", "1231", "0230", "0630"} {
		if !validMMDD(ok) {
			t.Errorf("validMMDD(%q) 应为 true", ok)
		}
	}
	for _, bad := range []string{"0000", "1301", "1232", "0100", "123", "12345", "abcd"} {
		if validMMDD(bad) {
			t.Errorf("validMMDD(%q) 应为 false", bad)
		}
	}
}

// TestTokenContains 包名 token 边界匹配（防 share 误配 share_plus）。
func TestTokenContains(t *testing.T) {
	cases := []struct {
		s, token string
		want     bool
	}{
		{"br_share_plus-v12.0.1_ohos", "share_plus", true},
		{"br_share_plus-v12.0.1_ohos", "share", true}, // _ 非字母数字即边界；防 share 抢 share_plus 靠 matchPkgBranch 最长包名优先
		{"master_gsyvideoplayer", "gsyvideoplayer", true},
		{"share", "share", true},   // 整串即 token
		{"xshare", "share", false}, // 左侧紧邻字母
		{"sharex", "share", false}, // 右侧紧邻字母
		{"xsharex", "share", false},
		{"br-share", "share", true}, // 横杠边界
		{"br.share", "share", true}, // 点边界
	}
	for _, tc := range cases {
		if got := tokenContains(tc.s, tc.token); got != tc.want {
			t.Errorf("tokenContains(%q, %q) = %v, want %v", tc.s, tc.token, got, tc.want)
		}
	}
}

// TestInferTypeTags 上游组织优先，退回仓名前缀。
func TestInferTypeTags(t *testing.T) {
	cases := []struct {
		parentOrg, name, wantTyp, wantTags string
	}{
		{"EXAMPLE-RN", "anything", "rn", ""},
		{"EXAMPLE-Flutter", "anything", "flutter", "flutter高优先级"},
		{"EXAMPLE-Application", "x", "sdk", "SDK高优先级"},
		{"EXAMPLE-Application-Samples", "x", "sdk", "SDK高优先级"},
		{"", "rntpc_modal", "rn", ""},
		{"", "react-native-svg", "rn", ""},
		{"", "fluttertpc_plus", "flutter", "flutter高优先级"},
		{"", "flutter_plugins", "flutter", "flutter高优先级"},
		{"", "datetimepicker", "sdk", "SDK高优先级"},
		{"UnknownOrg", "datetimepicker", "sdk", "SDK高优先级"}, // 未知组织退回前缀推断
	}
	for _, tc := range cases {
		typ, tags := inferTypeTags(tc.parentOrg, tc.name)
		if typ != tc.wantTyp || tags != tc.wantTags {
			t.Errorf("inferTypeTags(%q, %q) = (%q,%q), want (%q,%q)",
				tc.parentOrg, tc.name, typ, tags, tc.wantTyp, tc.wantTags)
		}
	}
}

// TestInferVersion 分支名 → 框架版本，按库类型区分（v 前缀/_ohos 是库自身版本，仅 SDK 采用）。
func TestInferVersion(t *testing.T) {
	cases := []struct {
		branch, libType, want string
	}{
		{"master_0908", "sdk", "master"},
		{"master_GSYVideoPlayer_0910", "sdk", "master"},
		{"br_rnoh0.72_0824", "rn", "0.72"},
		{"br_rnoh0.77_1020", "flutter", "0.77"}, // rnoh 段优先于类型
		{"br_3.27-0909", "flutter", "3.27"},
		{"0.72_0823dev_0824", "rn", "0.72"},
		{"br_share_plus-v12.0.1_ohos_0907", "flutter", ""},   // 库自身版本号，flutter 不采用
		{"br_share_plus-v12.0.1_ohos_0907", "sdk", "12.0.1"}, // SDK 约定填库版本
		{"v4.7.0_0901", "sdk", "4.7.0"},                      // v 前缀剥离
		{"fix_something", "rn", ""},                          // 无版本段
	}
	for _, tc := range cases {
		if got := inferVersion(tc.branch, tc.libType); got != tc.want {
			t.Errorf("inferVersion(%q, %q) = %q, want %q", tc.branch, tc.libType, got, tc.want)
		}
	}
}

// TestInferBaseBranch 剥日期段后逐级剥尾段，第一个真实存在的分支即基础分支。
func TestInferBaseBranch(t *testing.T) {
	all := []string{"br_rnoh0.72", "br_3.27", "master", "0.72"}
	cases := []struct {
		branch string
		want   string
	}{
		{"br_rnoh0.72_0824", "br_rnoh0.72"}, // 剥日期段直接命中
		{"br_3.27-0909", "br_3.27"},         // 横杠分隔
		{"0.72_0823dev_0824", "0.72"},       // 剥日期→0.72_0823dev 不存在→再剥→0.72 命中
		{"master_0908", "master"},
		{"br_unknown_0909", ""},                   // 逐级剥完都不存在 → 空（待人工标注）
		{"br_rnoh0.72_0824_extra", "br_rnoh0.72"}, // 日期段不在结尾不剥日期，但逐级剥尾仍可命中真实分支
	}
	for _, tc := range cases {
		if got := inferBaseBranch(tc.branch, all); got != tc.want {
			t.Errorf("inferBaseBranch(%q) = %q, want %q", tc.branch, got, tc.want)
		}
	}
}
