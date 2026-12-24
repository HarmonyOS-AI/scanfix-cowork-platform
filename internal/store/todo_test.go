// 待办中心计算引擎测试（internal/store/todo.go）：
// 覆盖产生→消除→再产生的生命周期、dedup 幂等、供应商隔离、责任人兜底、各类型规则。
package store_test

import (
	"context"
	"testing"
	"time"

	"scanfix/internal/store"
)

// mustTodoUser 造活跃账号（PasswordHash 占位即可，计算只看角色/归属）。
func mustTodoUser(t *testing.T, s *store.Store, username, org, role, vendorID string) {
	t.Helper()
	if _, err := s.CreateUser(context.Background(), store.DBUser{
		Username: username, PasswordHash: "x", Org: org, Role: role, VendorID: vendorID,
	}, "admin"); err != nil {
		t.Fatalf("建账号 %s 失败: %v", username, err)
	}
}

// mustFinding 直插一条白盒问题（待确认）。
func mustFinding(t *testing.T, s *store.Store, batchID, key string) string {
	t.Helper()
	id := "f-" + key
	if _, err := s.DB.Exec(`INSERT INTO whitebox_findings(id,batch_id,finding_key,title,problem_type,raw)
		VALUES(?,?,?,?,'crash','{}')`, id, batchID, key, "标题 "+key); err != nil {
		t.Fatal(err)
	}
	return id
}

