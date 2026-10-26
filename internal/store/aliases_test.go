// 人员别名映射测试（internal/store/aliases.go）：CRUD 校验、归属口径（供应商可见集）、
// 匹配键归一化（小写）、三张映射表（AliasMaps / VendorAliasKeys / AliasUserByKeys）。
package store_test

import (
	"context"
	"strings"
	"testing"

	"scanfix/internal/store"
)

func TestUserAliasCRUDAndValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	v, err := s.CreateVendor(ctx, "别名公司", "admin")
	if err != nil {
		t.Fatal(err)
	}

	// 校验：空平台用户名 / login 与 git_author 双空 / 供应商人员缺归属公司
	if _, err := s.CreateUserAlias(ctx, store.UserAlias{PlatformUsername: " ", GitcodeLogin: "x"}); err == nil {
		t.Fatal("空平台用户名应报错")
	}
	if _, err := s.CreateUserAlias(ctx, store.UserAlias{PlatformUsername: "张三"}); err == nil {
		t.Fatal("双键皆空应报错")
	}
	if _, err := s.CreateUserAlias(ctx, store.UserAlias{PlatformUsername: "李四", GitcodeLogin: "lisi", Org: "vendor"}); err == nil {
		t.Fatal("供应商人员缺归属公司应报错")
	}

	// 我方人员（Org 空 → 归一为 ours 且清 vendor_id）
	idOurs, err := s.CreateUserAlias(ctx, store.UserAlias{
		PlatformUsername: "王五", GitcodeLogin: " WangWu ", GitAuthor: "wangwu@corp.com",
		Note: "RN 组", VendorID: "应被清掉",
	})
	if err != nil {
		t.Fatalf("建我方映射失败: %v", err)
	}
	a, err := s.GetUserAlias(ctx, idOurs)
	if err != nil || a == nil {
		t.Fatal(err)
	}
	if a.PlatformUsername != "王五" || a.GitcodeLogin != "WangWu" || a.Org != "ours" || a.VendorID != "" {
		t.Fatalf("我方映射字段不符（去空白/归一 ours/清 vendor）: %+v", a)
	}

	// 供应商人员
	idVendor, err := s.CreateUserAlias(ctx, store.UserAlias{
		PlatformUsername: "赵六", GitcodeLogin: "zhaoliu", Org: "vendor", VendorID: v.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// login 唯一冲突 → 友好报错
	if _, err := s.CreateUserAlias(ctx, store.UserAlias{PlatformUsername: "别人", GitcodeLogin: "WangWu"}); err == nil ||
		!strings.Contains(err.Error(), "已有映射") {
		t.Fatalf("重复 login 应报错: %v", err)
	}

	// 更新：改 git_author；不存在 → false
	ok, err := s.UpdateUserAlias(ctx, store.UserAlias{ID: idVendor, PlatformUsername: "赵六", GitcodeLogin: "zhaoliu", GitAuthor: "zl@vendor.com", Note: "测试组"})
	if err != nil || !ok {
		t.Fatalf("更新映射失败: ok=%v err=%v", ok, err)
	}
	a, _ = s.GetUserAlias(ctx, idVendor)
	if a.GitAuthor != "zl@vendor.com" || a.Note != "测试组" {
		t.Fatalf("更新未生效: %+v", a)
	}
	if ok, err := s.UpdateUserAlias(ctx, store.UserAlias{ID: "no-such", PlatformUsername: "x", GitcodeLogin: "y"}); err != nil || ok {
		t.Fatalf("更新不存在应 false: ok=%v err=%v", ok, err)
	}
	// 更新空用户名拒绝
	if _, err := s.UpdateUserAlias(ctx, store.UserAlias{ID: idVendor, PlatformUsername: ""}); err == nil {
		t.Fatal("更新空用户名应报错")
	}

	// 归属可见集：供应商视角 = 我方 ∪ 本方（不含别家）
	v2, _ := s.CreateVendor(ctx, "别家公司", "admin")
	if _, err := s.CreateUserAlias(ctx, store.UserAlias{PlatformUsername: "别家人", GitcodeLogin: "other", Org: "vendor", VendorID: v2.ID}); err != nil {
		t.Fatal(err)
	}
	scoped, err := s.ListUserAliasesScoped(ctx, v.ID)
	if err != nil || len(scoped) != 2 {
		t.Fatalf("供应商可见集: len=%d err=%v", len(scoped), err)
	}
	for _, x := range scoped {
		if x.PlatformUsername == "别家人" {
			t.Fatal("供应商不应看到别家人员")
		}
	}
	if all, _ := s.ListUserAliases(ctx); len(all) != 3 {
		t.Fatalf("我方视角应全表: len=%d", len(all))
	}

	// 软删：GetUserAlias 不可见，重复删 false
	if ok, err := s.DeleteUserAlias(ctx, idOurs); err != nil || !ok {
		t.Fatalf("删除映射失败: ok=%v err=%v", ok, err)
	}
	if a, _ := s.GetUserAlias(ctx, idOurs); a != nil {
		t.Fatal("删除后应不可见")
	}
	if ok, _ := s.DeleteUserAlias(ctx, idOurs); ok {
		t.Fatal("重复删除应 false")
	}
}

func TestAliasMapsAndKeys(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	v, _ := s.CreateVendor(ctx, "键公司", "admin")
	if _, err := s.CreateUserAlias(ctx, store.UserAlias{
		PlatformUsername: "王小明", GitcodeLogin: "WangXM", GitAuthor: "Wang XM <wxm@corp.com>",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUserAlias(ctx, store.UserAlias{
		PlatformUsername: "陈供应", GitcodeLogin: "ChenGY", Org: "vendor", VendorID: v.ID,
	}); err != nil {
		t.Fatal(err)
	}

	// AliasMaps：key 小写归一
	byLogin, byGit, err := s.AliasMaps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if byLogin["wangxm"] != "王小明" || byGit["wang xm <wxm@corp.com>"] != "王小明" {
		t.Fatalf("AliasMaps 不符: %+v %+v", byLogin, byGit)
	}
	if byLogin["chengy"] != "陈供应" {
		t.Fatalf("供应商人员也应进 AliasMaps: %+v", byLogin)
	}

	// VendorAliasKeys：仅该供应商人员；login+git_author+平台用户名（中文 login 场景）皆入键
	keys, err := s.VendorAliasKeys(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(keys, "|")
	if !strings.Contains(joined, "chengy") || !strings.Contains(joined, "陈供应") {
		t.Fatalf("VendorAliasKeys 应含 login 与中文名: %v", keys)
	}
	if strings.Contains(joined, "wangxm") {
		t.Fatalf("VendorAliasKeys 不应含我方人员: %v", keys)
	}

	// AliasUserByKeys：login/git_author/平台用户名三键都映射
	byKeys, err := s.AliasUserByKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if byKeys["wangxm"] != "王小明" || byKeys["wang xm <wxm@corp.com>"] != "王小明" || byKeys["王小明"] != "王小明" {
		t.Fatalf("AliasUserByKeys 不符: %+v", byKeys)
	}
	if byKeys["陈供应"] != "陈供应" {
		t.Fatalf("供应商中文名键缺失: %+v", byKeys)
	}
}
