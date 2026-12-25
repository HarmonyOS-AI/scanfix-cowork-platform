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
	"time"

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

	// 审计归档目录镜像备份：只读 VACUUM INTO 一致快照到子目录，不进 List、不被 prune 裁剪、源库 WAL 新提交也能及时反映
	t.Run("审计归档镜像备份", func(t *testing.T) {
		srcDir := t.TempDir()
		archFile := filepath.Join(srcDir, "audit-2026-10.db")
		srcDB, err := sql.Open("sqlite", "file:"+archFile+"?_pragma=journal_mode(WAL)")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srcDB.Exec(`CREATE TABLE audit_log(id TEXT PRIMARY KEY, detail TEXT); INSERT INTO audit_log VALUES('a1','x'),('a2','y')`); err != nil {
			t.Fatal(err)
		}
		// 故意不关闭 srcDB（保留连接与 WAL 状态），验证镜像读取一致性
		defer srcDB.Close()

		dirB := t.TempDir()
		svcB := backup.New(d, dirB, 2, 0) // keep=2 测试裁剪不影响镜像子目录
		svcB.SetArchiveSourceDir(srcDir)
		if _, err := svcB.RunOnce(context.Background()); err != nil {
			t.Fatalf("RunOnce 带归档镜像失败: %v", err)
		}
		mirrorFile := filepath.Join(dirB, "audit-archive", "audit-2026-10.db")
		mDB, err := sql.Open("sqlite", "file:"+mirrorFile+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		var cnt int
		if err := mDB.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&cnt); err != nil || cnt != 2 {
			mDB.Close()
			t.Fatalf("首次镜像行数不符: cnt=%d err=%v", cnt, err)
		}
		mDB.Close()
		// 源库继续插入新提交（WAL 内，主 .db 文件 mtime 可能未变），再次镜像后必须看到新行
		if _, err := srcDB.Exec(`INSERT INTO audit_log VALUES('a3','z'),('a4','w')`); err != nil {
			t.Fatal(err)
		}
		// 放入损坏的更老月份文件：单月镜像失败只记日志，不应阻塞更新的 2026-10 月份完成镜像
		if err := os.WriteFile(filepath.Join(srcDir, "audit-2026-09.db"), []byte("not a sqlite database"), 0o600); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5; i++ {
			if _, err := svcB.RunOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		mDB2, err := sql.Open("sqlite", "file:"+mirrorFile+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		defer mDB2.Close()
		if err := mDB2.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&cnt); err != nil || cnt != 4 {
			t.Fatalf("增量后镜像未更新或失败: cnt=%d err=%v", cnt, err)
		}
		if _, err := os.Stat(filepath.Join(dirB, "audit-archive", "audit-2026-09.db")); !os.IsNotExist(err) {
			t.Fatalf("损坏源库的镜像不应落位: err=%v", err)
		}
		if fi, err := os.Stat(mirrorFile); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("镜像文件权限应为 0600: fi=%v err=%v", fi, err)
		}
		listB, err := svcB.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, fi := range listB {
			if fi.Name == "audit-archive" {
				t.Fatal("镜像子目录不应出现在备份下载列表")
			}
		}
		// 源目录不存在时不影响主库正常备份
		svcC := backup.New(d, t.TempDir(), 5, 0)
		svcC.SetArchiveSourceDir(filepath.Join(t.TempDir(), "not-exist-dir"))
		if _, err := svcC.RunOnce(context.Background()); err != nil {
			t.Fatalf("源归档目录不存在不应阻断主库备份: %v", err)
		}
	})
	// List 能列出该快照
	list, err := svc.List()
	if err != nil || len(list) != 1 || list[0].Name != dbName {
		t.Errorf("List 异常: %+v err=%v", list, err)
	}

	t.Run("并发 RunOnce 同秒互斥不报错", func(t *testing.T) {
		d2 := openFileDB(t)
		dir2 := t.TempDir()
		svc2 := backup.New(d2, dir2, 10, 0)
		errs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				_, err := svc2.RunOnce(context.Background())
				errs <- err
			}()
		}
		for i := 0; i < 2; i++ {
			if err := <-errs; err != nil {
				t.Fatalf("并发 RunOnce 应经互斥串行成功，实际报错: %v", err)
			}
		}
		entries, _ := os.ReadDir(dir2)
		for _, e := range entries {
			if len(e.Name()) >= 12 && e.Name()[:12] == ".tmp-backup-" {
				t.Fatalf("完成后不应残留临时备份目录: %s", e.Name())
			}
		}
	})

	t.Run("启动补备检查", func(t *testing.T) {
		appFiles := func(dir string) []string {
			fs, _ := filepath.Glob(filepath.Join(dir, "app-*.db"))
			return fs
		}
		// 轮询直到找到新落位（非预造文件）且能作为 SQLite 打开查到 t 表数据的新快照，再取消 ctx，不靠固定 sleep 猜收尾
		waitNewSnap := func(dir, preName string) (string, bool) {
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				for _, p := range appFiles(dir) {
					if filepath.Base(p) == preName {
						continue
					}
					snap, err := sql.Open("sqlite", "file:"+p+"?mode=ro")
					if err != nil {
						continue
					}
					var v string
					qerr := snap.QueryRow(`SELECT v FROM t WHERE id=1`).Scan(&v)
					snap.Close()
					if qerr == nil && v == "hello" {
						return filepath.Base(p), true
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			return "", false
		}

		// 新鲜常规备份：不在启动时立即补跑，而是在 latest+interval 到期点触发下一轮
		t.Run("新鲜备份按剩余周期到期", func(t *testing.T) {
			d2 := openFileDB(t)
			dir2 := t.TempDir()
			pre := "app-20261224-090000.db"
			touchFake(t, dir2, pre)
			now := time.Now()
			if err := os.Chtimes(filepath.Join(dir2, pre), now, now); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			svc2 := backup.New(d2, dir2, 10, 700*time.Millisecond)
			svc2.CatchupDelay = 0
			startAt := time.Now()
			svc2.Start(ctx)
			time.Sleep(120 * time.Millisecond) // 远早于 700ms 到期点
			if got := len(appFiles(dir2)); got != 1 {
				t.Fatalf("新鲜备份未到期不应提前补跑，app 文件数=%d", got)
			}
			name, ok := waitNewSnap(dir2, pre)
			cancel()
			if !ok {
				t.Fatal("到 latest+interval 后应自动触发下一次备份")
			}
			if elapsed := time.Since(startAt); elapsed < 600*time.Millisecond {
				t.Fatalf("下一次备份不应早于最近备份 mtime+interval 太多，实际仅等待 %v（文件 %s）", elapsed, name)
			}
		})

		// 应触发启动补备的四类目录形态：过期、仅有迁移快照、新鲜空壳文件（0B）、非标准文件名残留
		cases := []struct {
			name   string
			preApp string
			mtime  time.Time
			empty  bool
			extra  string
		}{
			{"过期常规备份", "app-20261220-000000.db", time.Now().Add(-2 * time.Hour), false, ""},
			{"仅有迁移快照无常规", "", time.Time{}, false, "premigrate-0042-20261224.db"},
			{"新鲜空壳常规文件不抑制", "app-20261224-090000.db", time.Now(), true, ""},
			{"非标准文件名残留不抑制", "app-corrupt.db", time.Now(), false, ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				d2 := openFileDB(t)
				dir2 := t.TempDir()
				if tc.preApp != "" {
					fp := filepath.Join(dir2, tc.preApp)
					if tc.empty {
						if err := os.WriteFile(fp, nil, 0o644); err != nil {
							t.Fatal(err)
						}
					} else {
						touchFake(t, dir2, tc.preApp)
					}
					if err := os.Chtimes(fp, tc.mtime, tc.mtime); err != nil {
						t.Fatal(err)
					}
				}
				if tc.extra != "" {
					touchFake(t, dir2, tc.extra)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				svc2 := backup.New(d2, dir2, 10, time.Hour)
				svc2.CatchupDelay = 0
				svc2.Start(ctx)
				_, ok := waitNewSnap(dir2, tc.preApp)
				cancel()
				if !ok {
					t.Fatalf("%s 场景应触发启动补跑并生成可查询快照", tc.name)
				}
			})
		}
	})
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
