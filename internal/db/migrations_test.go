// runMigrations 直接重放的幂等性测试（内部包，可触达未导出的 runMigrations）。
package db

import (
	"context"
	"path/filepath"
	"testing"
)

// TestRunMigrationsIdempotent 同一 *sql.DB 上清台账后直接重放 runMigrations：
// 每条迁移必须幂等（ALTER 忽略 duplicate column / CREATE IF NOT EXISTS / 守卫 UPDATE），重放不报错。
func TestFeedbackMigrationExpandsAttachmentOwnerType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feedback-attachment.db")
	d, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// 回退到 0037 前的 attachments CHECK，并放入一条必须保留的历史附件。
	if _, err := d.Exec(`ALTER TABLE attachments RENAME TO attachments_latest`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE attachments (
		id TEXT PRIMARY KEY, owner_type TEXT NOT NULL CHECK (owner_type IN ('whitebox_finding','whitebox_demo','blackbox_case','graybox_case','fix_round')),
		owner_id TEXT NOT NULL, filename TEXT NOT NULL, original_name TEXT NOT NULL, content_type TEXT,
		size INTEGER NOT NULL DEFAULT 0, created_by TEXT, created_at INTEGER NOT NULL DEFAULT 0, deleted_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO attachments SELECT * FROM attachments_latest`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DROP TABLE attachments_latest`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO attachments(id,owner_type,owner_id,filename,original_name) VALUES('a1','fix_round','r1','a.png','a.png')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE id='0037_feedback_review'`); err != nil {
		t.Fatal(err)
	}
	if err := runMigrations(context.Background(), d, ""); err != nil {
		t.Fatalf("0037 重放失败: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM attachments WHERE id='a1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("历史附件未保留: %d %v", n, err)
	}
	if _, err := d.Exec(`INSERT INTO attachments(id,owner_type,owner_id,filename,original_name) VALUES('a2','feedback_message','m1','b.png','b.png')`); err != nil {
		t.Fatalf("反馈附件仍被 CHECK 拒绝: %v", err)
	}
}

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

	// 模拟缺 0045 的存量库：只清台账重放 0045 能建出 auth_sessions，二次重放幂等不清空已有会话
	if _, err := d.Exec(`DROP TABLE auth_sessions; DELETE FROM schema_migrations WHERE id='0045_auth_sessions'`); err != nil {
		t.Fatal(err)
	}
	if err := runMigrations(context.Background(), d, ""); err != nil {
		t.Fatalf("0045 补跑失败: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO auth_sessions(token_hash,username,expires_at) VALUES('h1','dev1',4102444800)`); err != nil {
		t.Fatalf("0045 建表后不可写: %v", err)
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE id='0045_auth_sessions'`); err != nil {
		t.Fatal(err)
	}
	if err := runMigrations(context.Background(), d, ""); err != nil {
		t.Fatalf("0045 二次重放失败: %v", err)
	}
	var sessCnt int
	if err := d.QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE token_hash='h1'`).Scan(&sessCnt); err != nil || sessCnt != 1 {
		t.Fatalf("0045 重放不应破坏已有会话: cnt=%d err=%v", sessCnt, err)
	}
}

func TestExportDownloadedMigrationBackfillsHistory(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "export-history.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO export_tasks(id,kind,output_type,status,source_type,filter_json,scope_json,requested_by,finished_at)
		VALUES('old','attachment_zip','zip','succeeded','demo','{}','{"Scoped":false}', 'u',12345)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE export_tasks SET downloaded_at=NULL WHERE id='old'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE id='0039_export_task_downloaded'`); err != nil {
		t.Fatal(err)
	}
	if err := runMigrations(context.Background(), d, ""); err != nil {
		t.Fatal(err)
	}
	var downloaded int
	if err := d.QueryRow(`SELECT COALESCE(downloaded_at,0) FROM export_tasks WHERE id='old'`).Scan(&downloaded); err != nil || downloaded != 12345 {
		t.Fatalf("历史成功任务应回填为完成时间: %d err=%v", downloaded, err)
	}
}
