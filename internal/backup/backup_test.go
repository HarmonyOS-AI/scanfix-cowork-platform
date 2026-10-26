// backup 服务测试：临时目录起 Service，实测 VACUUM INTO 快照可打开、app-/premigrate- 分开裁剪。
package backup_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"scanfix/internal/backup"

	_ "modernc.org/sqlite"
)

// openFileDB 在临时目录建一个文件库并写入一行数据（VACUUM INTO 需要真实文件源）。
func openFileDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "src.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t (v) VALUES ('hello')`); err != nil {
		t.Fatalf("造源库失败: %v", err)
	}
	return d
}

// names 列出目录内全部 .db 文件名（升序）。
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// touchFake 造一个假备份文件（内容无关紧要，prune 只看文件名）。
func touchFake(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRunOnceSnapshot RunOnce 产生 app-<时间戳>.db 快照，且产物是可打开查询的合法 SQLite 库。
func TestRunOnceSnapshot(t *testing.T) {
	d := openFileDB(t)
	dir := t.TempDir()
	svc := backup.New(d, dir, 30, 0)

	dbName, err := svc.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce 失败: %v", err)
	}
	if !regexp.MustCompile(`^app-\d{8}-\d{6}\.db$`).MatchString(dbName) {
		t.Errorf("快照文件名不合规: %q", dbName)
	}
	snapPath := filepath.Join(dir, dbName)
	info, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("快照文件不存在: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("快照文件为空")
	}
	// VACUUM INTO 产物可打开且数据完整
	snap, err := sql.Open("sqlite", "file:"+snapPath)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var v string
	if err := snap.QueryRow(`SELECT v FROM t WHERE id = 1`).Scan(&v); err != nil {
		t.Fatalf("快照不可查询: %v", err)
	}
	if v != "hello" {
		t.Errorf("快照数据不符: %q", v)
	}
	// List 能列出该快照
	list, err := svc.List()
	if err != nil || len(list) != 1 || list[0].Name != dbName {
		t.Errorf("List 异常: %+v err=%v", list, err)
	}
}

// TestPruneAppKeep app-*.db 只留最近 keep 份（按文件名≈时间序），premigrate- 不受影响。
func TestPruneAppKeep(t *testing.T) {
	d := openFileDB(t)
	dir := t.TempDir()
	// 预造 4 份旧 app 快照 + 2 份 premigrate（名字早于今天，RunOnce 新快照最新）
	for _, n := range []string{
		"app-20260101-000000.db", "app-20260102-000000.db", "app-20260103-000000.db", "app-20260104-000000.db",
		"premigrate-0033-20260101-000000.db", "premigrate-0034-20260102-000000.db",
	} {
		touchFake(t, dir, n)
	}
	svc := backup.New(d, dir, 2, 0)
	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	// app- 共 5 份裁到 2 份：保留最新的两份（新快照 + app-20260104）
	wantApps := 0
	for _, n := range got {
		if n == "app-20260104-000000.db" {
			wantApps++
		}
		if n == "app-20260101-000000.db" || n == "app-20260102-000000.db" || n == "app-20260103-000000.db" {
			t.Errorf("最旧的 app 快照应被裁掉: %q 仍在", n)
		}
	}
	if wantApps != 1 {
		t.Errorf("app-20260104 应保留: %v", got)
	}
	appCount := 0
	preCount := 0
	for _, n := range got {
		switch {
		case len(n) > 4 && n[:4] == "app-":
			appCount++
		case len(n) > 11 && n[:11] == "premigrate-":
			preCount++
		}
	}
	if appCount != 2 {
		t.Errorf("app- 应留 2 份，实际 %d: %v", appCount, got)
	}
	if preCount != 2 {
		t.Errorf("premigrate- 不应被 app keep 影响，实际 %d: %v", preCount, got)
	}
}

// TestPrunePremigrate premigrate- 独立留 5 份；keep<=0 时 app- 不裁剪。
func TestPrunePremigrate(t *testing.T) {
	d := openFileDB(t)
	dir := t.TempDir()
	for _, n := range []string{
		"premigrate-0028-20260101-000000.db", "premigrate-0029-20260102-000000.db",
		"premigrate-0030-20260103-000000.db", "premigrate-0031-20260104-000000.db",
		"premigrate-0032-20260105-000000.db", "premigrate-0033-20260106-000000.db",
		"premigrate-0034-20260107-000000.db",
		"app-20260101-000000.db", "app-20260102-000000.db",
	} {
		touchFake(t, dir, n)
	}
	svc := backup.New(d, dir, 0, 0) // keep=0：app- 不裁剪
	if _, err := svc.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := names(t, dir)
	appCount, preCount := 0, 0
	preSet := map[string]bool{}
	for _, n := range got {
		if len(n) > 4 && n[:4] == "app-" {
			appCount++
		}
		if len(n) > 11 && n[:11] == "premigrate-" {
			preCount++
			preSet[n] = true
		}
	}
	if appCount != 3 { // 2 份预造 + 1 份新快照，均不裁
		t.Errorf("keep=0 时 app- 不应裁剪，实际 %d: %v", appCount, got)
	}
	if preCount != 5 {
		t.Errorf("premigrate- 应留 5 份，实际 %d: %v", preCount, got)
	}
	// 留下的应是迁移号最大的 5 份（0030-0034），最旧的 0028/0029 被裁
	if preSet["premigrate-0028-20260101-000000.db"] || preSet["premigrate-0029-20260102-000000.db"] {
		t.Errorf("最旧的 premigrate 应被裁掉: %v", got)
	}
	if !preSet["premigrate-0034-20260107-000000.db"] || !preSet["premigrate-0030-20260103-000000.db"] {
		t.Errorf("最新的 premigrate 应保留: %v", got)
	}
}

// TestPathTraversal Path 拒绝目录穿越，接受真实存在的备份文件。
func TestPathTraversal(t *testing.T) {
	d := openFileDB(t)
	dir := t.TempDir()
	svc := backup.New(d, dir, 30, 0)
	touchFake(t, dir, "app-20260101-000000.db")

	for _, bad := range []string{"", "../etc/passwd", "a/b.db", `a\b.db`, ".."} {
		if _, err := svc.Path(bad); err == nil {
			t.Errorf("Path(%q) 应拒绝", bad)
		}
	}
	if _, err := svc.Path("app-20260101-000000.db"); err != nil {
		t.Errorf("Path 真实文件应放行: %v", err)
	}
	if _, err := svc.Path("not-exist.db"); err == nil {
		t.Error("Path 不存在的文件应报错")
	}
	// List 对不存在的目录返回空而非报错
	svc2 := backup.New(d, filepath.Join(t.TempDir(), "nope"), 30, 0)
	list, err := svc2.List()
	if err != nil || len(list) != 0 {
		t.Errorf("缺失目录 List 应返回空: %+v err=%v", list, err)
	}
}
