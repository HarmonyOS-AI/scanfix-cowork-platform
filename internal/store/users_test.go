// 账号体系测试（internal/store/users.go）：users/vendors/account_requests 三表。
// 覆盖 org×role 联动校验、密码哈希、停用/启用、供应商 seq 与删除守卫、
// 账号申请「申请→审批→建号」状态机、登录别名解析与展示名。
package store_test

import (
	"context"
	"strings"
	"testing"

	"scanfix/internal/store"
)

func TestValidOrgRole(t *testing.T) {
	// admin/viewer 仅我方；vendor_admin 仅供应商；dev/test 两阵营皆可
	cases := []struct {
		org, role string
		want      bool
	}{
		{"ours", "admin", true}, {"ours", "viewer", true},
		{"vendor", "admin", false}, {"vendor", "viewer", false},
		{"vendor", "vendor_admin", true}, {"ours", "vendor_admin", false},
		{"ours", "dev", true}, {"ours", "test", true},
		{"vendor", "dev", true}, {"vendor", "test", true},
		{"ours", "root", false}, {"", "dev", false},
	}
	for _, c := range cases {
		if got := store.ValidOrgRole(c.org, c.role); got != c.want {
			t.Errorf("ValidOrgRole(%q,%q)=%v, want %v", c.org, c.role, got, c.want)
		}
	}
}

func TestPasswordHashAndCheck(t *testing.T) {
	h, err := store.HashPassword("secret-123")
	if err != nil {
		t.Fatal(err)
	}
	if h == "secret-123" || !strings.HasPrefix(h, "$2") {
		t.Fatalf("bcrypt 哈希形态不符: %q", h)
	}
	if !store.CheckPassword(h, "secret-123") {
		t.Fatal("正确密码应校验通过")
	}
	if store.CheckPassword(h, "wrong") {
		t.Fatal("错误密码不应通过")
	}
}

func TestCreateUserValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	hash, _ := store.HashPassword("x")
	v, err := s.CreateVendor(ctx, "甲供应商", "admin")
	if err != nil {
		t.Fatal(err)
	}

	// 空用户名 / 缺密码哈希
	if _, err := s.CreateUser(ctx, store.DBUser{Username: "  ", PasswordHash: hash, Org: "ours", Role: "dev"}, "admin"); err == nil {
		t.Fatal("空用户名应报错")
	}
	if _, err := s.CreateUser(ctx, store.DBUser{Username: "u1", Org: "ours", Role: "dev"}, "admin"); err == nil {
		t.Fatal("空密码哈希应报错")
	}
	// org×role 不匹配：供应商侧不能有 admin
	if _, err := s.CreateUser(ctx, store.DBUser{Username: "u2", PasswordHash: hash, Org: "vendor", Role: "admin", VendorID: v.ID}, "admin"); err == nil {
		t.Fatal("vendor+admin 应报错")
	}
	// 供应商账号必须指定公司
	if _, err := s.CreateUser(ctx, store.DBUser{Username: "u3", PasswordHash: hash, Org: "vendor", Role: "dev"}, "admin"); err == nil {
		t.Fatal("供应商账号缺 vendor_id 应报错")
	}
	// 我方账号强制清空 vendor_id
	id, err := s.CreateUser(ctx, store.DBUser{
		Username: "dev-ours", PasswordHash: hash, Org: "ours", Role: "dev", VendorID: v.ID,
		MustChangePw: true, SuggestChangePw: true,
	}, "admin")
	if err != nil {
		t.Fatalf("建我方账号失败: %v", err)
	}
	u, err := s.GetUserByID(ctx, id)
	if err != nil || u == nil {
		t.Fatal(err)
	}
	if u.VendorID != "" {
		t.Fatalf("我方账号 vendor_id 应被清空: %q", u.VendorID)
	}
	if !u.MustChangePw {
		t.Fatalf("must_change_pw 应落库: %+v", u)
	}
	// suggest_change_pw 两条读取路径口径一致（2026-10-26 修正：GetUserByID 此前不查该列恒 false）
	if !u.SuggestChangePw {
		t.Fatalf("GetUserByID 应带出 suggest_change_pw: %+v", u)
	}
	if byName, _ := s.GetUserByUsername(ctx, "dev-ours"); byName == nil || !byName.SuggestChangePw {
		t.Fatalf("suggest_change_pw 应落库: %+v", byName)
	}
	if u.CreatedBy != "admin" || u.CreatedAt == 0 || u.DisabledAt != nil {
		t.Fatalf("归因/时间字段不符: %+v", u)
	}

	// 供应商 dev 正常建，列表联表带出公司名
	vid, err := s.CreateUser(ctx, store.DBUser{Username: "dev-v", PasswordHash: hash, Org: "vendor", Role: "dev", VendorID: v.ID}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	vu, _ := s.GetUserByID(ctx, vid)
	if vu.VendorName != "甲供应商" {
		t.Fatalf("供应商名应联表带出: %q", vu.VendorName)
	}

	// 重名 → 友好报错
	if _, err := s.CreateUser(ctx, store.DBUser{Username: "dev-ours", PasswordHash: hash, Org: "ours", Role: "test"}, "admin"); err == nil ||
		!strings.Contains(err.Error(), "用户名已存在") {
		t.Fatalf("重名应报「用户名已存在」: %v", err)
	}

	// GetUserByUsername：存在命中；不存在 → nil,nil
	byName, err := s.GetUserByUsername(ctx, "dev-ours")
	if err != nil || byName == nil || byName.ID != id {
		t.Fatalf("按名查账号失败: %+v err=%v", byName, err)
	}
	if miss, err := s.GetUserByUsername(ctx, "nobody"); err != nil || miss != nil {
		t.Fatalf("不存在应 nil,nil: %v %v", miss, err)
	}
	if n, _ := s.CountUsers(ctx); n != 2 {
		t.Fatalf("存活账号数=%d, want 2", n)
	}
}

