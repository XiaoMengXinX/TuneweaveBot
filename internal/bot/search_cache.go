package bot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
)

const (
	// searchFetchLimit 是一次搜索取回的条数，等于 bot 最多会展示的结果数（/search 的全部页）。
	searchFetchLimit = searchMaxPage * searchPageSize
	// searchCacheTTL 是有结果的搜索的缓存时长。搜索结果变化很慢，缓存久一些可以减少触发音乐平台风控。
	searchCacheTTL = time.Hour
	// searchEmptyTTL 是没有结果的搜索的缓存时长。风控时平台可能返回空结果，缓存时间短一些，
	// 避免这个关键词长时间搜不到。
	searchEmptyTTL = 10 * time.Minute
	// searchCacheSize 是缓存的关键词数上限，超出时淘汰最早写入的。
	searchCacheSize = 256
)

// searchCache 按 (provider, 语言, 关键词) 缓存搜索结果。/search 翻页、面板搜索、关键词点歌、
// inline 搜索与歌词搜索都从这里取，同一关键词在有效期内只请求一次音乐平台。零值可用。
type searchCache struct {
	resultCache[searchCacheKey, []provider.TrackSummary]
	group singleflight.Group
}

type searchCacheKey struct {
	provider string
	keyword  string
	locale   string
}

type resultCache[K comparable, V any] struct {
	mu      sync.Mutex
	entries map[K]cacheEntry[V]
}

type cacheEntry[V any] struct {
	value   V
	at      time.Time
	expires time.Time
}

// searchCacheKeyOf 规范化 provider 与关键词；空 provider 视为默认 provider。
func (a *App) searchCacheKeyOf(providerName, keyword string) searchCacheKey {
	if providerName == "" {
		providerName = a.providers.DefaultName()
	}
	return searchCacheKey{provider: providerName, keyword: strings.Join(strings.Fields(keyword), " ")}
}

func (c *resultCache[K, V]) get(key K, now time.Time) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if ok && !now.Before(entry.expires) {
		delete(c.entries, key)
		var zero V
		return zero, false
	}
	return entry.value, ok
}

// put 写入结果，没有结果时按 searchEmptyTTL 缓存。
func (c *searchCache) put(key searchCacheKey, items []provider.TrackSummary, now time.Time) {
	ttl := searchCacheTTL
	if len(items) == 0 {
		ttl = searchEmptyTTL
	}
	c.store(key, items, now, ttl)
}

func (c *resultCache[K, V]) store(key K, value V, now time.Time, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[K]cacheEntry[V])
	}
	if len(c.entries) >= searchCacheSize {
		var oldest K
		var oldestAt time.Time
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				delete(c.entries, k)
			} else if oldestAt.IsZero() || e.at.Before(oldestAt) {
				oldest, oldestAt = k, e.at
			}
		}
		if len(c.entries) >= searchCacheSize {
			delete(c.entries, oldest)
		}
	}
	c.entries[key] = cacheEntry[V]{value: value, at: now, expires: now.Add(ttl)}
}

func (a *App) activeSearchKey(key searchCacheKey) searchCacheKey {
	if !a.auth.CanDownload(key.provider) {
		if dest := a.authFallback(key.provider); dest != "" {
			key.provider = dest
		}
	}
	return key
}

// cachedSearch 返回有效期内已缓存的结果，不发起请求。
func (a *App) cachedSearch(providerName, keyword string) ([]provider.TrackSummary, bool) {
	return a.searches.get(a.activeSearchKey(a.searchCacheKeyOf(providerName, keyword)), time.Now())
}

// searchTracks 返回关键词的前 searchFetchLimit 条结果，优先取缓存；并发的相同搜索只请求一次。
// 返回的切片与缓存共享，调用方不得修改。出错的搜索不缓存。
func (a *App) searchTracks(ctx context.Context, providerName, keyword string) ([]provider.TrackSummary, error) {
	key := a.searchCacheKeyOf(providerName, keyword)
	active := a.activeSearchKey(key)
	items, err := a.searchProvider(ctx, active)
	if active == key && errors.Is(err, provider.ErrAuthRequired) {
		if dest := a.authFallback(key.provider); dest != "" {
			return a.searchProvider(ctx, searchCacheKey{provider: dest, keyword: key.keyword})
		}
	}
	return items, err
}

func (a *App) searchProvider(ctx context.Context, key searchCacheKey) ([]provider.TrackSummary, error) {
	if items, ok := a.searches.get(key, time.Now()); ok {
		return items, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 共享搜索跟随 Bot 的任务生命周期，单个调用方离开不影响其他人。
	result, err, _ := a.searches.group.Do(key.provider+"\x00"+key.locale+"\x00"+key.keyword, func() (any, error) {
		if items, ok := a.searches.get(key, time.Now()); ok {
			return items, nil
		}
		version := a.loginVersion(key.provider)
		items, _, err := a.providers.SearchLocale(logging.InheritRequest(a.workCtx, ctx), key.provider, key.keyword, searchFetchLimit, 0, key.locale)
		if err != nil {
			if errors.Is(err, provider.ErrAuthRequired) {
				a.setLoginStatus(ctx, key.provider, false, version)
			}
			return nil, err
		}
		if len(items) > searchFetchLimit {
			items = slices.Clone(items[:searchFetchLimit])
		}
		a.searches.put(key, items, time.Now())
		return items, nil
	})
	if err != nil {
		return nil, err
	}
	return result.([]provider.TrackSummary), nil
}
