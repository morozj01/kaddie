package authn

import (
	"sync"
	"time"
)

const maxCacheEntries = 10000

type cacheEntry[V any] struct {
	v       V
	expires time.Time
}

// ttlCache holds entries until their own expiry. When full it drops expired
// entries, then everything, so memory stays bounded under a flood of distinct
// keys.
type ttlCache[V any] struct {
	mu sync.Mutex
	m  map[[32]byte]cacheEntry[V]
}

func (c *ttlCache[V]) get(k [32]byte, now time.Time) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || !now.Before(e.expires) {
		delete(c.m, k)
		var zero V
		return zero, false
	}
	return e.v, true
}

func (c *ttlCache[V]) put(k [32]byte, v V, ttl time.Duration, now time.Time) {
	if ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[[32]byte]cacheEntry[V]{}
	}
	if len(c.m) >= maxCacheEntries {
		for key, e := range c.m {
			if !now.Before(e.expires) {
				delete(c.m, key)
			}
		}
		if len(c.m) >= maxCacheEntries {
			clear(c.m)
		}
	}
	c.m[k] = cacheEntry[V]{v: v, expires: now.Add(ttl)}
}
