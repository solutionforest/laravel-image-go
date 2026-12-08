package image

import (
	"container/list"
	"sync"
	"time"
)

// lruCache is a byte-bounded in-memory LRU for encoded derivatives. It is optional and disabled
// unless IMAGE_MEMORY_CACHE_BYTES is set.
type lruCache struct {
	mu    sync.Mutex
	limit int64
	size  int64
	ll    *list.List
	items map[string]*list.Element
}

type lruEntry struct {
	key  string
	data []byte
}

func newLRU(limit int64) *lruCache {
	return &lruCache{
		limit: limit,
		ll:    list.New(),
		items: make(map[string]*list.Element),
	}
}

// get returns the cached bytes for key, marking it most-recently-used.
func (c *lruCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, found := c.items[key]
	if !found {
		return nil, false
	}
	entry, ok := elem.Value.(*lruEntry)
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(elem)
	return entry.data, true
}

// put stores data under key, evicting least-recently-used entries until it fits.
func (c *lruCache) put(key string, data []byte) {
	if int64(len(data)) > c.limit {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, found := c.items[key]; found {
		c.ll.MoveToFront(elem)
		if entry, ok := elem.Value.(*lruEntry); ok {
			c.size += int64(len(data)) - int64(len(entry.data))
			entry.data = data
		}
	} else {
		elem := c.ll.PushFront(&lruEntry{key: key, data: data})
		c.items[key] = elem
		c.size += int64(len(data))
	}
	for c.size > c.limit {
		back := c.ll.Back()
		if back == nil {
			break
		}
		entry, ok := back.Value.(*lruEntry)
		c.ll.Remove(back)
		if !ok {
			continue
		}
		delete(c.items, entry.key)
		c.size -= int64(len(entry.data))
	}
}

// clear drops every cached derivative.
func (c *lruCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	c.items = make(map[string]*list.Element)
	c.size = 0
}

type metaEntry struct {
	size     int64
	modified int64
	expires  time.Time
}

// metaCache caches source (size, last-modified) to avoid two storage round-trips per request.
type metaCache struct {
	mu  sync.Mutex
	ttl time.Duration
	m   map[string]metaEntry
}

func newMetaCache(ttl time.Duration) *metaCache {
	return &metaCache{ttl: ttl, m: make(map[string]metaEntry)}
}

func (c *metaCache) get(key string) (size, modified int64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, found := c.m[key]
	if !found || time.Now().After(entry.expires) {
		return 0, 0, false
	}
	return entry.size, entry.modified, true
}

func (c *metaCache) put(key string, size, modified int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Bound the map so a flood of distinct paths cannot grow it without limit.
	if len(c.m) > 4096 {
		c.m = make(map[string]metaEntry)
	}
	c.m[key] = metaEntry{size: size, modified: modified, expires: time.Now().Add(c.ttl)}
}

// clear drops every cached metadata entry.
func (c *metaCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m = make(map[string]metaEntry)
}
