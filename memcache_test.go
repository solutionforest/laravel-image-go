package image

import (
	"testing"
	"time"
)

func TestLRUEvictsLeastRecentlyUsedByBytes(t *testing.T) {
	c := newLRU(10)
	c.put("a", make([]byte, 4))
	c.put("b", make([]byte, 4))
	c.put("c", make([]byte, 4)) // total 12 > 10, evicts "a"

	if _, ok := c.get("a"); ok {
		t.Fatal("expected a to be evicted")
	}
	if _, ok := c.get("b"); !ok {
		t.Fatal("expected b to remain")
	}
	if _, ok := c.get("c"); !ok {
		t.Fatal("expected c to remain")
	}
}

func TestLRUGetRefreshesRecency(t *testing.T) {
	c := newLRU(10)
	c.put("a", make([]byte, 4))
	c.put("b", make([]byte, 4))
	_, _ = c.get("a")           // a is now most-recently-used
	c.put("c", make([]byte, 4)) // evicts b, not a

	if _, ok := c.get("b"); ok {
		t.Fatal("expected b to be evicted")
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("expected a to survive")
	}
}

func TestLRUSkipsOversizeValues(t *testing.T) {
	c := newLRU(8)
	c.put("big", make([]byte, 9))
	if _, ok := c.get("big"); ok {
		t.Fatal("oversize value should not be cached")
	}
}

func TestMetaCacheExpires(t *testing.T) {
	c := newMetaCache(time.Millisecond)
	c.put("k", 12, 34)
	if size, mod, ok := c.get("k"); !ok || size != 12 || mod != 34 {
		t.Fatalf("get = %d,%d,%v", size, mod, ok)
	}
	time.Sleep(3 * time.Millisecond)
	if _, _, ok := c.get("k"); ok {
		t.Fatal("expected entry to expire")
	}
}

func BenchmarkMemoryCacheHit(b *testing.B) {
	c := newLRU(64 << 20)
	derivative := make([]byte, 30<<10) // ~30 KB encoded image
	c.put("photos/hero.jpg/abc.webp", derivative)
	b.ReportAllocs()
	b.SetBytes(int64(len(derivative)))
	b.ResetTimer()
	for range b.N {
		if _, ok := c.get("photos/hero.jpg/abc.webp"); !ok {
			b.Fatal("expected hit")
		}
	}
}
