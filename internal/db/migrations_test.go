// runMigrations 直接重放的幂等性测试（内部包，可触达未导出的 runMigrations）。
package db

import (
	"context"
	"path/filepath"
	"testing"
)

// TestRunMigrationsIdempotent 同一 *sql.DB 上清台账后直接重放 runMigrations：
// 每条迁移必须幂等（ALTER 忽略 duplicate column / CREATE IF NOT EXISTS / 守卫 UPDATE），重放不报错。
func TestRunMigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "replay.db")
	d, err := Open(path, "")
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	defer d.Close()

	var total int
	if err := d.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != len(migrations) {
		t.Fatalf("台账数=%d, 迁移数=%d", total, len(migrations))
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations`); err != nil {
		t.Fatal(err)
	}
	if err := runMigrations(context.Background(), d, ""); err != nil {
		t.Fatalf("迁移重放失败（存在非幂等迁移）: %v", err)
	}
	var again int
	if err := d.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&again); err != nil {
		t.Fatal(err)
	}
	if again != total {
		t.Fatalf("重放后台账数=%d, want %d", again, total)
	}
	// 再重放一次（台账已登记）应为纯空跑
	if err := runMigrations(context.Background(), d, ""); err != nil {
		t.Fatalf("二次空跑不应报错: %v", err)
	}
}
