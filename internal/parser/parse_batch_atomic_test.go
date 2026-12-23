// ParseBatch 跨类别派生隔离测试：上游白盒入库失败时，不得用不完整映射计算并提交
// Demo finding_id 关联或测试集 unmatched_related；恢复后重跑可完整收敛。
package parser

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

func TestParseBatchSkipsDerivedWritesOnUpstreamFailure(t *testing.T) {
	m, gm := buildParseRepo(t, "br1", reviewChannelFiles())
	d, err := db.Open(filepath.Join(t.TempDir(), "p.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	st := store.New(d)
	ctx := context.Background()

	n := "plib"
	priv := "https://gitcode.test/scan/plib.git"
	up := "https://gitcode.test/up/plib.git"
	lib, err := st.CreateLibrary(ctx, store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "test")
	if err != nil {
		t.Fatal(err)
	}
	br := "br1"
	b, err := st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &br}, "test")
	if err != nil {
		t.Fatal(err)
	}

	// 注入白盒 upsert 失败（仅 INSERT 失败；UPDATE 也一并拦掉确保覆盖）。
	for _, trig := range []string{
		`CREATE TRIGGER fail_wb_ins BEFORE INSERT ON whitebox_findings BEGIN SELECT RAISE(FAIL, 'injected wb fail'); END`,
		`CREATE TRIGGER fail_wb_upd BEFORE UPDATE ON whitebox_findings BEGIN SELECT RAISE(FAIL, 'injected wb upd'); END`,
	} {
		if _, err := d.Exec(trig); err != nil {
			t.Fatal(err)
		}
	}

	err = ParseBatch(ctx, st, gm, m, *b)
	if err == nil {
		t.Fatal("白盒入库失败时 ParseBatch 必须返回错误")
	}
	count := func(q string) int {
		var c int
		if err := d.QueryRow(q, b.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if got := count(`SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=? AND deleted_at IS NULL`); got != 0 {
		t.Fatalf("上游白盒失败时不应写入依赖 FindingIDMap 的 Demo，实际存活 %d 条", got)
	}
	if got := count(`SELECT COUNT(*) FROM test_suites WHERE batch_id=? AND deleted_at IS NULL`); got != 0 {
		t.Fatalf("上游四类未全部成功时不应写入测试集派生标记，实际存活 %d 个测试集", got)
	}
	if got := count(`SELECT COUNT(*) FROM blackbox_cases WHERE batch_id=? AND deleted_at IS NULL`); got == 0 {
		t.Fatal("独立类别（黑盒）应正常入库，不受白盒失败株连")
	}

	// 撤掉故障后重跑：全部类别 + 派生关联应完整落库成功。
	if _, err := d.Exec(`DROP TRIGGER fail_wb_ins`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DROP TRIGGER fail_wb_upd`); err != nil {
		t.Fatal(err)
	}
	if err := ParseBatch(ctx, st, gm, m, *b); err != nil {
		t.Fatalf("恢复后重跑 ParseBatch 失败: %v", err)
	}
	if got := count(`SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=? AND deleted_at IS NULL`); got != 2 {
		t.Fatalf("恢复后 Demo 应入库 2 条，实际 %d", got)
	}
	if got := count(`SELECT COUNT(*) FROM test_suites WHERE batch_id=? AND deleted_at IS NULL`); got != 1 {
		t.Fatalf("恢复后测试集应入库 1 个，实际 %d", got)
	}
}

// TestParseBatchUpstreamFailureKeepsPreviousVersion 已有上一版存活 Demo/测试集时，
// 上游白盒失败不得清空或半更新它们；故障恢复后重跑应正常推进到新版本。
func TestParseBatchUpstreamFailureKeepsPreviousVersion(t *testing.T) {
	m, gm := buildParseRepo(t, "br1", reviewChannelFiles())
	d, err := db.Open(filepath.Join(t.TempDir(), "p2.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	st := store.New(d)
	ctx := context.Background()

	n := "plib2"
	priv := "https://gitcode.test/scan/plib2.git"
	up := "https://gitcode.test/up/plib2.git"
	lib, err := st.CreateLibrary(ctx, store.LibraryInput{Name: &n, PrivateRepoURL: &priv, UpstreamRepoURL: &up}, "test")
	if err != nil {
		t.Fatal(err)
	}
	br := "br1"
	b, err := st.CreateBatch(ctx, lib.ID, store.BatchInput{BranchName: &br}, "test")
	if err != nil {
		t.Fatal(err)
	}

	// 先成功跑一轮旧版本基线。
	b.HeadSHA = "old-head"
	if err := ParseBatch(ctx, st, gm, m, *b); err != nil {
		t.Fatalf("基线 ParseBatch 失败: %v", err)
	}
	countDemos := func() int {
		var c int
		if err := d.QueryRow(`SELECT COUNT(*) FROM whitebox_demos WHERE batch_id=? AND deleted_at IS NULL`, b.ID).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	suiteSHA := func() string {
		var s string
		if err := d.QueryRow(`SELECT COALESCE(commit_sha,'') FROM test_suites WHERE batch_id=? AND deleted_at IS NULL`, b.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if countDemos() != 2 || suiteSHA() != "old-head" {
		t.Fatalf("基线落库异常: demos=%d suiteSHA=%s", countDemos(), suiteSHA())
	}

	// 修改白盒产物标题并提交新 commit（让白盒内容真实变化，Upsert 才会发 UPDATE），
	// 再挂 UPDATE 失败触发器模拟入库真失败：旧 Demo 和旧测试集（含 commit_sha）必须原样保留。
	fpath := filepath.Join(m.Dir, ".ohos-scan/review/runs/run1/stages/findings/review-finding-0001.json")
	if err := os.WriteFile(fpath, []byte(`{"id":"C01-M01-P01-01","title":"改过的崩溃标题","problem_type":"crash"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-qm", "change whitebox"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = m.Dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	if _, err := d.Exec(`CREATE TRIGGER fail_wb_again BEFORE UPDATE ON whitebox_findings BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	b.HeadSHA = "new-head"
	if err := ParseBatch(ctx, st, gm, m, *b); err == nil {
		t.Fatal("注入故障后 ParseBatch 应返回错误")
	}
	if got := countDemos(); got != 2 {
		t.Fatalf("上游失败后上一版存活 Demo 应保留 2 条，实际 %d", got)
	}
	if got := suiteSHA(); got != "old-head" {
		t.Fatalf("上游失败后上一版测试集应保持 old-head 不被半更新，实际 %s", got)
	}

	// 恢复后重跑推进到新 head。
	if _, err := d.Exec(`DROP TRIGGER fail_wb_again`); err != nil {
		t.Fatal(err)
	}
	if err := ParseBatch(ctx, st, gm, m, *b); err != nil {
		t.Fatalf("恢复后重跑失败: %v", err)
	}
	if got := suiteSHA(); got != "new-head" {
		t.Fatalf("恢复后测试集应推进到 new-head，实际 %s", got)
	}
}
