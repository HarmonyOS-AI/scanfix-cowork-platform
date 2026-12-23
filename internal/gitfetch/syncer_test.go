// syncer/manager 纯逻辑测试：分支归属批次、NewSyncer 逗号分隔解析、daily_time 校验、
// SanitizeName/credURL/redact 凭证卫生。不起真 git 进程。
package gitfetch

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"scanfix/internal/db"
	"scanfix/internal/store"
)

// TestMatchBatchForBranch 全分支增量收集的分支归属：优先按框架版本匹配，兜底最早登记批次。
func TestMatchBatchForBranch(t *testing.T) {
	batches := []store.ScanBatch{
		{ID: "b1", FrameworkVersion: "0.72"},
		{ID: "b2", FrameworkVersion: "0.77"},
		{ID: "b3", FrameworkVersion: ""}, // 未标注版本的不参与匹配
	}
	if got := matchBatchForBranch(batches, "fix_0.77_crash"); got != "b2" {
		t.Errorf("fix_0.77_crash 应归 b2，实际 %q", got)
	}
	if got := matchBatchForBranch(batches, "fix_something"); got != "b1" {
		t.Errorf("无版本命中应兜底首个批次 b1，实际 %q", got)
	}
	if got := matchBatchForBranch(nil, "fix_x"); got != "" {
		t.Errorf("无批次应返回空，实际 %q", got)
	}
	// 全部未标版本：兜底首个
	nov := []store.ScanBatch{{ID: "x1"}, {ID: "x2"}}
	if got := matchBatchForBranch(nov, "fix_0.82_a"); got != "x1" {
		t.Errorf("应兜底 x1，实际 %q", got)
	}
}

// TestFindBatch 按 ID 取批次；不存在返回仅带 ID 的零值批次（防调用方空指针）。
func TestFindBatch(t *testing.T) {
	batches := []store.ScanBatch{{ID: "b1", BranchName: "br_a"}, {ID: "b2", BranchName: "br_b"}}
	if b := findBatch(batches, "b2"); b.BranchName != "br_b" {
		t.Errorf("findBatch(b2) = %+v", b)
	}
	if b := findBatch(batches, "nope"); b.ID != "nope" || b.BranchName != "" {
		t.Errorf("未命中应返回零值批次带 ID: %+v", b)
	}
}

// TestShort SHA 截断。
func TestShort(t *testing.T) {
	if short("1234567890abcdef") != "12345678" {
		t.Error("长 SHA 应截 8 位")
	}
	if short("abc") != "abc" {
		t.Error("短 SHA 原样")
	}
}

// TestNewSyncerCSVParsing 逗号分隔配置的拆分/去空白/丢空项；并发与超时下限回填。
func TestNewSyncerCSVParsing(t *testing.T) {
	gm := NewManager(t.TempDir(), "", "", "")
	s := NewSyncer(nil, gm, time.Minute, 0, 0, " chore: , fix: ,, ", "a@x.com, b@x.com ", " U1 , u2 ", true, false)
	if len(s.excludePrefixes) != 2 || s.excludePrefixes[0] != "chore:" || s.excludePrefixes[1] != "fix:" {
		t.Errorf("excludePrefixes 解析错: %v", s.excludePrefixes)
	}
	if len(s.excludeAuthors) != 2 || s.excludeAuthors[1] != "b@x.com" {
		t.Errorf("excludeAuthors 解析错: %v", s.excludeAuthors)
	}
	if len(s.authorWhitelist) != 2 || s.authorWhitelist[0] != "U1" { // 白名单原样保留（匹配时才小写化）
		t.Errorf("authorWhitelist 解析错: %v", s.authorWhitelist)
	}
	if s.concurrency != 1 {
		t.Errorf("concurrency<=0 应回填 1，实际 %d", s.concurrency)
	}
	if s.roundTimeout != 2*time.Hour {
		t.Errorf("roundTimeout<=0 应回填 2h，实际 %v", s.roundTimeout)
	}
	// 全空配置 → 空切片而非 nil 单空串
	s2 := NewSyncer(nil, gm, 0, 0, 2, "", "", "", false, false)
	if len(s2.excludePrefixes) != 0 || len(s2.excludeAuthors) != 0 || len(s2.authorWhitelist) != 0 {
		t.Errorf("空配置应解析为空切片: %v/%v/%v", s2.excludePrefixes, s2.excludeAuthors, s2.authorWhitelist)
	}
}

