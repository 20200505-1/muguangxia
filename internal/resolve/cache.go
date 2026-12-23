package resolve

import (
	"sync"
	"time"

	"zhangping/internal/catalog"
)

// Cache remembers resolved media addresses for a short while. Sites hand out
// addresses that stay valid for minutes, and the same episode is resolved
// again whenever playback restarts, a line is retried or the user walks back
// through history — none of that should pay the full resolution cost again.
type Cache struct {
	TTL   time.Duration
	Limit int

	mu      sync.Mutex
	entries map[string]cacheEntry
	order   []string
}

type cacheEntry struct {
	play catalog.Playback
	at   time.Time
}

const (
	defaultCacheTTL   = 10 * time.Minute
	defaultCacheLimit = 48
)

// Get returns a cached resolution for the same play request.
func (c *Cache) Get(play catalog.Playback) (catalog.Playback, bool) {
	key := cacheKey(play)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return catalog.Playback{}, false
	}
	if time.Since(entry.at) > c.ttl() {
		delete(c.entries, key)
		c.dropKey(key)
		return catalog.Playback{}, false
	}
	return clonePlayback(entry.play), true
}

// Put stores a resolution, dropping the oldest entries beyond the limit.
func (c *Cache) Put(play catalog.Playback, resolved catalog.Playback) {
	if resolved.URL == "" {
		return
	}
	key := cacheKey(play)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	if _, exists := c.entries[key]; !exists {
		c.order = append(c.order, key)
	}
	c.entries[key] = cacheEntry{play: clonePlayback(resolved), at: time.Now()}
	for len(c.order) > c.limit() {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
}

func (c *Cache) ttl() time.Duration {
	if c.TTL > 0 {
		return c.TTL
	}
	return defaultCacheTTL
}

func (c *Cache) limit() int {
	if c.Limit > 0 {
		return c.Limit
	}
	return defaultCacheLimit
}

func (c *Cache) dropKey(key string) {
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}

// cacheKey identifies one playback request: the address plus the flags that
// decide whether it may be used as-is.
func cacheKey(play catalog.Playback) string {
	key := play.URL + "\x00" + play.PlayURL
	if play.Parse {
		key += "\x00parse"
	}
	if play.JX {
		key += "\x00jx"
	}
	return key
}

func clonePlayback(play catalog.Playback) catalog.Playback {
	if len(play.Headers) > 0 {
		headers := make(map[string]string, len(play.Headers))
		for k, v := range play.Headers {
			headers[k] = v
		}
		play.Headers = headers
	}
	return play
}