// 单用户 SQL 收窄候选与全量候选生成的等价性证明测试，以及链加载最新 PR 选取测试。
package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"scanfix/internal/db"
)

type todoRowSig struct {
	Dedup, Type, Title, Link, ObjType, ObjID string
}

func snapshotOpenTodos(t *testing.T, s *Store) map[string][]todoRowSig {
	t.Helper()
	rows, err := s.DB.Query(`SELECT username, dedup_key, type, COALESCE(title,''), COALESCE(link,''), object_type, object_id
		FROM todo_items WHERE status='open' ORDER BY username, dedup_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]todoRowSig{}
	for rows.Next() {
		var u string
		var r todoRowSig
		if err := rows.Scan(&u, &r.Dedup, &r.Type, &r.Title, &r.Link, &r.ObjType, &r.ObjID); err != nil {
			t.Fatal(err)
		}
		out[u] = append(out[u], r)
	}
	return out
}

func TestPerUserTodoCandidatesEquivalentToGlobal(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "eq.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := New(d)
	ctx := context.Background()

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.Exec(q, args...); err != nil {
			t.Fatalf("SQL 失败: %v\n%s", err, q)
		}
	}
	for _, u := range []struct{ name, role string }{
		{"dev1", "dev"}, {"dev2", "dev"}, {"test1", "test"}, {"test2", "test"},
		{"rev1", "test"}, {"adm1", "admin"}, {"adm2", "admin"},
	} {
		if _, err := s.CreateUser(ctx, DBUser{Username: u.name, PasswordHash: "x", Org: "ours", Role: u.role}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	libs := []struct{ id, name, dev, test, rev string }{
		{"L1", "lib1", "dev1", "test1", "rev1"},
		{"L2", "lib2", "dev2", "test2", ""}, // reviewer 空 → R1 归 admins
		{"L3", "lib3", "", "", "rev1"},      // dev/test 责任人空 → 不产生普通待办，但 reviewer 有 R1
	}
	for _, l := range libs {
		exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,dev_owner,test_owner,reviewer) VALUES(?,?,?,?,?,?,?)`,
			l.id, l.name, "https://x/"+l.name, "https://y/"+l.name, l.dev, l.test, l.rev)
	}
	for _, b := range []struct{ id, lid string }{{"B1", "L1"}, {"B2", "L2"}, {"B3", "L3"}} {
		exec(`INSERT INTO scan_batches(id,library_id,branch_name) VALUES(?,?,?)`, b.id, b.lid, "br-"+b.id)
	}
	// T1/D3 用例
	exec(`INSERT INTO whitebox_demos(id,batch_id,case_key,title,test_result) VALUES('D1','B1','DEMO-1','demo1',NULL)`)
	exec(`INSERT INTO blackbox_cases(id,batch_id,case_key,title,test_result,dev_confirm_type) VALUES('BB1','B1','BB-1','bb1','通过',NULL)`)
	exec(`INSERT INTO blackbox_cases(id,batch_id,case_key,title,test_result) VALUES('BB2','B2','BB-2','bb2','待测试')`)
	exec(`INSERT INTO graybox_cases(id,batch_id,case_key,title,test_result) VALUES('GB1','B3','GB-1','gb1',NULL)`)

	// T2 轮次：一个旧轮次待复核但最新轮次已通过（不应产生 T2）；一个最新轮次待复核（应产生）；一个问题轮次待复核
	exec(`INSERT INTO whitebox_findings(id,batch_id,finding_key,title,dev_verdict) VALUES('FT2','B1','F-T2','ft2','待确认')`)
	exec(`INSERT INTO blackbox_cases(id,batch_id,case_key,title,test_result,dev_confirm_type) VALUES('T2C1','B1','T2-1','t2c1','通过','库问题')`)
	exec(`INSERT INTO blackbox_cases(id,batch_id,case_key,title,test_result,dev_confirm_type) VALUES('T2C2','B2','T2-2','t2c2','通过','库问题')`)
	exec(`INSERT INTO fix_rounds(id,owner_type,owner_id,round_no,status) VALUES('R1','blackbox_case','T2C1',1,'待测试复核'),('R2','blackbox_case','T2C1',2,'修复成功')`)
	exec(`INSERT INTO fix_rounds(id,owner_type,owner_id,round_no,status) VALUES('R3','blackbox_case','T2C2',1,'修复成功'),('R4','blackbox_case','T2C2',2,'待测试复核')`)
	exec(`INSERT INTO fix_rounds(id,owner_type,owner_id,round_no,status) VALUES('R5','whitebox_finding','FT2',1,'待测试复核')`)

	// D4 修复组（普通组带 commit + PR 组）
	exec(`INSERT INTO fix_groups(id,library_id,title,status,source) VALUES('G1','L1','g1','待确认','commit')`)
	exec(`INSERT INTO fix_commits(id,fix_group_id,batch_id,sha) VALUES('C1','G1','B1','sha1')`)
	exec(`INSERT INTO fix_groups(id,library_id,title,status,source) VALUES('G2','L2','g2','待确认','pr')`)

	// R1 PR 待评审
	exec(`INSERT INTO upstream_prs(id,library_id,pr_url,status) VALUES('PR1','L1','https://gitcode.com/a/b/pull/1','评审中')`)
	exec(`INSERT INTO upstream_prs(id,library_id,pr_url,status) VALUES('PR2','L2','https://gitcode.com/a/b/pull/2','评审中')`)

	// D2 待修复（dev_verdict=是问题，无轮次链）
	exec(`INSERT INTO whitebox_findings(id,batch_id,finding_key,title,dev_verdict) VALUES('FD2','B2','F-D2','fd2','是问题')`)

	// R2 本方账号申请
	exec(`INSERT INTO account_requests(id,username,org,role,password_hash,query_code,status) VALUES('AR1','reqU','ours','dev','x','qc1','pending')`)

	// R2 供应商申请（归 vendor_admin）与 R1 孤儿 PR（已删库上的存活 PR，两路径都应排除）
	vend, err := s.CreateVendor(ctx, "测试供应商V", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, DBUser{Username: "vendorAdmin1", PasswordHash: "x", Org: "vendor", Role: "vendor_admin", VendorID: vend.ID}, "admin"); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO account_requests(id,username,org,role,password_hash,query_code,status,vendor_id) VALUES('ARV','reqV','vendor','dev','x','qcv','pending',?)`, vend.ID)
	exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url,deleted_at) VALUES('LDEAD','dead','https://x/d','https://y/d',1)`)
	exec(`INSERT INTO upstream_prs(id,library_id,pr_url,status) VALUES('PRDEAD','LDEAD','https://gitcode.com/a/b/pull/99','评审中')`)

	// 1) 全量路径（onlyUser=""）生成期望集合
	if _, err := s.ComputeTodos(ctx); err != nil {
		t.Fatalf("ComputeTodos 失败: %v", err)
	}
	want := snapshotOpenTodos(t, s)
	if len(want) == 0 {
		t.Fatal("期望待办不应为空，检查测试夹具")
	}

	// 2) 清空物化表与个人缓存，逐用户跑新单用户路径，整表深比较（含未列出的账号也不得多出行）
	if _, err := s.DB.Exec(`DELETE FROM todo_items`); err != nil {
		t.Fatal(err)
	}
	s.InvalidateTodoCache()
	users := []string{"dev1", "dev2", "test1", "test2", "rev1", "adm1", "adm2", "vendorAdmin1"}
	for _, u := range users {
		if err := s.RefreshUserTodos(ctx, u); err != nil {
			t.Fatalf("RefreshUserTodos(%s) 失败: %v", u, err)
		}
	}
	got := snapshotOpenTodos(t, s)
	if !reflect.DeepEqual(want, got) {
		usersSet := map[string]bool{}
		for u := range want {
			usersSet[u] = true
		}
		for u := range got {
			usersSet[u] = true
		}
		for u := range usersSet {
			if !reflect.DeepEqual(want[u], got[u]) {
				t.Errorf("用户 %s 不一致:\n want=%+v\n got =%+v", u, want[u], got[u])
			}
		}
		t.Fatal("存在差异")
	}

	// 3) 反转用户顺序再算一次（验证无跨用户缓存污染、顺序无关）
	if _, err := s.DB.Exec(`DELETE FROM todo_items`); err != nil {
		t.Fatal(err)
	}
	s.InvalidateTodoCache()
	for i := len(users) - 1; i >= 0; i-- {
		if err := s.RefreshUserTodos(ctx, users[i]); err != nil {
			t.Fatal(err)
		}
	}
	gotRev := snapshotOpenTodos(t, s)
	if !reflect.DeepEqual(want, gotRev) {
		t.Fatalf("逆序计算后整表结果不一致:\nwant=%+v\ngot=%+v", want, gotRev)
	}
}

