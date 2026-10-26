// cat-file --batch 批读会话测试：临时 git 仓实测 读取/缺失/目录回退/保险丝降级/进程回收。
package gitfetch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// newBatchTestRepo 建临时 git 仓（main 分支；含嵌套路径、无尾换行文件、空文件）。
func newBatchTestRepo(t *testing.T) (*Mirror, *Manager) {
	t.Helper()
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
		"sub/a.txt":       "hello\n",
		"sub/deep/b.json": "{\"k\":1}\n",
		"noeol.bin":       "no-newline-at-end", // 无尾换行：校验按 size 精确读取（协议分隔换行不属于内容）
		"empty.txt":       "",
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
	return &Mirror{Dir: dir}, NewManager(t.TempDir(), "", "", "")
}

// TestCatFileReadParity 批读与单次 git show 逐字节一致（存在/缺失/空文件/无尾换行/目录）。
func TestCatFileReadParity(t *testing.T) {
	m, gm := newBatchTestRepo(t)
	ctx := context.Background()
	cf, err := m.StartCatFile(gm)
	if err != nil {
		t.Fatalf("StartCatFile: %v", err)
	}
	defer func() {
		if err := cf.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	for _, path := range []string{"sub/a.txt", "sub/deep/b.json", "noeol.bin", "empty.txt", "sub"} {
		want, wantOK, err := m.Show(ctx, gm, "main", path)
		if err != nil {
			t.Fatalf("Show(%s): %v", path, err)
		}
		got, gotOK, err := cf.Read(ctx, "main", path)
		if err != nil {
			t.Fatalf("Read(%s): %v", path, err)
		}
		if gotOK != wantOK || string(got) != string(want) {
			t.Errorf("Read(%s) = (%q,%v)，Show = (%q,%v)", path, got, gotOK, want, wantOK)
		}
	}
	// 缺失路径 → (nil, false, nil)，与 git show 失败=跳过语义一致
	if got, ok, err := cf.Read(ctx, "main", "nope.txt"); err != nil || ok || got != nil {
		t.Errorf("缺失路径应返回 (nil,false,nil)，实际 (%q,%v,%v)", got, ok, err)
	}
	// 缺失后进程仍可用（missing 不破坏协议流）
	if got, ok, err := cf.Read(ctx, "main", "sub/a.txt"); err != nil || !ok || string(got) != "hello\n" {
		t.Errorf("missing 后再读应正常，实际 (%q,%v,%v)", got, ok, err)
	}
}

// TestCatFileFallback 保险丝：批读进程被杀后自动降级单次 git show，读取不中断。
func TestCatFileFallback(t *testing.T) {
	m, gm := newBatchTestRepo(t)
	ctx := context.Background()
	cf, err := m.StartCatFile(gm)
	if err != nil {
		t.Fatalf("StartCatFile: %v", err)
	}
	// 模拟进程异常死亡
	_ = cf.cmd.Process.Kill()

	got, ok, err := cf.Read(ctx, "main", "sub/a.txt")
	if err != nil || !ok || string(got) != "hello\n" {
		t.Errorf("降级后读取应正常，实际 (%q,%v,%v)", got, ok, err)
	}
	if !cf.broken {
		t.Error("进程异常后应置 broken 保险丝")
	}
	// 降级后缺失语义仍一致
	if got, ok, err := cf.Read(ctx, "main", "nope.txt"); err != nil || ok || got != nil {
		t.Errorf("降级后缺失路径应返回 (nil,false,nil)，实际 (%q,%v,%v)", got, ok, err)
	}
	// Close 幂等且不再报错（已 kill+Wait）
	if err := cf.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := cf.Close(); err != nil {
		t.Errorf("二次 Close: %v", err)
	}
}

// TestCatFileReadAfterClose Close 后读取走降级通道（不 panic、不僵尸）。
func TestCatFileReadAfterClose(t *testing.T) {
	m, gm := newBatchTestRepo(t)
	ctx := context.Background()
	cf, err := m.StartCatFile(gm)
	if err != nil {
		t.Fatalf("StartCatFile: %v", err)
	}
	if err := cf.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got, ok, err := cf.Read(ctx, "main", "sub/a.txt")
	if err != nil || !ok || string(got) != "hello\n" {
		t.Errorf("Close 后读取应降级 git show，实际 (%q,%v,%v)", got, ok, err)
	}
}

// TestCatFileCtxWatchdog ctx 取消时看门杀进程、读取不悬挂（批读阻塞无法自行感知取消的回归）。
func TestCatFileCtxWatchdog(t *testing.T) {
	m, mng := newBatchTestRepo(t)
	cf, err := m.StartCatFile(mng)
	if err != nil {
		t.Fatal(err)
	}
	defer cf.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消：看门杀进程，read 报错 → 降级 Show 也因 ctx 取消报错，整体须快速返回
	done := make(chan error, 1)
	go func() {
		_, _, err := cf.Read(ctx, "main", "sub/a.txt")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("ctx 已取消的读取应返回错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消后读取悬挂超过 5s（看门未生效）")
	}
}