// todoCountOf 某账号某类型 open 数。
func todoCountOf(t *testing.T, s *store.Store, username, typ string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM todo_items WHERE username=? AND type=? AND status='open'`, username, typ).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// compute 跑一轮计算（失败即 fatal）。
func compute(t *testing.T, s *store.Store) {
	t.Helper()
	if _, err := s.ComputeTodos(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// TestTodoLifecycle 核心生命周期：D1 确认消除 → D2 修复未启动 → 登记轮次消除 → T2 待复核 → 复核消除；连跑幂等。
func TestTodoLifecycle(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	var libID string
	if err := s.DB.QueryRow(`SELECT library_id FROM scan_batches WHERE id=?`, batchID).Scan(&libID); err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	mustTodoUser(t, s, "testA", "ours", "test", "")
	mustTodoUser(t, s, "adm", "ours", "admin", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA', test_owner='testA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fid := mustFinding(t, s, batchID, "C03-T01")

	// 未确认前：不产生任何修复侧待办（D1 逐条待确认已下线，不再生成）
	compute(t, s)
	if todoCountOf(t, s, "devA", "D1") != 0 || todoCountOf(t, s, "devA", "D2") != 0 {
		t.Fatal("未确认前不应有 D1/D2（D1 已下线）")
	}

	// 确认有效 → D2 出现（无轮次无修复组）
	if _, err := s.DevConfirm(ctx, fid, "是问题", "崩溃", "L1", "", "", "", "", "", "", "", "devA"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "devA", "D2") != 1 {
		t.Fatalf("确认后应 D2=1，实际 %d", todoCountOf(t, s, "devA", "D2"))
	}
	// 连跑第二轮：dedup 不重复、不产生新行
	compute(t, s)
	var open int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM todo_items WHERE username='devA' AND type='D2' AND status='open'`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 1 {
		t.Fatalf("连跑后 D2 应仍只有 1 条 open，实际 %d", open)
	}

	// 登记修复轮次 → D2 消除、T2 出现（待测试复核）
	rid, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "lib", FixPlan: "修", FixResult: "好"}, "devA")
	if err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "devA", "D2") != 0 || todoCountOf(t, s, "testA", "T2") != 1 {
		t.Fatalf("轮次后应 D2=0 T2=1，实际 %d/%d", todoCountOf(t, s, "devA", "D2"), todoCountOf(t, s, "testA", "T2"))
	}
	// 复核/修复类待办必须直达「修复与验证」tab（链接带 /fix 后缀）
	var t2link string
	if err := s.DB.QueryRow(`SELECT link FROM todo_items WHERE type='T2' AND username='testA'`).Scan(&t2link); err != nil {
		t.Fatal(err)
	}
	if t2link != "#/issue/"+fid+"/fix" {
		t.Fatalf("T2 链接应直达修复与验证 tab: %s", t2link)
	}

	// 复核成功 → T2 消除
	if err := s.ReviewRound(ctx, rid, "修复成功", "", "testA"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "testA", "T2") != 0 {
		t.Fatal("复核后 T2 应消除")
	}

	// 新增一轮复核失败 → D5 回退待办出现
	if _, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "lib", FixPlan: "再修", FixResult: "失败"}, "devA"); err != nil {
		t.Fatal(err)
	}
	rid2 := ""
	if err := s.DB.QueryRow(`SELECT id FROM fix_rounds WHERE owner_id=? ORDER BY round_no DESC LIMIT 1`, fid).Scan(&rid2); err != nil {
		t.Fatal(err)
	}
	if err := s.ReviewRound(ctx, rid2, "修复失败", "还有问题", "testA"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "devA", "D5") != 1 {
		t.Fatal("复核失败应产生 D5 回退待办")
	}
	var d5link string
	if err := s.DB.QueryRow(`SELECT link FROM todo_items WHERE type='D5' AND username='devA'`).Scan(&d5link); err != nil {
		t.Fatal(err)
	}
	if d5link != "#/issue/"+fid+"/fix" {
		t.Fatalf("D5 链接应直达修复与验证 tab: %s", d5link)
	}

	// 7 天保留清理：分批只删超期 resolved，open、近期 resolved、无时间戳旧行均保留
	nowSec := time.Now().Unix()
	oldTs := nowSec - 10*86400
	newTs := nowSec - 2*86400
	for i := 0; i < 5; i++ {
		if _, err := s.DB.Exec(`INSERT INTO todo_items(id,dedup_key,type,username,object_type,object_id,title,link,first_seen_at,last_seen_at,status,resolved_at)
			VALUES(?,?,'D3','retU','case',?,'t','#',1,1,'resolved',?)`,
			"ret-old-"+string(rune('a'+i)), "ret-k-old-"+string(rune('a'+i)), "o"+string(rune('1'+i)), oldTs); err != nil {
			t.Fatalf("造超期 resolved 失败: %v", err)
		}
	}
	if _, err := s.DB.Exec(`INSERT INTO todo_items(id,dedup_key,type,username,object_type,object_id,title,link,first_seen_at,last_seen_at,status,resolved_at) VALUES
		('ret-new','ret-k-new','D3','retU','case','oN','t','#',?,?,'resolved',?),
		('ret-zero','ret-k-zero','D3','retU','case','oZ','t','#',?,?,'resolved',0),
		('ret-open','ret-k-open','D3','retU','case','oO','t','#',?,?, 'open',NULL)`,
		nowSec, nowSec, newTs, nowSec, nowSec, nowSec, nowSec); err != nil {
		t.Fatalf("造对照待办失败: %v", err)
	}
	cutoff := nowSec - 7*86400
	delSum := int64(0)
	for round := 0; round < 10; round++ {
		n, err := s.PruneResolvedTodosBatch(ctx, cutoff, 2) // 小批 2 行测试分批循环
		if err != nil {
			t.Fatalf("分批清理失败: %v", err)
		}
		delSum += n
		if n < 2 {
			break
		}
	}
	if delSum != 5 {
		t.Fatalf("应恰好删除 5 条超期 resolved，实际 %d", delSum)
	}
	var kept int
	s.DB.QueryRow(`SELECT COUNT(*) FROM todo_items WHERE id LIKE 'ret-%'`).Scan(&kept)
	if kept != 3 { // ret-new、ret-zero、ret-open 保留
		t.Fatalf("保留行数应为 3，实际 %d", kept)
	}
	if todoCountOf(t, s, "retU", "D3") != 1 {
		t.Fatalf("open 行被误删")
	}
}

