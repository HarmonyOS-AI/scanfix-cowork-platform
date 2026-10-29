package api

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"scanfix/internal/store"
)

// 统计类接口 5 秒短缓存：只缓存只读结果，业务写后统一失效；后台直写最多延迟 5 秒。
const statsCacheTTL = 5 * time.Second
const responseCacheMax = 128
const statsCacheLoadTimeout = 10 * time.Second

var errResponseCacheLoad = errors.New("统计计算失败")

type responseCacheEntry struct {
	at   time.Time
	data any
}

type responseCacheCall struct {
	done  chan struct{}
	epoch uint64
	data  any
	err   error
}

// scopeCacheKey 可见范围缓存键：IDs 排序保证集合语义；无过滤与 scoped 空集严格区分。
func scopeCacheKey(sc store.LibScope) string {
	ids := append([]string(nil), sc.IDs...)
	sort.Strings(ids)
	if sc.Scoped {
		return "scoped:" + strings.Join(ids, ",")
	}
	return "all"
}

// pruneResponseCacheLocked 清理过期项并为新项腾位；调用方必须持有 cacheMu。
// 容量有限，直接找最旧项即可，无需引入 LRU 或后台 goroutine。
func (s *Server) pruneResponseCacheLocked(now time.Time, ttl time.Duration) {
	for key, hit := range s.responseCache {
		if now.Sub(hit.at) >= ttl {
			delete(s.responseCache, key)
		}
	}
	for len(s.responseCache) >= responseCacheMax {
		oldestKey := ""
		var oldest time.Time
		for key, hit := range s.responseCache {
			if oldestKey == "" || hit.at.Before(oldest) {
				oldestKey, oldest = key, hit.at
			}
		}
		delete(s.responseCache, oldestKey)
	}
}

// waitResponseCacheCall 等待在途调用；唤醒后必须复查代次，写后旧结果不能返回给已挂上的等待者。
// fresh=false 表示调用已过期，调用方应按当前代次重新加载/等待。
func (s *Server) waitResponseCacheCall(ctx context.Context, call *responseCacheCall) (data any, err error, fresh bool) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err(), false
	case <-call.done:
		s.cacheMu.Lock()
		defer s.cacheMu.Unlock()
		if call.epoch != s.responseCacheEpoch {
			return nil, nil, false
		}
		return call.data, call.err, true
	}
}

// cachedValue 按 key 复用短期只读结果，并对同一 key 的冷缓存并发做 single-flight。
// 失效代次变化后，旧计算不得再被等待或写回缓存；加载与首个客户端取消隔离且有超时上限。
func (s *Server) cachedValue(ctx context.Context, key string, ttl time.Duration, load func(context.Context) (any, error)) (data any, err error) {
	for {
		s.cacheMu.Lock()
		if hit, ok := s.responseCache[key]; ok && time.Since(hit.at) < ttl {
			data := hit.data
			s.cacheMu.Unlock()
			return data, nil
		}
		if call, ok := s.responseInflight[key]; ok && call.epoch == s.responseCacheEpoch {
			s.cacheMu.Unlock()
			data, err, fresh := s.waitResponseCacheCall(ctx, call)
			if fresh || err != nil {
				return data, err
			}
			continue
		}
		if s.responseInflight == nil {
			s.responseInflight = map[string]*responseCacheCall{}
		}
		call := &responseCacheCall{done: make(chan struct{}), epoch: s.responseCacheEpoch}
		s.responseInflight[key] = call
		s.cacheMu.Unlock()

		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), statsCacheLoadTimeout)
		defer cancel()
		defer func() {
			r := recover()
			s.cacheMu.Lock()
			if r != nil {
				call.err = errResponseCacheLoad
			} else {
				call.data, call.err = data, err
				if err == nil && call.epoch == s.responseCacheEpoch {
					if s.responseCache == nil {
						s.responseCache = map[string]responseCacheEntry{}
					}
					s.pruneResponseCacheLocked(time.Now(), ttl)
					s.responseCache[key] = responseCacheEntry{at: time.Now(), data: data}
				}
			}
			if s.responseInflight[key] == call { // 失效后的新调用可能已替换槽位，不能误删
				delete(s.responseInflight, key)
			}
			close(call.done)
			s.cacheMu.Unlock()
			if r != nil {
				panic(r)
			}
		}()
		data, err = load(loadCtx)
		return data, err
	}
}

// invalidateResponseCache 任意业务写后清空统计缓存并推进代次，避免新增操作漏接失效规则。
func (s *Server) invalidateResponseCache() {
	s.cacheMu.Lock()
	s.responseCacheEpoch++
	s.responseCache = nil
	s.cacheMu.Unlock()
}
