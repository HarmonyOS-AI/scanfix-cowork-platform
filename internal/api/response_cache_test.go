package api

import (
	"context"
	"sync"
	"testing"
	"time"

	"scanfix/internal/store"
)

// TestCachedValue 短缓存复用、并发 single-flight、主动失效；scope key 与 IDs 顺序无关且空集≠全量。
func TestCachedValue(t *testing.T) {
	s := &Server{}
	ctx := context.Background()
	calls := 0
	load := func(context.Context) (any, error) { calls++; return calls, nil }
	for i := 0; i < 2; i++ {
		v, err := s.cachedValue(ctx, "k", 5*time.Second, load)
		if err != nil || v != 1 {
			t.Fatalf("缓存读取 v=%v err=%v，期望 1", v, err)
		}
	}
	if calls != 1 {
		t.Fatalf("短窗口内应只加载一次，实际 %d", calls)
	}
	s.invalidateResponseCache()
	if _, err := s.cachedValue(ctx, "k", 5*time.Second, load); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("失效后应重新加载，calls=%d", calls)
	}

	// 冷缓存并发只执行一轮加载。
	key := "concurrent"
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := s.cachedValue(ctx, key, 5*time.Second, func(context.Context) (any, error) {
				calls++
				time.Sleep(20 * time.Millisecond)
				return calls, nil
			})
			if err != nil || v == nil {
				t.Errorf("并发缓存 v=%v err=%v", v, err)
			}
		}()
	}
	wg.Wait()
	if calls != 3 {
		t.Fatalf("并发冷缓存应只新增一次加载，calls=%d", calls)
	}

	a := scopeCacheKey(store.LibScope{Scoped: true, IDs: []string{"b", "a"}})
	b := scopeCacheKey(store.LibScope{Scoped: true, IDs: []string{"a", "b"}})
	if a != b {
		t.Fatal("相同库集合不同顺序应生成相同 key")
	}
	if scopeCacheKey(store.LibScope{}) == scopeCacheKey(store.LibScope{Scoped: true}) {
		t.Fatal("无过滤与空集必须使用不同 key")
	}
}

// TestCachedValueInvalidateInflight 旧计算进行中失效后，新请求不得等待/复用旧结果，旧结果也不得重新落缓存。
func TestCachedValueInvalidateInflight(t *testing.T) {
	s := &Server{}
	ctx := context.Background()
	started := make(chan struct{})
	release := make(chan struct{})
	oldDone := make(chan struct{})
	go func() {
		defer close(oldDone)
		_, _ = s.cachedValue(ctx, "k", 5*time.Second, func(context.Context) (any, error) {
			close(started)
			<-release
			return "old", nil
		})
	}()
	<-started
	s.invalidateResponseCache()

	newDone := make(chan any, 1)
	go func() {
		v, _ := s.cachedValue(ctx, "k", 5*time.Second, func(context.Context) (any, error) { return "new", nil })
		newDone <- v
	}()
	select {
	case v := <-newDone:
		if v != "new" {
			t.Fatalf("失效后新请求得到旧结果 %v", v)
		}
	case <-time.After(100 * time.Millisecond):
		close(release)
		<-oldDone
		t.Fatal("失效后新请求仍在等待旧计算")
	}
	close(release)
	<-oldDone
}
