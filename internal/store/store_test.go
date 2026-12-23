// store 层关键路径测试的共享基建：内存库 + 库/批次脚手架。
// modernc SQLite ":memory:" 实测可用（顺序执行的测试复用池化连接，schema/迁移在 Open 内一次跑完）。
package store_test

import (
	"context"
	"path/filepath"
	"testing"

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
