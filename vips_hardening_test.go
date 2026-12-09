//go:build vips && cgo

package image

import (
	"os"
	"testing"

	"github.com/cshum/vipsgen/vips"
)

// TestMain starts libvips the way a host application that also uses vipsgen might: with the
// operation cache enabled and more worker threads. vips.Startup is a process-wide sync.Once, so
// the driver's own Startup call becomes a no-op and the hardening must still be enforced.
func TestMain(m *testing.M) {
	vips.Startup(&vips.Config{
		ConcurrencyLevel: 4,
		MaxCacheFiles:    10,
		MaxCacheMem:      50 << 20,
		MaxCacheSize:     100,
	})
	os.Exit(m.Run())
}

func TestVipsHardeningSurvivesHostStartup(t *testing.T) {
	_, err := NewVipsDriver()
	if err != nil {
		t.Fatal(err)
	}
	cacheBudget, concurrency := vipsHardeningState()
	if cacheBudget != 0 {
		t.Fatalf("libvips operation cache budget = %d, want 0 (cache disabled)", cacheBudget)
	}
	if concurrency != 1 {
		t.Fatalf("libvips concurrency = %d, want 1", concurrency)
	}
}