func TestListUsersVendorScoped(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	hash, _ := store.HashPassword("x")
	v1, _ := s.CreateVendor(ctx, "供应商一", "admin")
	v2, _ := s.CreateVendor(ctx, "供应商二", "admin")
	mk := func(name, org, role, vendorID string) {
		t.Helper()
		if _, err := s.CreateUser(ctx, store.DBUser{Username: name, PasswordHash: hash, Org: org, Role: role, VendorID: vendorID}, "admin"); err != nil {
			t.Fatalf("建号 %s: %v", name, err)
		}
	}
	mk("admin1", "ours", "admin", "")
	mk("dev-ours", "ours", "dev", "")
	mk("v1-dev", "vendor", "dev", v1.ID)
	mk("v1-test", "vendor", "test", v1.ID)
	mk("v1-admin", "vendor", "vendor_admin", v1.ID)
	mk("v2-dev", "vendor", "dev", v2.ID)

	// 空 vendorID = admin 视角全量
	all, err := s.ListUsers(ctx, "")
	if err != nil || len(all) != 6 {
		t.Fatalf("全量列表: len=%d err=%v", len(all), err)
	}
	// 供应商管理员视角：只列本方 dev/test（vendor_admin 自身不列出）
	v1s, err := s.ListUsers(ctx, v1.ID)
	if err != nil || len(v1s) != 2 {
		t.Fatalf("本方列表: len=%d err=%v", len(v1s), err)
	}
	for _, u := range v1s {
		if u.VendorID != v1.ID || (u.Role != "dev" && u.Role != "test") {
			t.Fatalf("本方列表越界: %+v", u)
		}
		if u.VendorName != "供应商一" {
			t.Fatalf("供应商名应带出: %+v", u)
		}
	}
}

