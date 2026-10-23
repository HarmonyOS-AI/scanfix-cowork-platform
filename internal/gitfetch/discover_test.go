// 自动发现探测缓存测试：matchPkgBranch 单分支只探一次目录；mirrorProbe 单轮缓存命中。
package gitfetch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestMatchPkgBranchDirsOnce matchPkgBranch 对同一分支的 dirs 探测只调一次（两次遍历复用）。
func TestMatchPkgBranchDirsOnce(t *testing.T) {
	dirsCalls, scanCalls := 0, 0
	p := treeProbe{
		dirs: func(branch string) []string {
			dirsCalls++
			return []string{"packages/share_plus", "share", "README"} // 无序：验证最长包名优先
		},
		hasScan: func(branch, dir string) bool {
			scanCalls++
			return dir == "packages/share_plus" || dir == "share"
		},
	}
	pkg, pp := matchPkgBranch("br_share_plus-v12.0.1_ohos_0907", p)
	if pkg != "share_plus" || pp != "packages/share_plus" {
		t.Errorf("matchPkgBranch = (%q,%q)，期望 (share_plus, packages/share_plus)", pkg, pp)
	}
	if dirsCalls != 1 {
		t.Errorf("dirs 调用 %d 次，应只调 1 次", dirsCalls)
	}

	// 非日期分支不探测
	dirsCalls, scanCalls = 0, 0
	if pkg, pp := matchPkgBranch("master", p); pkg != "" || pp != "" {
		t.Errorf("非日期分支应返回空，实际 (%q,%q)", pkg, pp)
	}
	if dirsCalls != 0 || scanCalls != 0 {
		t.Errorf("非日期分支不应触发探测: dirs=%d scan=%d", dirsCalls, scanCalls)
	}
}

// TestMirrorProbeCache mirrorProbe 单轮缓存：同 (mirror,branch) 的 dirs/hasScan 不重复跑 git；
// 不同 mirror 目录各自缓存（同仓多子库共享 mirror 时合并）。
func TestMirrorProbeCache(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}
	run("init", "-q", "-b", "main", ".")
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	files := map[string]string{
		"packages/share_plus/.ohos-scan/test-cases.json": "{}",
		"packages/share_plus/lib/x.dart":                 "// x",
		"README.md":                                      "# r\n",
	}
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	run("commit", "-qm", "init")

	m := &Mirror{Dir: dir}
	gm := NewManager(t.TempDir(), "", "", "")
	ctx := context.Background()
	cache := newMirrorProbeCache()

	// 同 mirror 两个 probe（模拟同仓两个子库各建一个），共享一份缓存
	p1 := mirrorProbe(ctx, gm, m, cache)
	p2 := mirrorProbe(ctx, gm, m, cache)

	d1 := p1.dirs("main")
	d2 := p2.dirs("main")
	if len(d1) == 0 || len(d1) != len(d2) {
		t.Fatalf("dirs 结果异常: %v / %v", d1, d2)
	}
	found := false
	for _, d := range d1 {
		if d == "packages/share_plus" {
			found = true
		}
	}
	if !found {
		t.Errorf("dirs 应含 packages/share_plus: %v", d1)
	}
	if len(cache.dirs) != 1 {
		t.Errorf("同 (mirror,branch) dirs 应只缓存 1 条，实际 %d", len(cache.dirs))
	}

	if !p1.hasScan("main", "packages/share_plus") || !p2.hasScan("main", "packages/share_plus") {
		t.Error("hasScan(packages/share_plus) 应为 true")
	}
	if p1.hasScan("main", "packages/nope") {
		t.Error("hasScan(packages/nope) 应为 false")
	}
	if len(cache.scan) != 2 {
		t.Errorf("hasScan 应缓存 2 条（true+false 各一），实际 %d", len(cache.scan))
	}

	// 不同 mirror 目录键隔离
	other := &Mirror{Dir: dir + "-other"}
	p3 := mirrorProbe(ctx, gm, other, cache)
	_ = p3.dirs("main") // 目录不存在 → LsTreeDirs 失败不缓存
	if len(cache.dirs) != 1 {
		t.Errorf("失败探测不应入缓存，dirs 缓存应仍为 1 条，实际 %d", len(cache.dirs))
	}
}
