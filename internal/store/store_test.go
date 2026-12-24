// store 层关键路径测试的共享基建：内存库 + 库/批次脚手架。
// modernc SQLite ":memory:" 实测可用（顺序执行的测试复用池化连接，schema/迁移在 Open 内一次跑完）。
package store_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

// newTestStore 起一个全新临时文件库（schema + 全量迁移，WAL 多连接安全）并包好 Store。
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return store.New(d)
}

// mustLib 造一个库。
func mustLib(t *testing.T, s *store.Store, name string) string {
	t.Helper()
	ctx := context.Background()
	n := name
	priv := "https://gitcode.test/example-scan/" + name + ".git"
	up := "https://gitcode.test/EXAMPLE-RN/" + name + ".git"
	lib, err := s.CreateLibrary(ctx, store.LibraryInput{
		Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up,
	}, "tester")
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	return lib.ID
}

// mustBatch 造一个批次。
func mustBatch(t *testing.T, s *store.Store, libID, branch string) string {
	t.Helper()
	b, err := s.CreateBatch(context.Background(), libID, store.BatchInput{BranchName: &branch}, "tester")
	if err != nil {
		t.Fatalf("建批次失败: %v", err)
	}
	return b.ID
}

// libAndBatch 一步到位：库 + 批次。
func libAndBatch(t *testing.T, s *store.Store) (libID, batchID string) {
	t.Helper()
	libID = mustLib(t, s, "demo-lib")
	batchID = mustBatch(t, s, libID, "br_rnoh0.72_0824")
	return libID, batchID
}

