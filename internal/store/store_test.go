// store 层关键路径测试的共享基建：内存库 + 库/批次脚手架。
// modernc SQLite ":memory:" 实测可用（顺序执行的测试复用池化连接，schema/迁移在 Open 内一次跑完）。
package store_test

import (
	"context"
	"testing"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

// newTestStore 起一个全新内存库（schema + 全量迁移）并包好 Store。
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	d, err := db.Open(":memory:", "")
	if err != nil {
		t.Fatalf("打开内存库失败: %v", err)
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