func TestLoadChainsBatchPicksLatestPRAmongLinkedGroups(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "chain.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := New(d)
	exec := func(q string, args ...any) {
		if _, err := d.Exec(q, args...); err != nil {
			t.Fatalf("SQL 失败: %v", err)
		}
	}
	exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url) VALUES('L1','l1','https://x/l1','https://y/l1')`)
	exec(`INSERT INTO scan_batches(id,library_id,branch_name) VALUES('B1','L1','br')`)
	exec(`INSERT INTO whitebox_findings(id,batch_id,finding_key,title) VALUES('F1','B1','K1','t')`)
	for _, g := range []string{"GA", "GB", "GC"} {
		exec(`INSERT INTO fix_groups(id,library_id,title,status,source) VALUES(?,?,?,'待确认','pr')`, g, "L1", g)
	}
	// F1 只关联 GA、GB；GC 未关联但 PR 更新也不能被选中。
	exec(`INSERT INTO fix_links(id,owner_type,owner_id,target_type,target_id,source) VALUES('lk1','group','GA','whitebox_finding','F1','dev'),('lk2','group','GB','whitebox_finding','F1','dev')`)
	exec(`INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,status,created_at,upstream_test_result) VALUES('P1','L1','GA','u1','评审中',100,NULL)`)
	exec(`INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,status,created_at,upstream_test_result) VALUES('P2','L1','GB','u2','评审中',200,NULL)`)
	exec(`INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,status,created_at,upstream_test_result) VALUES('P3','L1','GA','u3','已合入',300,'通过')`)
	exec(`INSERT INTO upstream_prs(id,library_id,fix_group_id,pr_url,status,created_at,upstream_test_result) VALUES('P4','L1','GC','u4','已关闭',999,'不通过')`)

	chains, err := s.loadChainsBatch(context.Background(), []string{"F1"})
	if err != nil {
		t.Fatal(err)
	}
	c := chains["F1"]
	if c == nil || c.LatestPRStatus != "已合入" || c.LatestUpstreamRes != "通过" {
		t.Fatalf("应选中关联组中最新的 P3（GA t=300），实际 %+v", c)
	}
}