// countAlive 表内存活行数（每测试独立库，全表计数即可）。
func countAlive(t *testing.T, s *store.Store, table string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE deleted_at IS NULL`).Scan(&n); err != nil {
		t.Fatalf("计数 %s 失败: %v", table, err)
	}
	return n
}

// countRows 表内总行数（无 deleted_at 的关联表用）。
func countRows(t *testing.T, s *store.Store, table string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("计数 %s 失败: %v", table, err)
	}
	return n
}

// AutoRegisterLibrary 墓碑守卫：admin 删库（软删）后自动发现不得复活该库；
// 未删过的库正常注册，同仓不同包名的子库互不影响（墓碑键对齐 uq_libraries_repo_pkg）。
func TestAutoRegisterLibraryTombstone(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	priv := "https://gitcode.test/example-scan/tomb-lib.git"
	up := "https://gitcode.test/EXAMPLE-RN/tomb-lib.git"

	// 未删库：正常注册
	id, created, err := s.AutoRegisterLibrary(ctx, "tomb-lib", priv, up, "rn", "", "")
	if err != nil || !created {
		t.Fatalf("首次注册失败: created=%v err=%v", created, err)
	}
	// 重复注册：幂等跳过
	if _, created, err = s.AutoRegisterLibrary(ctx, "tomb-lib", priv, up, "rn", "", ""); err != nil || created {
		t.Fatalf("重复注册应跳过: created=%v err=%v", created, err)
	}
	// admin 删库后：自动发现不得复活
	if ok, err := s.DeleteLibrary(ctx, id); err != nil || !ok {
		t.Fatalf("删库失败: ok=%v err=%v", ok, err)
	}
	if _, created, err = s.AutoRegisterLibrary(ctx, "tomb-lib", priv, up, "rn", "", ""); err != nil || created {
		t.Fatalf("删库后自动发现不应复活: created=%v err=%v", created, err)
	}
	if n := countAlive(t, s, "libraries"); n != 0 {
		t.Fatalf("删库后不应有存活库: 存活=%d, want 0", n)
	}
	// 同仓不同包名的子库不受墓碑影响（墓碑键含 pkg）
	if _, created, err = s.AutoRegisterLibrary(ctx, "tomb-lib-pkg", priv, up, "sdk", "", "pkgA"); err != nil || !created {
		t.Fatalf("同仓异包子库应正常注册: created=%v err=%v", created, err)
	}

	// 审计按月归档出库：热保留 30 天、跨月文件隔离、合并查询与单表口径一致、幂等与断点续跑不丢不重
	t.Run("审计按月归档生命周期", func(t *testing.T) {
		as := newTestStore(t)
		ac := context.Background()
		adir := filepath.Join(t.TempDir(), "audit-archive")
		as.SetAuditArchive(adir, 30, true)
		now := time.Now()
		hotFrom := now.Add(-30 * 24 * time.Hour).Unix()
		monthStart := func(off int) int64 {
			tm := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, off, 0)
			return tm.Unix()
		}
		b1 := monthStart(-3) // 月份-3 起点距今 ≥56 天，必定在热窗口外
		b2 := monthStart(-2) // 月份-2 起点距今 ≥28? 月份-2 起点≥56 天（上上月 1 号），同样必定 < hotFrom
		if b2 >= hotFrom {
			b2 = hotFrom - 35*86400 // 兜底防御（正常月份算术恒不触发）
		}
		mName1 := time.Unix(b1, 0).Format("2006-01")
		mName2 := time.Unix(b2, 0).Format("2006-01")
		if mName1 == mName2 {
			t.Fatalf("测试时间构造未跨两个不同月份: %s / %s", mName1, mName2)
		}
		type fRow struct {
			id, user string
			created  int64
		}
		fix := []fRow{
			{"aa-1", "alice", b1 + 10}, {"aa-2", "bob", b1 + 20}, {"aa-3", "alice", b1 + 30},
			{"aa-4", "bob", b2 + 10}, {"aa-5", "alice", b2 + 20},
			{"aa-6", "alice", now.Add(-1 * time.Hour).Unix()}, {"aa-7", "bob", now.Add(-2 * time.Hour).Unix()},
		}
		for _, r := range fix {
			if _, err := as.DB.Exec(`INSERT INTO audit_log(id,username,action,entity_type,entity_id,detail,created_at) VALUES(?,?,'dev_confirm','fix','fid1','{}',?)`, r.id, r.user, r.created); err != nil {
				t.Fatal(err)
			}
		}
		// 默认查询只查热窗口（2 条热行）
		defRows, err := as.AuditLog(ac, 500, "created_at", true, store.AuditFilter{})
		if err != nil || len(defRows) != 2 {
			t.Fatalf("默认审计查询应只回近 30 天 2 条热数据: n=%d err=%v", len(defRows), err)
		}

		sum, err := as.RunAuditArchive(ac, now)
		if err != nil || sum.ArchivedRows != 5 {
			t.Fatalf("首轮归档应移出 5 条超期审计: moved=%d err=%v", sum.ArchivedRows, err)
		}
		var mainLeft int
		as.DB.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&mainLeft)
		if mainLeft != 2 {
			t.Fatalf("归档后热库应只剩 2 条，实际 %d", mainLeft)
		}
		archList, err := as.ListAuditArchives(ac)
		if err != nil || len(archList) != 2 {
			t.Fatalf("应生成 2 个月归档文件: n=%d err=%v", len(archList), err)
		}
		rowsOfMonth := func(month string) int {
			for _, a := range archList {
				if a.Month == month {
					return a.Rows
				}
			}
			return -1
		}
		if rowsOfMonth(mName1) != 3 || rowsOfMonth(mName2) != 2 {
			t.Fatalf("两个月归档行数应为 3/2，实际 %d/%d", rowsOfMonth(mName1), rowsOfMonth(mName2))
		}

		// 跨「归档 + 热库」合并查询 vs Go 侧全量口径排序（oracle 直接由原始 fixture 计算，独立于被测 SQL）
		expectIDs := func(from, to int64, user string, col string, desc bool) []string {
			sub := []fRow{}
			for _, r := range fix {
				if from > 0 && r.created < from {
					continue
				}
				if to > 0 && r.created > to {
					continue
				}
				if user != "" && r.user != user {
					continue
				}
				sub = append(sub, r)
			}
			sort.Slice(sub, func(i, j int) bool {
				var c int
				if col == "username" {
					if sub[i].user < sub[j].user {
						c = -1
					} else if sub[i].user > sub[j].user {
						c = 1
					}
				} else {
					c = int(sub[i].created - sub[j].created)
				}
				if c == 0 {
					return sub[i].id > sub[j].id
				}
				if desc {
					return c > 0
				}
				return c < 0
			})
			out := make([]string, 0, len(sub))
			for _, r := range sub {
				out = append(out, r.id)
			}
			return out
		}
		idsOf := func(rows []store.AuditRow, err error) []string {
			if err != nil {
				t.Fatalf("AuditLog 查询失败: %v", err)
			}
			out := make([]string, 0, len(rows))
			for _, r := range rows {
				out = append(out, r.ID)
			}
			return out
		}
		for _, tc := range []struct {
			f    store.AuditFilter
			col  string
			desc bool
		}{
			{store.AuditFilter{From: b1 - 100, To: now.Unix() + 100}, "created_at", true},
			{store.AuditFilter{From: b1 - 100, To: now.Unix() + 100, Username: "alice"}, "created_at", true},
			{store.AuditFilter{From: b1 - 100, To: now.Unix() + 100}, "username", false},
			{store.AuditFilter{From: b1 - 100, To: hotFrom - 1}, "created_at", true}, // 纯历史区间只查归档与残留
		} {
			got := idsOf(as.AuditLog(ac, 500, tc.col, tc.desc, tc.f))
			want := expectIDs(tc.f.From, tc.f.To, tc.f.Username, tc.col, tc.desc)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("归档合并查询不符 (%+v):\ngot=%v\nwant=%v", tc.f, got, want)
			}
		}

		// 幂等重跑：无新增超期数据时主库与归档行数不变
		sum2, err := as.RunAuditArchive(ac, now)
		if err != nil || sum2.ArchivedRows != 0 {
			t.Fatalf("重复归档应 0 迁移: moved=%d err=%v", sum2.ArchivedRows, err)
		}
		// 模拟「上次归档已提交但主库删到一半崩溃」：归档库已有 aa-8 副本，主库同时留着 aa-8 → 重跑后归档不重复、主库删净
		extra := fRow{"aa-8", "bob", b1 + 40}
		if _, err := as.DB.Exec(`INSERT INTO audit_log(id,username,action,entity_type,entity_id,detail,created_at) VALUES(?,?,'dev_confirm','fix','fid1','{}',?)`, extra.id, extra.user, extra.created); err != nil {
			t.Fatal(err)
		}
		fix = append(fix, extra)
		apath := filepath.Join(adir, "audit-"+mName1+".db")
		adb, err := sql.Open("sqlite", "file:"+apath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := adb.Exec(`INSERT INTO audit_log(id,username,action,entity_type,entity_id,detail,created_at) VALUES(?,?,'dev_confirm','fix','fid1','{}',?)`, extra.id, extra.user, extra.created); err != nil {
			adb.Close()
			t.Fatal(err)
		}
		adb.Close()
		if _, err := as.RunAuditArchive(ac, now); err != nil {
			t.Fatal(err)
		}
		archList2, _ := as.ListAuditArchives(ac)
		m1Rows := 0
		for _, a := range archList2 {
			if a.Month == mName1 {
				m1Rows = a.Rows
			}
		}
		if m1Rows != 4 { // 原 3 条 + aa-8，不重复
			t.Fatalf("断点重跑后月份归档行数应为 4（不重复），实际 %d", m1Rows)
		}
		gotAll := idsOf(as.AuditLog(ac, 500, "created_at", true, store.AuditFilter{From: b1 - 100}))
		wantAll := expectIDs(b1-100, 0, "", "created_at", true)
		if !reflect.DeepEqual(gotAll, wantAll) || len(gotAll) != 8 {
			t.Fatalf("断点恢复后合并查询应得全部 8 条唯一审计: got=%v want=%v", gotAll, wantAll)
		}

		// 审查 M2 回归：热保留参数从 30 调大为 90 后（新 hotFrom 早于归档 cut），旧归档区间不得出现查询盲区
		as.SetAuditArchive(adir, 90, false)
		hotNew := time.Now().Add(-90 * 24 * time.Hour).Unix()
		// 取落在 [hotNew, hotFrom30) 内的归档行（b1 区间在约 2~3 个月前，可能部分在此窗口，直接比较整个跨区间结果）
		driftRows, err := as.AuditLog(ac, 500, "created_at", true, store.AuditFilter{From: hotNew, To: now.Add(-31 * 24 * time.Hour).Unix()})
		wantDrift := expectIDs(hotNew, now.Add(-31*24*time.Hour).Unix(), "", "created_at", true)
		gotDrift := idsOf(driftRows, err)
		if !reflect.DeepEqual(gotDrift, wantDrift) {
			t.Fatalf("热窗口调大后旧归档区间出现盲区: got=%v want=%v", gotDrift, wantDrift)
		}
		as.SetAuditArchive(adir, 30, false)

		// 审查 M1 回归：与查询范围相交的目标归档文件损坏时，查询必须报错而非静默漏月返回 200
		archFile := filepath.Join(adir, "audit-"+mName1+".db")
		origBytes, err := os.ReadFile(archFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archFile, []byte("corrupted-not-sqlite"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, qerr := as.AuditLog(ac, 500, "created_at", true, store.AuditFilter{From: b1 - 10, To: now.Unix()})
		if err := os.WriteFile(archFile, origBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if qerr == nil {
			t.Fatal("目标归档文件损坏时查询必须返回错误，不得静默漏月")
		}
	})
}

// Stats 待测试口径：撤销确认（CaseConfirm result='待测试' 写字面量）后该行仍应计入待测试，
// 不得因 `COALESCE(test_result,”)=”` 只认 NULL 而被算成「已测」。
func TestStatsPendingAfterRevoke(t *testing.T) {
	s := newTestStore(t)
	_, batchID := libAndBatch(t, s)
	ctx := context.Background()
	if _, err := s.UpsertDemos(ctx, batchID, []store.DemoIngest{{CaseKey: "BUG-DEMO-0001", Title: "demo"}}); err != nil {
		t.Fatal(err)
	}
	pending := func() int {
		st, err := s.Stats(ctx, store.LibScope{})
		if err != nil {
			t.Fatalf("Stats 失败: %v", err)
		}
		if st.DemosTotal != 1 {
			t.Fatalf("DemosTotal=%d, want 1", st.DemosTotal)
		}
		return st.DemosPending
	}
	if n := pending(); n != 1 {
		t.Fatalf("新用例应待测试: pending=%d, want 1", n)
	}
	cs, err := s.ListCases(ctx, batchID, "demo")
	if err != nil || len(cs) != 1 {
		t.Fatalf("列用例失败: %v len=%d", err, len(cs))
	}
	// 测试判「通过」→ 不再待测试
	if ok, err := s.CaseConfirm(ctx, "demo", cs[0].ID, "test", "通过", "", "", "", "", "", "", "", "", "", "", "test1"); err != nil || !ok {
		t.Fatalf("确认失败: ok=%v err=%v", ok, err)
	}
	if n := pending(); n != 0 {
		t.Fatalf("通过后不应待测试: pending=%d, want 0", n)
	}
	// 撤销（写回字面量 '待测试'）→ 应重新计入待测试
	if ok, err := s.CaseConfirm(ctx, "demo", cs[0].ID, "test", "待测试", "", "", "", "", "", "", "", "", "", "", "test1"); err != nil || !ok {
		t.Fatalf("撤销失败: ok=%v err=%v", ok, err)
	}
	if n := pending(); n != 1 {
		t.Fatalf("撤销后应回到待测试: pending=%d, want 1", n)
	}
}