// TestTodoVendorIsolation 供应商隔离 + 未指派不产生事件：供应商库待办只派本方责任人；
// 未指派开发/测试责任人的库完全不产生待办（2026-10-27 用户定，A1 兜底也已下线）。
func TestTodoVendorIsolation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	v, err := s.CreateVendor(ctx, "迅捷科技", "admin")
	if err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "vdev", "vendor", "test", v.ID)
	mustTodoUser(t, s, "vadm", "vendor", "vendor_admin", v.ID)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	// 供应商库 1：指派 vdev（测试责任人）；库 2：不指派（不产生任何待办）
	lib1 := mustLib(t, s, "v-lib1")
	lib2 := mustLib(t, s, "v-lib2")
	if _, err := s.DB.Exec(`UPDATE libraries SET vendor_id=?, test_owner='vdev' WHERE id=?`, v.ID, lib1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE libraries SET vendor_id=? WHERE id=?`, v.ID, lib2); err != nil {
		t.Fatal(err)
	}
	b1 := mustBatch(t, s, lib1, "br_1")
	b2 := mustBatch(t, s, lib2, "br_2")
	mustDemoCase(t, s, b1, "BUG-DEMO-V1")
	mustDemoCase(t, s, b2, "BUG-DEMO-V2")
	compute(t, s)
	if todoCountOf(t, s, "vdev", "T1") != 1 {
		t.Fatal("供应商库待办应派给 vdev")
	}
	for _, u := range []string{"vadm", "devA"} {
		n, err := s.CountOpenTodos(ctx, u)
		if err != nil || n != 0 {
			t.Fatalf("未指派库不应产生任何待办（%s 有 %d 条，err=%v）", u, n, err)
		}
	}
	// 指派责任人后：该库待办派到责任人
	if _, err := s.DB.Exec(`UPDATE libraries SET test_owner='vdev' WHERE id=?`, lib2); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "vdev", "T1") != 2 {
		t.Fatal("指派后两库 T1 都应派给 vdev")
	}
}

// TestTodoOtherTypes D4 修复组 / T1 用例 / R1 PR / R3 新库 + count/list/summary 查询。
func TestTodoOtherTypes(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	mustTodoUser(t, s, "testA", "ours", "test", "")
	mustTodoUser(t, s, "revA", "ours", "dev", "")
	mustTodoUser(t, s, "adm", "ours", "admin", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA', test_owner='testA', reviewer='revA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// D4：PR 组待确认
	if _, err := s.CreatePRGroup(ctx, libID, "修复组X", "https://gitcode.com/acme/aaa/pulls/9", 9, "master", 0); err != nil {
		t.Fatal(err)
	}
	// T1：demo 用例待执行
	mustDemoCase(t, s, batchID, "BUG-DEMO-T1")
	// R1：PR 评审中
	url := "https://gitcode.test/example-scan/demo-lib/pulls/9"
	if _, err := s.CreatePR(ctx, store.PRInput{LibraryID: &libID, PRURL: &url}, "devA"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	for _, tc := range []struct {
		user, typ string
		want      int
	}{
		{"devA", "D4", 1}, {"testA", "T1", 1}, {"revA", "R1", 1},
	} {
		if got := todoCountOf(t, s, tc.user, tc.typ); got != tc.want {
			t.Fatalf("%s 的 %s 应为 %d，实际 %d", tc.user, tc.typ, tc.want, got)
		}
	}
	// count / list / summary
	n, err := s.CountOpenTodos(ctx, "testA")
	if err != nil || n != 1 {
		t.Fatalf("testA open 应为 1，实际 %d err=%v", n, err)
	}
	items, total, err := s.ListTodos(ctx, store.TodoFilter{Username: "devA"})
	if err != nil || total != 1 || len(items) != 1 || items[0].Type != "D4" {
		t.Fatalf("devA 列表应为 D4 一条: %+v total=%d err=%v", items, total, err)
	}
	sm, err := s.TodoSummary(ctx, "devA", 0)
	if err != nil || sm.OpenTotal != 1 || sm.ByType["D4"] != 1 {
		t.Fatalf("summary 异常: %+v err=%v", sm, err)
	}
	// R1 链接必须带筛选：本库 + 评审人=我 + 评审中（与「待我评审」同口径）
	var r1link string
	if err := s.DB.QueryRow(`SELECT link FROM todo_items WHERE type='R1' AND username='revA'`).Scan(&r1link); err != nil {
		t.Fatal(err)
	}
	want := "#/prs?lib=" + libID + "&st=评审中&rev=me"
	if r1link != want {
		t.Fatalf("R1 链接应为 %s，实际 %s", want, r1link)
	}
}

// TestRefreshUserTodosScoped 读时实时重算：只 diff 本人的行，他人的陈旧待办不受影响；
// 处理完无需等定时轮，刷新即消。
func TestRefreshUserTodosScoped(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	mustTodoUser(t, s, "testA", "ours", "test", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA', test_owner='testA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fid := mustFinding(t, s, batchID, "C03-RT")
	if _, err := s.DevConfirm(ctx, fid, "是问题", "崩溃", "L1", "", "", "", "", "", "", "", "devA"); err != nil {
		t.Fatal(err)
	}
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-RT")
	compute(t, s)
	if todoCountOf(t, s, "devA", "D2") != 1 || todoCountOf(t, s, "testA", "T1") != 1 {
		t.Fatal("初始应有 D2/T1 各一")
	}
	// devA 登记轮次（D2 该消）；testA 的用例被软删（T1 该消）
	if _, err := s.CreateRound(ctx, "whitebox_finding", fid, store.RoundInput{FixType: "lib"}, "devA"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE whitebox_demos SET deleted_at=strftime('%s','now') WHERE id=?`, caseID); err != nil {
		t.Fatal(err)
	}
	// 只实时刷新 devA：D2 立即消除，testA 的 T1 不动
	if err := s.RefreshUserTodos(ctx, "devA"); err != nil {
		t.Fatal(err)
	}
	if todoCountOf(t, s, "devA", "D2") != 0 {
		t.Fatal("实时刷新后 D2 应立即消除")
	}
	if todoCountOf(t, s, "testA", "T1") != 1 {
		t.Fatal("他人的 T1 不应被 devA 的刷新波及")
	}
	// 再刷新 testA：T1 消除
	if err := s.RefreshUserTodos(ctx, "testA"); err != nil {
		t.Fatal(err)
	}
	if todoCountOf(t, s, "testA", "T1") != 0 {
		t.Fatal("实时刷新后 T1 应立即消除")
	}
}

