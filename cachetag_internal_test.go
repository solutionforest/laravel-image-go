package image

import (
	"strings"
	"testing"
)

func TestCacheTagValueIsDeterministic(t *testing.T) {
	first := cacheTagValue("photos/hero.jpg")
	second := cacheTagValue("photos/hero.jpg")
	if first != second {
		t.Fatalf("cache tag not deterministic: %q vs %q", first, second)
	}
	if !strings.HasPrefix(first, "img,img:") {
		t.Fatalf("unexpected cache tag format %q", first)
	}
	if other := cacheTagValue("photos/other.jpg"); other == first {
		t.Fatalf("distinct paths must have distinct tags: %q", other)
	}
}

func TestResponseEmitsCacheTags(t *testing.T) {
	m := New(func(cfg *Config) { cfg.CacheTags = true })
	ok := m.buildResponse([]byte{1, 2, 3}, PNG, `W/"x"`, false, false, 10, cacheTagValue("photos/hero.jpg"))
	if got := ok.Header.Get("Cache-Tag"); !strings.HasPrefix(got, "img,img:") {
		t.Fatalf("missing Cache-Tag header, got %q", got)
	}
	if got := ok.Header.Get("Surrogate-Key"); !strings.HasPrefix(got, "img,img:") {
		t.Fatalf("missing Surrogate-Key header, got %q", got)
	}
	notModified := m.notModifiedResponse(`W/"x"`, false, false, 10, cacheTagValue("photos/hero.jpg"))
	if notModified.Header.Get("Cache-Tag") == "" {
		t.Fatal("304 response must carry Cache-Tag")
	}
}
