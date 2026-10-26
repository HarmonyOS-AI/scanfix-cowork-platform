// cat-file --batch 长驻进程批读：产物解析一个分支要读几百个小文件（白盒单条/bug-demo 单条/chunk），
// 逐文件 git show 每次 fork/exec 一个进程；批读把一整轮解析会话收敛到一个进程。
// 协议（git-cat-file(1) --batch）：stdin 逐行喂 `<branch>:<path>`，
// stdout 回 `<sha> <type> <size>\n` + 恰好 size 字节内容 + 一个分隔换行；
// 路径缺失回 `<object> missing\n`（进程退出码恒 0，与 git show 的非零退出不同，必须按行解析）。
// blob 过滤 partial clone 的缺失 blob 回源行为与 git show 一致，无需特殊处理。
package gitfetch

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// syncBuffer 并发安全字节缓冲：os/exec 的 stderr 收集在独立 goroutine 写入，主 goroutine 随时可能读。
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// CatFile 一个 mirror 上的 cat-file --batch 批读会话（每个解析会话一个，Close 回收进程）。
type CatFile struct {
	mng    *Manager
	m      *Mirror
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *syncBuffer // os/exec 在独立 goroutine 写，读侧（错误诊断）随时可读，必须加锁（-race 实测捕获）

	mu     sync.Mutex
	broken bool // 协议/IO 异常后置真：保险丝，本轮剩余读取全部降级单次 git show
	closed bool
}

// StartCatFile 启动 mirror 的 cat-file --batch 长驻进程。
func (m *Mirror) StartCatFile(mng *Manager) (*CatFile, error) {
	cmd := exec.Command("git", "-C", m.Dir, "cat-file", "--batch")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("git cat-file --batch 启动失败: %w", err)
	}
	return &CatFile{mng: mng, m: m, cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr}, nil
}

// Read 读 branch 上的 path 内容；不存在返回 (nil, false, nil)（与 Mirror.Show 语义一致）。
// 批读进程异常时降级为单次 git show（保险丝：一个坏进程不拖死整轮解析）。
func (c *CatFile) Read(ctx context.Context, branch, path string) ([]byte, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.broken {
		return c.m.Show(ctx, c.mng, branch, path)
	}
	data, ok, err := c.readWithWatchdog(ctx, branch, path)
	if err == nil {
		return data, ok, nil
	}
	c.broken = true
	slog.Warn("cat-file 批读异常，本轮降级单次 git show", "mirror", c.m.Dir, "path", path, "err", err.Error())
	c.killLocked()
	return c.m.Show(ctx, c.mng, branch, path)
}

// readWithWatchdog 走批读协议 + ctx 看门：批读阻塞在 stdout 读上时自身无法感知取消
//（partial clone 回源挂起/IO 卡死会拖死整个解析会话，roundTimeout 也打不断，2026-10-26 再审发现）。
// ctx 结束即杀进程让阻塞读报错降级。看门不能持锁——Read 全程持锁，持锁看门会死锁；重复 Kill 安全。
func (c *CatFile) readWithWatchdog(ctx context.Context, branch, path string) ([]byte, bool, error) {
	stop := context.AfterFunc(ctx, func() {
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
	})
	defer stop()
	return c.read(ctx, branch, path)
}

// read 走批读协议读一个对象；协议错乱/IO 失败返回 error 由调用方触发降级。
func (c *CatFile) read(ctx context.Context, branch, path string) ([]byte, bool, error) {
	if _, err := io.WriteString(c.stdin, branch+":"+path+"\n"); err != nil {
		return nil, false, fmt.Errorf("cat-file 写入失败: %w", err)
	}
	header, err := c.stdout.ReadString('\n')
	if err != nil {
		return nil, false, fmt.Errorf("cat-file 读响应头失败: %w (%s)", err, c.mng.redact(strings.TrimSpace(c.stderr.String())))
	}
	header = strings.TrimSuffix(header, "\n")
	// 缺失路径：`<object> missing`（sha/type/size 头不可能以该词结尾，后缀判断安全）
	if strings.HasSuffix(header, " missing") {
		return nil, false, nil
	}
	parts := strings.Split(header, " ")
	if len(parts) != 3 {
		return nil, false, fmt.Errorf("cat-file 响应头无法解析: %q", header)
	}
	size, err := strconv.Atoi(parts[2])
	if err != nil {
		return nil, false, fmt.Errorf("cat-file 响应头大小无法解析: %q", header)
	}
	buf := make([]byte, size+1) // 内容 + 分隔换行
	if _, err := io.ReadFull(c.stdout, buf); err != nil {
		return nil, false, fmt.Errorf("cat-file 读内容失败: %w", err)
	}
	if buf[size] != '\n' {
		return nil, false, fmt.Errorf("cat-file 协议错乱：内容后无分隔换行 (%q)", header)
	}
	if parts[1] != "blob" {
		// 树/提交对象：git show 对目录的输出与 cat-file 的树对象原文不同，
		// 为与逐文件 git show 语义完全一致，非 blob 一律回退单次 show
		return c.m.Show(ctx, c.mng, branch, path)
	}
	return buf[:size], true, nil
}

// killLocked 强杀批读进程并回收（降级路径用，调用方须持锁）。
func (c *CatFile) killLocked() {
	_ = c.stdin.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	_ = c.cmd.Wait()
}

// Close 关闭 stdin 并等待进程退出（超时强杀防僵尸）。幂等。
func (c *CatFile) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.broken {
		return nil // 降级时已 kill+Wait
	}
	_ = c.stdin.Close() // EOF 后 cat-file 自行退出
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		_ = c.cmd.Process.Kill()
		<-done
		return fmt.Errorf("git cat-file 进程 10s 未退出，已强杀: %s", c.mng.redact(strings.TrimSpace(c.stderr.String())))
	}
}