func TestChangeRoleAndDisableAndPassword(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	hash, _ := store.HashPassword("old")
	v, _ := s.CreateVendor(ctx, "乙供应商", "admin")
	vid, _ := s.CreateUser(ctx, store.DBUser{Username: "v-dev", PasswordHash: hash, Org: "vendor", Role: "dev", VendorID: v.ID}, "admin")
	oid, _ := s.CreateUser(ctx, store.DBUser{Username: "o-dev", PasswordHash: hash, Org: "ours", Role: "dev"}, "admin")

	// 供应商 dev → vendor_admin（合法）；→ admin（非法，org 不变重过校验）
	if ok, err := s.ChangeUserRole(ctx, vid, "vendor_admin"); err != nil || !ok {
		t.Fatalf("vendor dev→vendor_admin 应成功: ok=%v err=%v", ok, err)
	}
	if _, err := s.ChangeUserRole(ctx, vid, "admin"); err == nil {
		t.Fatal("vendor→admin 应报错")
	}
	// 我方 dev → admin 合法
	if ok, err := s.ChangeUserRole(ctx, oid, "admin"); err != nil || !ok {
		t.Fatalf("ours dev→admin 应成功: ok=%v err=%v", ok, err)
	}
	if u, _ := s.GetUserByID(ctx, oid); u.Role != "admin" {
		t.Fatalf("角色应已变更: %+v", u)
	}
	// 不存在 id → false
	if ok, err := s.ChangeUserRole(ctx, "no-such", "dev"); err != nil || ok {
		t.Fatalf("不存在账号改角色应 false: ok=%v err=%v", ok, err)
	}

	// 停用：停用后 GetUserByUsername 仍可见但 DisabledAt 非空；重复停用 false；启用往返
	if ok, err := s.SetUserDisabled(ctx, oid, true); err != nil || !ok {
		t.Fatalf("停用失败: ok=%v err=%v", ok, err)
	}
	u, _ := s.GetUserByUsername(ctx, "o-dev")
	if u == nil || u.DisabledAt == nil {
		t.Fatalf("停用标记应落库: %+v", u)
	}
	if ok, _ := s.SetUserDisabled(ctx, oid, true); ok {
		t.Fatal("重复停用应 false")
	}
	if ok, err := s.SetUserDisabled(ctx, oid, false); err != nil || !ok {
		t.Fatalf("启用失败: ok=%v err=%v", ok, err)
	}
	if u, _ = s.GetUserByID(ctx, oid); u.DisabledAt != nil {
		t.Fatalf("启用后停用标记应清空: %+v", u)
	}
	if ok, _ := s.SetUserDisabled(ctx, oid, false); ok {
		t.Fatal("重复启用应 false")
	}

	// 重置密码：hash 更新、must_change 置位、suggest 清零
	newHash, _ := store.HashPassword("new-pass")
	if ok, err := s.SetUserPassword(ctx, oid, newHash, true); err != nil || !ok {
		t.Fatalf("重置密码失败: ok=%v err=%v", ok, err)
	}
	u, _ = s.GetUserByID(ctx, oid)
	if !store.CheckPassword(u.PasswordHash, "new-pass") || store.CheckPassword(u.PasswordHash, "old") {
		t.Fatal("密码应已更换")
	}
	if !u.MustChangePw {
		t.Fatal("must_change_pw 应置位")
	}
	if u2, _ := s.GetUserByUsername(ctx, "o-dev"); u2.SuggestChangePw {
		t.Fatal("suggest_change_pw 应清零")
	}
	if ok, _ := s.SetUserPassword(ctx, "no-such", newHash, false); ok {
		t.Fatal("不存在账号改密应 false")
	}
}