// lockedBuf 并发安全 buffer：Start 拉起的 dailyLoop goroutine 可能在用例读取时仍在写日志。
type lockedBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureSlog 把默认 logger 重定向到并发安全 buffer，返回 buffer 与恢复函数。
func captureSlog(t *testing.T) (*lockedBuf, func()) {
	t.Helper()
	buf := &lockedBuf{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return buf, func() { slog.SetDefault(old) }
}

// TestSetDailyTimeValidation daily_time 格式校验在 syncer.Start：
// 非法值（非 HH:MM / 时>23 / 分>59）记错误日志并回退 interval 周期；合法值走定点调度（无错误日志）。
func TestSetDailyTimeValidation(t *testing.T) {
	gm := NewManager(t.TempDir(), "", "", "")
	// 注意：Sscanf("%d:%d") 对 "2:3:4:5" 这类多段串只消费前两段且视为合法（已知宽松行为，不改业务码），不测此形态
	for _, bad := range []string{"25:00", "12:60", "not-a-time", ":-1"} {
		buf, restore := captureSlog(t)
		s := NewSyncer(nil, gm, 0, time.Minute, 1, "", "", "", false, false)
		s.SetDailyTime(bad)
		ctx, cancel := context.WithCancel(context.Background())
		s.Start(ctx)
		cancel()
		out := buf.String()
		restore()
		if !strings.Contains(out, "daily_time 配置非法") {
			t.Errorf("daily_time=%q 应记非法日志，实际日志: %q", bad, out)
		}
	}
	// 合法值：不记非法日志（走 dailyLoop 定点调度）
	for _, good := range []string{"02:30", "23:59", "0:00"} {
		buf, restore := captureSlog(t)
		s := NewSyncer(nil, gm, 0, time.Minute, 1, "", "", "", false, false)
		s.SetDailyTime(good)
		ctx, cancel := context.WithCancel(context.Background())
		s.Start(ctx)
		cancel()
		out := buf.String()
		restore()
		if strings.Contains(out, "daily_time 配置非法") {
			t.Errorf("daily_time=%q 不应记非法日志: %q", good, out)
		}
	}
}

// TestSanitizeName 库名 → 安全目录名（仅字母数字 . _ -，其余替换 _；全非法回退 "_"）。
func TestSanitizeName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"rnoh_x-1.2", "rnoh_x-1.2"},
		{"a/b\\c:d e", "a_b_c_d_e"},
		{"中文名", "___"}, // 非 ASCII 每 rune 替换一个 _
		{"", "_"},
		{"...", "..."},
	}
	for _, tc := range cases {
		if got := SanitizeName(tc.in); got != tc.want {
			t.Errorf("SanitizeName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestCredURL 凭证注入：https 且凭证齐全才注入；其余原样返回。
func TestCredURL(t *testing.T) {
	m := NewManager(t.TempDir(), "user", "tok123", "")
	got := m.credURL("https://gitcode.com/example-scan/x.git")
	if !strings.Contains(got, "user:tok123@gitcode.com") {
		t.Errorf("https 应注入凭证: %q", got)
	}
	// 非 https 不注入
	if got := m.credURL("git@gitcode.com:example-scan/x.git"); got != "git@gitcode.com:example-scan/x.git" {
		t.Errorf("ssh 地址不应注入: %q", got)
	}
	// 缺凭证原样
	m2 := NewManager(t.TempDir(), "", "tok123", "")
	if got := m2.credURL("https://gitcode.com/v/x.git"); got != "https://gitcode.com/v/x.git" {
		t.Errorf("缺用户名不应注入: %q", got)
	}
	m3 := NewManager(t.TempDir(), "user", "", "")
	if got := m3.credURL("https://gitcode.com/v/x.git"); got != "https://gitcode.com/v/x.git" {
		t.Errorf("缺 token 不应注入: %q", got)
	}
}

// TestRedact 错误/日志中的 token 必须打码。
func TestRedact(t *testing.T) {
	m := NewManager(t.TempDir(), "user", "secret-tok", "")
	if got := m.redact("fatal: https://user:secret-tok@gitcode.com/x secret-tok"); strings.Contains(got, "secret-tok") {
		t.Errorf("token 未打码: %q", got)
	} else if !strings.Contains(got, "***") {
		t.Errorf("打码标记缺失: %q", got)
	}
	// 空 token 不打码（避免把空串替换出 *** 刷屏）
	m2 := NewManager(t.TempDir(), "user", "", "")
	if got := m2.redact("plain text"); got != "plain text" {
		t.Errorf("空 token 不应改动文本: %q", got)
	}
}

// TestMirrorDir 库名净化后落 repos_dir 下 .git 目录。
func TestMirrorDir(t *testing.T) {
	m := NewManager("/data/repos", "", "", "")
	if got := m.mirrorDir("a/b"); got != "/data/repos/a_b.git" {
		t.Errorf("mirrorDir = %q", got)
	}
}

// TestRunLibraryAsyncMutexAndTimeout 手动单库任务：同库不可重入，超时向工作函数传取消，结束后允许再次触发。
func TestRunLibraryAsyncMutexAndTimeout(t *testing.T) {
	s := NewSyncer(nil, nil, 0, 40*time.Millisecond, 1, "", "", "", false, false)
	started := make(chan struct{})
	done := make(chan error, 1)
	run := func(ctx context.Context, lib store.Library) error {
		close(started)
		<-ctx.Done()
		done <- ctx.Err()
		return ctx.Err()
	}
	lib := store.Library{ID: "lib1", Name: "demo"}
	if !s.runLibraryAsync(lib, run) {
		t.Fatal("首次单库同步应启动成功")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("单库同步未启动")
	}
	if s.runLibraryAsync(lib, run) {
		t.Fatal("同库已有任务时不得重复启动")
	}
	select {
	case err := <-done:
		if err != context.DeadlineExceeded {
			t.Fatalf("任务应在统一超时后取消，实际 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("任务未按 roundTimeout 超时取消")
	}
	deadline := time.Now().Add(time.Second)
	for {
		if _, running := s.libRunning.Load(lib.ID); !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("任务结束后未释放单库锁")
		}
		time.Sleep(time.Millisecond)
	}
	if !s.runLibraryAsync(lib, func(context.Context, store.Library) error { return nil }) {
		t.Fatal("锁释放后应允许再次同步")
	}
}

func newSyncTaskSyncer(t *testing.T) *Syncer {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return NewSyncer(store.New(d), nil, time.Minute, time.Second, 1, "", "", "", false, false)
}

func TestSyncRejectsLibraryDuringFullSync(t *testing.T) {
	s := newSyncTaskSyncer(t)
	started := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	s.AfterSync = func(context.Context) { close(started); <-release }
	if !s.RunAsync() {
		t.Fatal("空闲时应允许全量同步")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("全量同步未启动")
	}
	if s.runLibraryAsync(store.Library{ID: "lib1", Name: "demo"}, func(context.Context, store.Library) error { return nil }) {
		t.Error("全量同步期间不得启动单库同步")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for s.running.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.running.Load() {
		t.Fatal("全量同步结束后未释放运行状态")
	}
}

func TestSyncRejectsFullDuringLibrarySync(t *testing.T) {
	s := newSyncTaskSyncer(t)
	started := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	lib := store.Library{ID: "lib1", Name: "demo"}
	if !s.runLibraryAsync(lib, func(context.Context, store.Library) error {
		close(started)
		<-release
		return nil
	}) {
		t.Fatal("空闲时应允许单库同步")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("单库同步未启动")
	}
	if s.RunAsync() {
		t.Error("单库同步期间不得启动全量同步")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, running := s.libRunning.Load(lib.ID); !running {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("单库同步结束后未释放运行状态")
}

func TestSyncRejectsSecondLibraryDuringLibrarySync(t *testing.T) {
	s := newSyncTaskSyncer(t)
	started := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	first := store.Library{ID: "lib1", Name: "first"}
	second := store.Library{ID: "lib2", Name: "second"}
	if !s.runLibraryAsync(first, func(context.Context, store.Library) error {
		close(started)
		<-release
		return nil
	}) {
		t.Fatal("空闲时应允许首个单库同步")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("首个单库同步未启动")
	}
	if s.runLibraryAsync(second, func(context.Context, store.Library) error { return nil }) {
		t.Error("任一单库同步期间不得启动第二个单库同步")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, running := s.libRunning.Load(first.ID); !running {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !s.runLibraryAsync(second, func(context.Context, store.Library) error { return nil }) {
		t.Fatal("首个单库同步结束后应允许后续单库同步")
	}
}

// TestRunLibrariesAsyncSerialStatusAndMutex 批量手动同步：一次任务内逐库串行，失败继续，
// 状态可查询；全量/单库/另一个批量任务均互斥，完成后释放所有库锁。
func TestRunLibrariesAsyncSerialStatusAndMutex(t *testing.T) {
	s := NewSyncer(nil, nil, 0, time.Second, 1, "", "", "", false, false)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondStarted := make(chan struct{})
	defer func() {
		select {
		case <-releaseFirst:
		default:
			close(releaseFirst)
		}
	}()
	libs := []store.Library{{ID: "lib1", Name: "first"}, {ID: "lib2", Name: "second"}}
	var mu sync.Mutex
	order := []string{}
	run := func(ctx context.Context, lib store.Library) error {
		mu.Lock()
		order = append(order, lib.ID)
		mu.Unlock()
		switch lib.ID {
		case "lib1":
			close(firstStarted)
			<-releaseFirst
			return nil
		case "lib2":
			close(secondStarted)
			return context.Canceled // 单库失败不中断后续，结果中记 failed
		}
		return nil
	}
	if !s.runLibrariesAsync(libs, run) {
		t.Fatal("空闲时批量同步应启动成功")
	}
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("批量首库未启动")
	}
	if s.RunAsync() {
		t.Error("批量同步期间不得启动全量同步")
	}
	if s.runLibraryAsync(libs[1], func(context.Context, store.Library) error { return nil }) {
		t.Error("批量同步期间不得启动单库同步")
	}
	if s.runLibrariesAsync(libs, run) {
		t.Error("批量同步期间不得重复启动另一个批量任务")
	}
	st := s.LibraryBatchStatus()
	if !st.Running || st.Total != 2 || st.Completed != 0 || st.CurrentLibrary != "first" {
		t.Fatalf("批量进行状态不符: %+v", st)
	}
	close(releaseFirst)
	select {
	case <-secondStarted:
	case <-time.After(time.Second):
		t.Fatal("首库完成后未继续第二库")
	}
	deadline := time.Now().Add(time.Second)
	for s.LibraryBatchStatus().Running && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	st = s.LibraryBatchStatus()
	if st.Running || st.Completed != 2 || st.Succeeded != 1 || st.Failed != 1 {
		t.Fatalf("批量完成状态不符: %+v", st)
	}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "lib1" || gotOrder[1] != "lib2" {
		t.Fatalf("批量必须逐库串行，实际顺序 %v", gotOrder)
	}
	if len(st.Results) != 2 || st.Results[0].Status != "ok" || st.Results[1].Status != "failed" {
		t.Fatalf("逐库结果不符: %+v", st.Results)
	}
	for _, lib := range libs {
		if _, running := s.libRunning.Load(lib.ID); running {
			t.Errorf("完成后未释放 %s 的库锁", lib.ID)
		}
	}
	if !s.runLibraryAsync(libs[1], func(context.Context, store.Library) error { return nil }) {
		t.Fatal("批量完成后应允许新的单库同步")
	}
}

func TestRunLibrariesAsyncRejectsEmpty(t *testing.T) {
	s := NewSyncer(nil, nil, 0, time.Second, 1, "", "", "", false, false)
	if s.runLibrariesAsync(nil, func(context.Context, store.Library) error { return nil }) {
		t.Fatal("空库列表不得启动批量任务")
	}
}
