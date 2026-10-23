// 迁移幂等性测试（经 store 测试包以导出 API db.Open 驱动；直接重放见 internal/db/migrations_test.go）。
package store_test

import (
	"path/filepath"
	"testing"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

// TestMigrationReplayViaReopen 同一库文件清台账后重开：全部迁移重放不报错（依赖每条迁移幂等）。
func TestMigrationReplayViaReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay.db")

	d, err := db.Open(path, "")
	if err != nil {
		t.Fatalf("首次 Open 失败: %v", err)
	}
	// 灌一行数据验证重放不毁数据
	s := store.New(d)
	libID := mustLib(t, s, "replay-lib")
	if _, err := d.Exec(`DELETE FROM schema_migrations`); err != nil {
		t.Fatalf("清迁移台账失败: %v", err)
	}
	d.Close()

	d2, err := db.Open(path, "")
	if err != nil {
		t.Fatalf("清台账后重开（全量迁移重放）失败: %v", err)
	}
	defer d2.Close()
	var n int
	if err := d2.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("重放后台账应重新登记: n=%d err=%v", n, err)
	}
	var libAlive int
	if err := d2.QueryRow(`SELECT COUNT(*) FROM libraries WHERE id=? AND deleted_at IS NULL`, libID).Scan(&libAlive); err != nil {
		t.Fatal(err)
	}
	if libAlive != 1 {
		t.Fatalf("迁移重放不应动业务数据: 存活库=%d, want 1", libAlive)
	}
}

// TestOpenTwiceNoPendingMigration 二次打开无待迁移，幂等空跑。
func TestOpenTwiceNoPendingMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "twice.db")
	d, err := db.Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	d2, err := db.Open(path, "")
	if err != nil {
		t.Fatalf("二次 Open 不应报错: %v", err)
	}
	defer d2.Close()
}
