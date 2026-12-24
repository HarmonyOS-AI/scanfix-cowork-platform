package api

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestResponseCacheExpiryAndCapacity(t *testing.T) {
	s := &Server{}
	ctx := context.Background()
	load := func(v string) func(context.Context) (any, error) {
		return func(context.Context) (any, error) { return v, nil }
	}
	if _, err := s.cachedValue(ctx, "expired", 10*time.Millisecond, load("old")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := s.cachedValue(ctx, "new", 10*time.Millisecond, load("new")); err != nil {
		t.Fatal(err)
	}
	if len(s.responseCache) != 2 {
		t.Fatalf("过期项应保留作旧值兜底（重算失败时使用），缓存键数=%d", len(s.responseCache))
	}
	if _, ok := s.responseCache["expired"]; !ok {
		t.Fatal("过期项在容量未超限时必须保留作旧值兜底")
	}

	for i := 0; i < 130; i++ {
		key := fmt.Sprintf("key-%d", i)
		if _, err := s.cachedValue(ctx, key, 5*time.Second, load(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.responseCache) > 128 {
		t.Fatalf("缓存必须限制在 128 个 key，实际 %d", len(s.responseCache))
	}
	if _, ok := s.responseCache["key-0"]; ok {
		t.Fatal("容量超限时应淘汰最旧 key")
	}
}

func TestResponseCachePanicReleasesFlight(t *testing.T) {
	s := &Server{}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("测试加载应 panic")
			}
		}()
		_, _ = s.cachedValue(context.Background(), "panic", 5*time.Second, func(context.Context) (any, error) {
			panic("boom")
		})
	}()
	if len(s.responseInflight) != 0 {
		t.Fatal("panic 后必须清理 single-flight 槽位")
	}
	v, err := s.cachedValue(context.Background(), "panic", 5*time.Second, func(context.Context) (any, error) { return "ok", nil })
	if err != nil || v != "ok" {
		t.Fatalf("panic 后重试应成功，v=%v err=%v", v, err)
	}
}

func TestResponseCachePanicWakesWaiter(t *testing.T) {
	s := &Server{}
	started, release := make(chan struct{}), make(chan struct{})
	leaderDone := make(chan any, 1)
	go func() {
		defer func() { leaderDone <- recover() }()
		_, _ = s.cachedValue(context.Background(), "panic-wait", 5*time.Second, func(context.Context) (any, error) {
			close(started)
			<-release
			panic("boom")
		})
	}()
	<-started
	s.cacheMu.Lock()
	call := s.responseInflight["panic-wait"] // 直接持有同一个在途调用，确定性构造 waiter，无需 sleep
	s.cacheMu.Unlock()
	type waitResult struct {
		err   error
		fresh bool
	}
	waiterDone := make(chan waitResult, 1)
	go func() {
		_, err, fresh := s.waitResponseCacheCall(context.Background(), call)
		waiterDone <- waitResult{err: err, fresh: fresh}
	}()
	close(release)
	<-leaderDone
	select {
	case got := <-waiterDone:
		if got.err == nil || !got.fresh {
			t.Fatalf("panic 等待者应被唤醒并收到有效错误，got=%+v", got)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("panic 后等待者未被唤醒")
	}
}

// TestResponseCacheWaiterRechecksEpoch 已挂上的等待者唤醒后遇到代次变化，不得收到旧结果。
func TestResponseCacheWaiterRechecksEpoch(t *testing.T) {
	s := &Server{}
	call := &responseCacheCall{done: make(chan struct{}), epoch: s.responseCacheEpoch, data: "old"}
	s.invalidateResponseCache()
	close(call.done)
	v, err, fresh := s.waitResponseCacheCall(context.Background(), call)
	if fresh || v != nil || err != nil {
		t.Fatalf("失效调用唤醒后应返回 fresh=false，v=%v err=%v fresh=%v", v, err, fresh)
	}
}

func TestResponseCacheLoadIndependentOfCallerCancel(t *testing.T) {
	s := &Server{}
	firstCtx, cancel := context.WithCancel(context.Background())
	started, release := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = s.cachedValue(firstCtx, "cancel", 5*time.Second, func(loadCtx context.Context) (any, error) {
			if _, ok := loadCtx.Deadline(); !ok {
				return nil, fmt.Errorf("加载 context 必须有超时上限")
			}
			close(started)
			<-release
			if err := loadCtx.Err(); err != nil {
				return nil, err
			}
			return "ok", nil
		})
	}()
	<-started
	cancel()
	close(release)
	v, err := s.cachedValue(context.Background(), "cancel", 5*time.Second, func(context.Context) (any, error) { return "wrong", nil })
	if err != nil || v != "ok" {
		t.Fatalf("首个调用取消不应影响其他等待者，v=%v err=%v", v, err)
	}
}

// notifyWaitContext 在 cachedValue 进入等待 select 时发出确定信号，测试无需 sleep 猜测 waiter 已挂上。
type notifyWaitContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *notifyWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

// TestCachedValueWaiterRetriesEndToEnd 真实 waiter 挂上旧 single-flight → 写后失效 → 旧加载结束 → waiter 按当前代次用新 loader 成功。
func TestCachedValueWaiterRetriesEndToEnd(t *testing.T) {
	s := &Server{}
	started, release := make(chan struct{}), make(chan struct{})
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = s.cachedValue(context.Background(), "retry", 5*time.Second, func(context.Context) (any, error) {
			close(started)
			<-release
			return "old", nil
		})
	}()
	<-started

	waiterCtx := &notifyWaitContext{Context: context.Background(), waiting: make(chan struct{})}
	type result struct {
		v   any
		err error
	}
	waiterDone := make(chan result, 1)
	go func() {
		v, err := s.cachedValue(waiterCtx, "retry", 5*time.Second, func(context.Context) (any, error) { return "new", nil })
		waiterDone <- result{v: v, err: err}
	}()
	<-waiterCtx.waiting // 确定 waiter 已挂在旧调用上
	s.invalidateResponseCache()
	close(release)
	<-leaderDone

	select {
	case got := <-waiterDone:
		if got.err != nil || got.v != "new" {
			t.Fatalf("waiter 应重试并得到新值，v=%v err=%v", got.v, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter 未在旧调用结束后完成重试")
	}
}