func TestVendorCRUDAndDeleteGuard(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// seq 递增分配
	v1, err := s.CreateVendor(ctx, "甲公司", "admin")
	if err != nil {
		t.Fatal(err)
	}
	v2, err := s.CreateVendor(ctx, "乙公司", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if v1.Seq != 1 || v2.Seq != 2 {
		t.Fatalf("seq 应递增: %d %d", v1.Seq, v2.Seq)
	}
	// 空名 / 重名
	if _, err := s.CreateVendor(ctx, "  ", "admin"); err == nil {
		t.Fatal("空公司名应报错")
	}
	if _, err := s.CreateVendor(ctx, "甲公司", "admin"); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("重名应报错: %v", err)
	}
	// GetVendorBySeq / GetVendor 命中与未命中
	if got, _ := s.GetVendorBySeq(ctx, 2); got == nil || got.ID != v2.ID {
		t.Fatalf("按 seq 查失败: %+v", got)
	}
	if got, _ := s.GetVendorBySeq(ctx, 99); got != nil {
		t.Fatalf("不存在 seq 应 nil: %+v", got)
	}
	// 改名
	if got, err := s.UpdateVendor(ctx, v2.ID, "乙公司（改）"); err != nil || got.Name != "乙公司（改）" {
		t.Fatalf("改名失败: %+v err=%v", got, err)
	}
	if list, _ := s.ListVendors(ctx); len(list) != 2 || list[0].Name != "甲公司" {
		t.Fatalf("列表应按 seq 序: %+v", list)
	}

	// 删除守卫：名下有存活库 → 拒
	libID := mustLib(t, s, "vendor-lib")
	if n, err := s.AssignLibrariesVendor(ctx, []string{libID}, v2.ID); err != nil || n != 1 {
		t.Fatalf("分配库失败: n=%d err=%v", n, err)
	}
	if err := s.DeleteVendor(ctx, v2.ID); err == nil || !strings.Contains(err.Error(), "仍有已分配的库") {
		t.Fatalf("名下有库应拒删: %v", err)
	}
	// 收回库后名下有账号 → 拒
	if _, err := s.AssignLibrariesVendor(ctx, []string{libID}, ""); err != nil {
		t.Fatal(err)
	}
	hash, _ := store.HashPassword("x")
	if _, err := s.CreateUser(ctx, store.DBUser{Username: "v2-dev", PasswordHash: hash, Org: "vendor", Role: "dev", VendorID: v2.ID}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteVendor(ctx, v2.ID); err == nil || !strings.Contains(err.Error(), "仍有账号") {
		t.Fatalf("名下有账号应拒删: %v", err)
	}
	// 清干净后可删
	var uid string
	if err := s.DB.QueryRow(`SELECT id FROM users WHERE username='v2-dev'`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE users SET deleted_at=1 WHERE id=?`, uid); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteVendor(ctx, v2.ID); err != nil {
		t.Fatalf("清空名下后应可删: %v", err)
	}
	if got, _ := s.GetVendor(ctx, v2.ID); got != nil {
		t.Fatal("删除后应不可见")
	}
	// 删除不影响 seq 复用口径：新公司 seq = 现存 MAX+1（含已删行）
	v3, _ := s.CreateVendor(ctx, "丙公司", "admin")
	if v3.Seq != 3 {
		t.Fatalf("seq 应按全表 MAX+1: %d", v3.Seq)
	}
}

// TestAccountRequestStateMachine 申请→审批状态机：
// 提交校验 → pending → 通过建号 / 驳回留痕 → 重复审批拒绝。
func TestAccountRequestStateMachine(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	hash, _ := store.HashPassword("pw")
	v, _ := s.CreateVendor(ctx, "申请公司", "admin")

	// 校验：空用户名 / 角色仅 dev/test / 用户名已被现存账号占用
	if _, err := s.CreateAccountRequest(ctx, store.AccountRequest{Username: " ", Role: "dev", Org: "ours"}); err == nil {
		t.Fatal("空用户名应报错")
	}
	if _, err := s.CreateAccountRequest(ctx, store.AccountRequest{Username: "x1", Role: "admin", Org: "ours"}); err == nil {
		t.Fatal("申请角色仅限 dev/test")
	}
	if _, err := s.CreateUser(ctx, store.DBUser{Username: "taken", PasswordHash: hash, Org: "ours", Role: "dev"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAccountRequest(ctx, store.AccountRequest{Username: "taken", Role: "dev", Org: "ours"}); err == nil ||
		!strings.Contains(err.Error(), "已被占用") {
		t.Fatalf("占用用户名应报错: %v", err)
	}

	// 正常提交（我方 dev + 供应商 test 两条）
	idOurs, err := s.CreateAccountRequest(ctx, store.AccountRequest{
		Username: "demo_user", Name: "管示例", Org: "ours", Role: "dev",
		Reason: "需要修复权限", PasswordHash: hash, QueryCode: "qc-ours",
	})
	if err != nil {
		t.Fatalf("提交申请失败: %v", err)
	}
	idVendor, err := s.CreateAccountRequest(ctx, store.AccountRequest{
		Username: "v-zhang", Name: "张三", Org: "vendor", VendorID: v.ID, Role: "test",
		PasswordHash: hash, QueryCode: "qc-vendor",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 同用户名重复 pending 申请 → 唯一约束友好报错
	if _, err := s.CreateAccountRequest(ctx, store.AccountRequest{Username: "demo_user", Role: "dev", Org: "ours", QueryCode: "qc2"}); err == nil ||
		!strings.Contains(err.Error(), "待审批") {
		t.Fatalf("重复申请应报错: %v", err)
	}

	// 详情：状态 pending、公司名联表带出
	ar, err := s.GetAccountRequest(ctx, idVendor)
	if err != nil || ar == nil {
		t.Fatal(err)
	}
	if ar.Status != "pending" || ar.VendorName != "申请公司" || ar.Role != "test" || ar.QueryCode != "qc-vendor" {
		t.Fatalf("申请详情不符: %+v", ar)
	}
	if miss, _ := s.GetAccountRequest(ctx, "no-such"); miss != nil {
		t.Fatal("不存在申请应 nil")
	}

	// 待审批计数：全部 2 / 我方 1 / 该供应商 1 / 别家 0
	if n, _ := s.CountPendingRequests(ctx, ""); n != 2 {
		t.Fatalf("全部待审批=%d, want 2", n)
	}
	if n, _ := s.CountPendingRequests(ctx, "ours"); n != 1 {
		t.Fatalf("我方待审批=%d, want 1", n)
	}
	if n, _ := s.CountPendingRequests(ctx, v.ID); n != 1 {
		t.Fatalf("供应商待审批=%d, want 1", n)
	}
	if n, _ := s.CountPendingRequests(ctx, "other-vendor"); n != 0 {
		t.Fatalf("别家待审批=%d, want 0", n)
	}

	// 列表口径：ours=我方；vendorID=该供应商；空=全部
	if l, _ := s.ListAccountRequests(ctx, "ours"); len(l) != 1 || l[0].Username != "demo_user" {
		t.Fatalf("我方列表不符: %+v", l)
	}
	if l, _ := s.ListAccountRequests(ctx, v.ID); len(l) != 1 || l[0].Username != "v-zhang" {
		t.Fatalf("供应商列表不符: %+v", l)
	}
	if l, _ := s.ListAccountRequests(ctx, ""); len(l) != 2 {
		t.Fatalf("全部列表: len=%d", len(l))
	}

	// 申请人自助查询：用户名+查询码命中；错码不命中
	found, err := s.FindAccountRequest(ctx, "demo_user", "qc-ours")
	if err != nil || found == nil || found.ID != idOurs {
		t.Fatalf("自助查询失败: %+v err=%v", found, err)
	}
	if miss, _ := s.FindAccountRequest(ctx, "demo_user", "wrong-code"); miss != nil {
		t.Fatal("错码应查不到")
	}

	// 通过：状态 approved + 建号（角色/阵营/密码哈希直接生效，must_change_pw=0）
	done, err := s.ReviewAccountRequest(ctx, idOurs, "admin1", true, "")
	if err != nil || done == nil {
		t.Fatalf("审批通过失败: %v", err)
	}
	if done.Status != "approved" || done.Reviewer != "admin1" || done.ReviewedAt == nil {
		t.Fatalf("审批留痕不符: %+v", done)
	}
	u, err := s.GetUserByUsername(ctx, "demo_user")
	if err != nil || u == nil {
		t.Fatal("通过后应建号")
	}
	if u.Role != "dev" || u.Org != "ours" || u.MustChangePw || !store.CheckPassword(u.PasswordHash, "pw") {
		t.Fatalf("建号字段不符: %+v", u)
	}
	// 重复审批（并发双跑口径）→ 拒绝
	if _, err := s.ReviewAccountRequest(ctx, idOurs, "admin2", true, ""); err == nil ||
		!strings.Contains(err.Error(), "已审批过") {
		t.Fatalf("重复审批应拒绝: %v", err)
	}

	// 驳回：状态 rejected + 驳回理由 + 不建号
	rej, err := s.ReviewAccountRequest(ctx, idVendor, "admin1", false, "信息不全")
	if err != nil || rej == nil {
		t.Fatal(err)
	}
	if rej.Status != "rejected" || rej.RejectReason != "信息不全" || rej.Reviewer != "admin1" {
		t.Fatalf("驳回留痕不符: %+v", rej)
	}
	if u, _ := s.GetUserByUsername(ctx, "v-zhang"); u != nil {
		t.Fatal("驳回不应建号")
	}
	// 待审批清零
	if n, _ := s.CountPendingRequests(ctx, ""); n != 0 {
		t.Fatalf("审批完待审批应清零: %d", n)
	}
	// 驳回后同用户名可重新申请（部分唯一索引只约束 pending）
	if _, err := s.CreateAccountRequest(ctx, store.AccountRequest{Username: "v-zhang", Role: "test", Org: "vendor", VendorID: v.ID, QueryCode: "qc-v2"}); err != nil {
		t.Fatalf("驳回后重提申请应成功: %v", err)
	}
}

// TestResolveLoginAliasAndDisplayName 登录输入兼容解析 + 展示名（用户名↔姓名双向）。
func TestResolveLoginAliasAndDisplayName(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	hash, _ := store.HashPassword("pw")

	// 申请用户名 demo_user、姓名 管示例，通过审批建号
	id, err := s.CreateAccountRequest(ctx, store.AccountRequest{
		Username: "demo_user", Name: "管示例", Org: "ours", Role: "dev", PasswordHash: hash, QueryCode: "qc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReviewAccountRequest(ctx, id, "admin", true, ""); err != nil {
		t.Fatal(err)
	}

	// 现存用户名原样返回
	if got, err := s.ResolveLoginAlias(ctx, "demo_user"); err != nil || got != "demo_user" {
		t.Fatalf("现存用户名应原样返回: %q err=%v", got, err)
	}
	// 姓名 → 申请用户名（改名兼容链路）
	if got, err := s.ResolveLoginAlias(ctx, "管示例"); err != nil || got != "demo_user" {
		t.Fatalf("姓名应解析到用户名: %q err=%v", got, err)
	}
	// 查无此人原样返回（走正常「用户名或密码错误」）
	if got, err := s.ResolveLoginAlias(ctx, "ghost"); err != nil || got != "ghost" {
		t.Fatalf("未知输入应原样返回: %q err=%v", got, err)
	}

	// 展示名：姓名与用户名不同 → 返回姓名；相同 → 空串；无记录 → 空串
	if got := s.UserDisplayName(ctx, "demo_user"); got != "管示例" {
		t.Fatalf("展示名应为姓名: %q", got)
	}
	id2, _ := s.CreateAccountRequest(ctx, store.AccountRequest{
		Username: "samename", Name: "samename", Org: "ours", Role: "test", PasswordHash: hash, QueryCode: "qc2",
	})
	if _, err := s.ReviewAccountRequest(ctx, id2, "admin", true, ""); err != nil {
		t.Fatal(err)
	}
	if got := s.UserDisplayName(ctx, "samename"); got != "" {
		t.Fatalf("姓名同用户名应返回空: %q", got)
	}
	if got := s.UserDisplayName(ctx, "nobody"); got != "" {
		t.Fatalf("无记录应返回空: %q", got)
	}
}
