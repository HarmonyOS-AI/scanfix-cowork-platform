package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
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

	t.Run("stale-if-error 与写失效边界", func(t *testing.T) {
		ageEntry := func(key string) { // 直接把缓存服务时间改老，不靠 sleep 制造过期
			s.cacheMu.Lock()
			e := s.responseCache[key]
			e.at = time.Now().Add(-time.Hour)
			s.responseCache[key] = e
			s.cacheMu.Unlock()
		}

		// 冷缓存无旧值时失败必须透传错误，不能伪造成功
		if v, err := s.cachedValue(ctx, "stale-cold", time.Minute, func(context.Context) (any, error) {
			return nil, errors.New("db slow")
		}); err == nil || v != nil {
			t.Fatalf("无旧值冷缓存失败应返回错误，got v=%v err=%v", v, err)
		}

		// 过期重算失败返回旧值并刷新服务时间（TTL 内后续请求直接命中缓存，不连续重算）
		ttl := 5 * time.Second
		loadCalls := 0
		if _, err := s.cachedValue(ctx, "stale-hit", ttl, func(context.Context) (any, error) { return "v1", nil }); err != nil {
			t.Fatal(err)
		}
		ageEntry("stale-hit")
		v, err := s.cachedValue(ctx, "stale-hit", ttl, func(context.Context) (any, error) {
			loadCalls++
			return nil, context.DeadlineExceeded
		})
		if err != nil || v != "v1" || loadCalls != 1 {
			t.Fatalf("过期重算超时降级旧值不符: v=%v err=%v loadCalls=%d", v, err, loadCalls)
		}
		if v, err = s.cachedValue(ctx, "stale-hit", ttl, func(context.Context) (any, error) {
			loadCalls++
			return "should-not-run", nil
		}); err != nil || v != "v1" || loadCalls != 1 {
			t.Fatalf("兜底命中后 TTL 内应直接命中缓存: v=%v err=%v loadCalls=%d", v, err, loadCalls)
		}

		// 并发 followers 共享同一次重算失败的旧值结果：即使个别 goroutine 晚调度到兜底落缓存后，也在 5s TTL 内直接命中，load 恒为 1
		if _, err := s.cachedValue(ctx, "stale-conc", ttl, func(context.Context) (any, error) { return "cv1", nil }); err != nil {
			t.Fatal(err)
		}
		ageEntry("stale-conc")
		var concRuns atomic.Int32
		var wg2 sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg2.Add(1)
			go func() {
				defer wg2.Done()
				<-start
				v, err := s.cachedValue(ctx, "stale-conc", ttl, func(context.Context) (any, error) {
					concRuns.Add(1)
					time.Sleep(20 * time.Millisecond)
					return nil, errors.New("boom")
				})
				if err != nil || v != "cv1" {
					t.Errorf("并发等待者应拿到旧值: v=%v err=%v", v, err)
				}
			}()
		}
		close(start)
		wg2.Wait()
		if concRuns.Load() != 1 {
			t.Fatalf("并发重算应 single-flight，实际执行 %d 次", concRuns.Load())
		}

		// 超过最大陈旧时长（5min）的原始旧值不再兜底，错误正常返回
		if _, err := s.cachedValue(ctx, "stale-too-old", ttl, func(context.Context) (any, error) { return "ancient", nil }); err != nil {
			t.Fatal(err)
		}
		s.cacheMu.Lock()
		eOld := s.responseCache["stale-too-old"]
		eOld.at = time.Now().Add(-time.Hour)
		eOld.loadedAt = time.Now().Add(-2 * responseCacheMaxStale)
		s.responseCache["stale-too-old"] = eOld
		s.cacheMu.Unlock()
		if v, err := s.cachedValue(ctx, "stale-too-old", ttl, func(context.Context) (any, error) {
			return nil, errors.New("still failing")
		}); err == nil || v == "ancient" {
			t.Fatalf("超最大陈旧度的旧值不应继续兜底: v=%v err=%v", v, err)
		}

		// 重算期间发生业务写失效（代次推进、缓存清空），失败时不得返回或回填写前旧值
		if _, err := s.cachedValue(ctx, "stale-epoch", ttl, func(context.Context) (any, error) { return "pre-write", nil }); err != nil {
			t.Fatal(err)
		}
		ageEntry("stale-epoch")
		if v, err := s.cachedValue(ctx, "stale-epoch", ttl, func(context.Context) (any, error) {
			s.invalidateResponseCache()
			return nil, errors.New("fail after write")
		}); err == nil || v == "pre-write" {
			t.Fatalf("写失效后旧代次失败不得兜底写前数据: v=%v err=%v", v, err)
		}
	})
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
