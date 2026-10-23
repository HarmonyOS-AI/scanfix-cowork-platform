package prsync

import (
	"testing"

	"scanfix/internal/store"
)

// 归属判定场景测试（2026-10-23 用户要求：改动要多场景构造验证）。
// 覆盖：单库直通 / 分支精确 / 包名包含 / 作者责任人 / 文件判包 / 稳定兜底。

func libs() []LibPickInfo {
	return []LibPickInfo{
		{Lib: store.Library{ID: "lib-ni", Name: "network_info_plus"}, DevOwner: "张示例",
			Branches: []string{"br_network_info_plus_v7.0.0_ohos_network_info_plus_1004"},
			PkgPaths: []string{"packages/network_info_plus/network_info_plus"}},
		{Lib: store.Library{ID: "lib-ai", Name: "android_intent_plus"}, DevOwner: "评审丁",
			Branches: []string{"br_android_intent_plus-v6.0.0_ohos_android_intent_plus_1003"},
			PkgPaths: []string{"packages/android_intent_plus"}},
		{Lib: store.Library{ID: "lib-sp", Name: "share_plus"},
			Branches: []string{"br_share_plus-v12.0.1_ohos_0907"},
			PkgPaths: []string{"packages/share_plus"}},
	}
}

func TestPickOwnerLib(t *testing.T) {
	aliases := map[string]string{"demo_gitcode": "张示例", "duomai": "多麦"}
	rl := libs()

	cases := []struct {
		name      string
		base      string
		author    string
		files     []string
		wantID    string
		wantMatch bool
	}{
		{"分支精确命中", "br_network_info_plus_v7.0.0_ohos_network_info_plus_1004", "", nil, "lib-ni", true},
		{"base含包名", "br_share_plus-v12.0.1_ohos_0907", "", nil, "lib-sp", true},
		{"库名去前缀包含", "master_android_intent_plus_1003", "", nil, "lib-ai", true},
		{"裸master+作者责任人", "master", "demo_gitcode", nil, "lib-ni", true},
		{"裸master+文件判包", "master", "nobody", []string{"packages/share_plus/lib/share.dart", "README.md"}, "lib-sp", true},
		{"全无线索稳定兜底", "master", "nobody", []string{"README.md"}, "lib-ai", false}, // 名称排序首个=android_intent_plus
		{"作者未映射不命中责任人", "master", "unknown_login", nil, "lib-ai", false},
		{"责任人空不命中", "master", "someone", nil, "lib-ai", false},
		{"作者多库责任人留给文件判包", "master", "duomai", []string{"packages/share_plus/lib/x.dart"}, "lib-sp", true}, // duomai 是 ni+ai 两库责任人，文件判包收窄到 sp
	}
	// 多责任人场景单独构造：多麦同时负责 ni 和 ai 两个子库
	duoLibs := libs()
	duoLibs[1].DevOwner = "多麦"
	duoLibs[0].DevOwner = "多麦"

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useLibs := rl
			if tc.name == "作者多库责任人留给文件判包" {
				useLibs = duoLibs
			}
			got, matched := pickOwnerLib(useLibs, tc.base, tc.author, aliases, tc.files)
			if got.ID != tc.wantID {
				t.Errorf("base=%q author=%q files=%v → got %s, want %s", tc.base, tc.author, tc.files, got.ID, tc.wantID)
			}
			if matched != tc.wantMatch {
				t.Errorf("matched=%v, want %v", matched, tc.wantMatch)
			}
		})
	}
}

func TestPickOwnerLibSingleLib(t *testing.T) {
	one := libs()[:1]
	got, matched := pickOwnerLib(one, "master", "", nil, nil)
	if got.ID != "lib-ni" || !matched {
		t.Errorf("单库应直通: got %s matched=%v", got.ID, matched)
	}
}