// TestRefreshUserTodosShortCache 连续读命中短缓存，显式失效后立即重算。
func TestRefreshUserTodosShortCache(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fid := mustFinding(t, s, batchID, "C03-CACHE")
	if _, err := s.DevConfirm(ctx, fid, "是问题", "崩溃", "L1", "", "", "", "", "", "", "", "devA"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshUserTodos(ctx, "devA"); err != nil {
		t.Fatal(err)
	}
	if todoCountOf(t, s, "devA", "D2") != 1 {
		t.Fatal("首轮应生成 D2")
	}
	// 把最近仍存时间改成哨兵：若第二轮仍执行 diff，它会被刷新；命中缓存则保持不动。
	if _, err := s.DB.Exec(`UPDATE todo_items SET last_seen_at=1 WHERE username='devA' AND type='D2' AND status='open'`); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshUserTodos(ctx, "devA"); err != nil {
		t.Fatal(err)
	}
	var seen int64
	if err := s.DB.QueryRow(`SELECT last_seen_at FROM todo_items WHERE username='devA' AND type='D2' AND status='open'`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("短缓存内不应重复 diff，last_seen_at=%d", seen)
	}
	s.InvalidateTodoCache()
	if err := s.RefreshUserTodos(ctx, "devA"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT last_seen_at FROM todo_items WHERE username='devA' AND type='D2' AND status='open'`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if seen <= 1 {
		t.Fatal("失效后应立即重算并刷新 last_seen_at")
	}
	// 实际重算但 last_seen 很新时，不应重复写库；哨兵设为未来值，旧实现会把它改回当前时间。
	if _, err := s.DB.Exec(`UPDATE todo_items SET last_seen_at=4000000000 WHERE username='devA' AND type='D2' AND status='open'`); err != nil {
		t.Fatal(err)
	}
	s.InvalidateTodoCache()
	if err := s.RefreshUserTodos(ctx, "devA"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT last_seen_at FROM todo_items WHERE username='devA' AND type='D2' AND status='open'`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if seen != 4000000000 {
		t.Fatalf("候选未变化且 last_seen 很新时不应重复写入，实际 %d", seen)
	}
}

// TestRefreshUserTodosPerUserCache 个人 5 秒短缓存削峰有效（缓存内本人重复读不立刻反映直插库变更，
// 经 InvalidateTodoCache 后本人重算立即看到最新数据）。
func TestRefreshUserTodosPerUserCache(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "testA", "ours", "test", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET test_owner='testA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mustDemoCase(t, s, batchID, "BUG-DEMO-SHARED-1")
	if err := s.RefreshUserTodos(ctx, "testA"); err != nil {
		t.Fatal(err)
	}
	if got := todoCountOf(t, s, "testA", "T1"); got != 1 {
		t.Fatalf("首轮 T1 应为 1，实际 %d", got)
	}
	// testA 本人 5 秒内重复读：命中个人缓存，直接插库的新用例不立即反映。
	if _, err := s.DB.Exec(`INSERT INTO whitebox_demos(id,batch_id,case_key,title) VALUES('shared-2',?,'BUG-DEMO-SHARED-2','第二条')`, batchID); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshUserTodos(ctx, "testA"); err != nil {
		t.Fatal(err)
	}
	if got := todoCountOf(t, s, "testA", "T1"); got != 1 {
		t.Fatalf("testA 个人 5s 短缓存内应复用本人首轮结果，T1 期望 1，实际 %d", got)
	}
	// 失效后重算立即看到 2。
	s.InvalidateTodoCache()
	if err := s.RefreshUserTodos(ctx, "testA"); err != nil {
		t.Fatal(err)
	}
	if got := todoCountOf(t, s, "testA", "T1"); got != 2 {
		t.Fatalf("失效后 testA 应重新生成候选 T1=2，实际 %d", got)
	}
}

// TestTodoRevokeReopen 撤销执行回归（二次评审 R1）：执行→D3 出现/T1 消除；撤销为「待测试」→ D3 消除、T1 重开。
func TestTodoRevokeReopen(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	mustTodoUser(t, s, "testA", "ours", "test", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA', test_owner='testA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	caseID := mustDemoCase(t, s, batchID, "BUG-DEMO-RV")
	// 初始：T1 待执行
	compute(t, s)
	if todoCountOf(t, s, "testA", "T1") != 1 {
		t.Fatal("初始应有 T1")
	}
	// 执行不通过 → T1 消、D3 现
	if _, err := s.CaseConfirm(ctx, "demo", caseID, "test", "不通过", "现象", "", "", "", "", "", "", "", "", "", "testA"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "testA", "T1") != 0 || todoCountOf(t, s, "devA", "D3") != 1 {
		t.Fatalf("执行后应 T1=0 D3=1，实际 %d/%d", todoCountOf(t, s, "testA", "T1"), todoCountOf(t, s, "devA", "D3"))
	}
	// 撤销执行为「待测试」→ D3 消、T1 重开
	if _, err := s.CaseConfirm(ctx, "demo", caseID, "test", "待测试", "", "", "", "", "", "", "", "", "", "", "testA"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "devA", "D3") != 0 {
		t.Fatal("撤销后 D3 应消除（待测试不算已执行）")
	}
	if todoCountOf(t, s, "testA", "T1") != 1 {
		t.Fatal("撤销后 T1 应重开")
	}
}

// TestTodoOwnerNameAlias 责任人姓名/空格匹配（二次评审 R3）：dev_owner 填姓名或带空格 username，
// 与 DualOwnerLibraryIDs 同口径归一到规范 username。
func TestTodoOwnerNameAlias(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	mustTodoUser(t, s, "testA", "ours", "test", "")
	// 姓名：dev_owner 填带空格的 username；test_owner 填姓名（来自已通过申请的 name）
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner=' devA ', test_owner='devA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	mustFinding(t, s, batchID, "C03-NM")
	mustDemoCase(t, s, batchID, "BUG-DEMO-NM")
	compute(t, s)
	if todoCountOf(t, s, "devA", "T1") != 1 {
		t.Fatal("带空格/姓名别名的责任人也应命中（T1 派给 devA）")
	}
	// 无法匹配的姓名（查无此人）→ 不产生待办
	if _, err := s.DB.Exec(`UPDATE libraries SET test_owner='不存在的人' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "devA", "T1") != 0 {
		t.Fatal("查无此人的责任人不应产生待办")
	}
}

// TestTodoD6AndR2 原库回退 D6 与账号申请 R2 规则（此前无覆盖）。
func TestTodoD6AndR2(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	mustTodoUser(t, s, "adm", "ours", "admin", "")
	v, err := s.CreateVendor(context.Background(), "公司B", "admin")
	if err != nil {
		t.Fatal(err)
	}
	mustTodoUser(t, s, "vadmB", "vendor", "vendor_admin", v.ID)
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// D6：有效问题 + 组关联 + PR 已合入但原库测试不通过 → 回退待办
	fid := mustFinding(t, s, batchID, "C03-D6")
	if _, err := s.DevConfirm(ctx, fid, "是问题", "崩溃", "L1", "", "", "", "", "", "", "", "devA"); err != nil {
		t.Fatal(err)
	}
	gid, err := s.CreatePRGroup(ctx, libID, "回退组", "https://gitcode.com/acme/aaa/pulls/66", 66, "master", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddGroupLink(ctx, gid, "whitebox_finding", fid); err != nil {
		t.Fatal(err)
	}
	prURL := "https://gitcode.test/example-scan/demo-lib/pulls/66"
	pr, err := s.CreatePR(ctx, store.PRInput{LibraryID: &libID, FixGroupID: &gid, PRURL: &prURL, Status: strPtr("已合入")}, "devA")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdatePR(ctx, pr.ID, store.PRInput{UpstreamTestResult: strPtr("不通过")}, "adm"); err != nil {
		t.Fatal(err)
	}
	// R2：平台方申请 → admin；供应商申请 → 本方管理员
	if _, err := s.DB.Exec(`INSERT INTO account_requests(id,username,org,role,password_hash,query_code,status)
		VALUES('ar-ours','申请者甲','ours','dev','x','q1','pending')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO account_requests(id,username,org,vendor_id,role,password_hash,query_code,status)
		VALUES('ar-vendor','申请者乙','vendor',?,'test','x','q2','pending')`, v.ID); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "devA", "D6") != 1 {
		t.Fatal("原库不通过应产生 D6")
	}
	if todoCountOf(t, s, "adm", "R2") != 1 {
		t.Fatal("平台方申请应派给 admin")
	}
	if todoCountOf(t, s, "vadmB", "R2") != 1 {
		t.Fatal("供应商申请应派给本方管理员")
	}
	// 原库测试改通过 → D6 消除；审批完成 → R2 消除
	if _, err := s.UpdatePR(ctx, pr.ID, store.PRInput{UpstreamTestResult: strPtr("通过")}, "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE account_requests SET status='approved' WHERE id IN ('ar-ours','ar-vendor')`); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	if todoCountOf(t, s, "devA", "D6") != 0 || todoCountOf(t, s, "adm", "R2") != 0 || todoCountOf(t, s, "vadmB", "R2") != 0 {
		t.Fatal("状态恢复后 D6/R2 应全部消除")
	}
}

// TestTodoListFilters 列表筛选/分页/已消除排序分支覆盖。
func TestTodoListFilters(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	f1 := mustFinding(t, s, batchID, "C03-F1")
	f2 := mustFinding(t, s, batchID, "C03-F2")
	for _, f := range []string{f1, f2} {
		if _, err := s.DevConfirm(ctx, f, "是问题", "崩溃", "L1", "", "", "", "", "", "", "", "devA"); err != nil {
			t.Fatal(err)
		}
	}
	compute(t, s) // 两条 D2
	// 类型过滤 + 分页（page_size=1 取第二页）
	items, total, err := s.ListTodos(ctx, store.TodoFilter{Username: "devA", Type: "D2", Page: 2, PageSize: 1})
	if err != nil || total != 2 || len(items) != 1 {
		t.Fatalf("类型过滤+分页异常: total=%d items=%d err=%v", total, len(items), err)
	}
	// 库过滤：命中/不命中
	if _, total, err = s.ListTodos(ctx, store.TodoFilter{Username: "devA", LibraryID: libID}); err != nil || total != 2 {
		t.Fatalf("库过滤应命中 2 条: total=%d err=%v", total, err)
	}
	if _, total, err = s.ListTodos(ctx, store.TodoFilter{Username: "devA", LibraryID: "别的库"}); err != nil || total != 0 {
		t.Fatalf("他库应为 0: total=%d err=%v", total, err)
	}
	// 时间窗过滤（from 在未来 → 0）
	if _, total, err = s.ListTodos(ctx, store.TodoFilter{Username: "devA", From: 4102444800}); err != nil || total != 0 {
		t.Fatalf("未来 from 应为 0: total=%d err=%v", total, err)
	}
	// 处理一条 → resolved 列表出现且按 resolved_at 倒序
	if _, err := s.CreateRound(ctx, "whitebox_finding", f1, store.RoundInput{FixType: "lib"}, "devA"); err != nil {
		t.Fatal(err)
	}
	compute(t, s)
	done, total, err := s.ListTodos(ctx, store.TodoFilter{Username: "devA", Status: "resolved"})
	if err != nil || total != 1 || len(done) != 1 || done[0].ResolveKind != "auto" {
		t.Fatalf("resolved 列表异常: %+v total=%d err=%v", done, total, err)
	}
}

// TestRefreshUserTodosUnchangedSkipsWriteWithinHour 候选未变化且 last_seen 一小时以内时，
// 即使显式失效触发重算也不应再写库，降低读路径写放大；超过阈值才刷新。
func TestRefreshUserTodosUnchangedSkipsWriteWithinHour(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devA", "ours", "dev", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devA' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fid := mustFinding(t, s, batchID, "C03-HOUR")
	if _, err := s.DevConfirm(ctx, fid, "是问题", "崩溃", "L1", "", "", "", "", "", "", "", "devA"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshUserTodos(ctx, "devA"); err != nil {
		t.Fatal(err)
	}
	sentinel := time.Now().Unix() - 100
	if _, err := s.DB.Exec(`UPDATE todo_items SET last_seen_at=? WHERE username='devA' AND type='D2' AND status='open'`, sentinel); err != nil {
		t.Fatal(err)
	}
	s.InvalidateTodoCache()
	if err := s.RefreshUserTodos(ctx, "devA"); err != nil {
		t.Fatal(err)
	}
	var seen int64
	if err := s.DB.QueryRow(`SELECT last_seen_at FROM todo_items WHERE username='devA' AND type='D2' AND status='open'`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if seen != sentinel {
		t.Fatalf("一小时内的未变化候选不应重写 last_seen_at: got %d want %d", seen, sentinel)
	}
}

// TestRefreshUserTodosRefreshesLastSeenAfterHour last_seen_at 超过 1 小时后仍应正常刷新，
// 防止「每小时降频」被误实现为「永不刷新」。
func TestRefreshUserTodosRefreshesLastSeenAfterHour(t *testing.T) {
	s := newTestStore(t)
	libID, batchID := libAndBatch(t, s)
	mustTodoUser(t, s, "devB", "ours", "dev", "")
	if _, err := s.DB.Exec(`UPDATE libraries SET dev_owner='devB' WHERE id=?`, libID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fid := mustFinding(t, s, batchID, "C03-HOUR-OLD")
	if _, err := s.DevConfirm(ctx, fid, "是问题", "崩溃", "L1", "", "", "", "", "", "", "", "devB"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshUserTodos(ctx, "devB"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Unix() - 3700
	if _, err := s.DB.Exec(`UPDATE todo_items SET last_seen_at=? WHERE username='devB' AND type='D2' AND status='open'`, old); err != nil {
		t.Fatal(err)
	}
	s.InvalidateTodoCache()
	if err := s.RefreshUserTodos(ctx, "devB"); err != nil {
		t.Fatal(err)
	}
	var seen int64
	if err := s.DB.QueryRow(`SELECT last_seen_at FROM todo_items WHERE username='devB' AND type='D2' AND status='open'`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if seen <= old {
		t.Fatalf("超过一小时后 last_seen_at 应刷新: got %d <= old %d", seen, old)
	}
}
