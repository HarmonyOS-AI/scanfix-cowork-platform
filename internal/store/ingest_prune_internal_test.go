package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"scanfix/internal/db"
)

func TestPruneMissingKeysHugeKeySetBeyondVarLimit(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "prune.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := context.Background()
	var one int
	if err := d.QueryRow(`SELECT 1 FROM sqlite_master LIMIT 1`).Scan(&one); err != nil {
		t.Fatal(err)
	}
	// 建最小批次父行（FK 开启）：直接插库+批次
	if _, err := d.Exec(`INSERT INTO libraries(id,name,private_repo_url,upstream_repo_url) VALUES('l1','l1','https://x/a','https://x/b')`); err != nil {
		t.Fatalf("插测试库失败: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO scan_batches(id,library_id,branch_name) VALUES('b1','l1','br1')`); err != nil {
		t.Fatalf("插测试批次失败: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, err := d.Exec(`INSERT INTO graybox_cases(id,batch_id,case_key,title) VALUES(?,?,?,?)`, fmt.Sprintf("g%d", i), "b1", fmt.Sprintf("K%d", i), "t"); err != nil {
			t.Fatal(err)
		}
	}
	// 构造 40000 个 key（其中含 K1），若用 NOT IN (?,...) 会超 32766 变量上限报错。
	keys := make([]string, 40000)
	for i := range keys {
		keys[i] = fmt.Sprintf("MISSING-%d", i)
	}
	keys[10] = "K1"
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := pruneMissingKeys(ctx, tx, "graybox_cases", "case_key", "b1", keys, ""); err != nil {
		t.Fatalf("4 万键集 prune 失败（疑似变量超限）: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var alive int
	if err := d.QueryRow(`SELECT COUNT(*) FROM graybox_cases WHERE batch_id='b1' AND deleted_at IS NULL`).Scan(&alive); err != nil {
		t.Fatal(err)
	}
	if alive != 1 {
		t.Fatalf("期望只剩 K1 存活，实际 %d", alive)
	}
}
