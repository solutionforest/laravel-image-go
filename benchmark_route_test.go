package image_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/storage"

	image "github.com/solutionforest/laravel-image-go"
)

// benchAppKey is a fixed 32-byte HMAC key so every benchmark signs the same way in a run.
const benchAppKey = "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

// benchRouteApp builds a Laravel app with the image package mounted, seeds src at
// photos/hero.jpg on the local disk, and returns the app, its request context, and a
// signed URL for a 400x400 cover to JPEG q82.
func benchRouteApp(b *testing.B, memBytes int64, srcName string, src []byte, transform image.Transform) (*laravel.App, context.Context, string) {
	b.Helper()
	b.Chdir(b.TempDir())

	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 4000
		cfg.MaxPixels = 30_000_000
		cfg.MemCacheBytes = memBytes
	})
	app, err := laravel.New(laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_KEY":         benchAppKey,
			"FILESYSTEM_DISK": "local",
		}),
		Packages: []laravel.Package{imgPkg},
	})
	if err != nil {
		b.Fatalf("laravel.New: %v", err)
	}
	b.Cleanup(func() { _ = app.Close() })

	ctx := app.Context(context.Background())
	if putErr := storage.From(ctx).Put(ctx, srcName, src); putErr != nil {
		b.Fatalf("put source: %v", putErr)
	}
	u, err := image.URL(ctx, srcName, transform)
	if err != nil {
		b.Fatalf("URL: %v", err)
	}
	return app, ctx, u
}

// serve issues one GET through the full route (middleware, HMAC verify, cache lookup,
// response) and fails the benchmark unless it returns 200.
func serve(b *testing.B, app *laravel.App, ctx context.Context, u string) int {
	b.Helper()
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+u, nil))
	if rec.Code != http.StatusOK {
		b.Fatalf("GET %s = %d", u, rec.Code)
	}
	return rec.Body.Len()
}

// BenchmarkRouteCacheHitDisk is a warm /img request with IMAGE_MEMORY_CACHE_BYTES=0: the
// derivative is read back from the cache disk (plus a source stat) on every hit.
func BenchmarkRouteCacheHitDisk(b *testing.B) {
	app, ctx, u := benchRouteApp(b, 0, "photos/hero.jpg", syntheticJPEG(b),
		image.NewTransform().Width(400).Height(400).Fit(image.FitCover).Format(image.JPEG).Quality(82))
	benchSink = serve(b, app, ctx, u) // warm the cache disk
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		benchSink = serve(b, app, ctx, u)
	}
}

// BenchmarkRouteCacheHitMemory is the same warm /img request with the in-memory LRU
// enabled: after the first fill, the derivative is served from memory and no storage
// round-trip happens at all.
func BenchmarkRouteCacheHitMemory(b *testing.B) {
	app, ctx, u := benchRouteApp(b, 4<<20, "photos/hero.jpg", syntheticJPEG(b),
		image.NewTransform().Width(400).Height(400).Fit(image.FitCover).Format(image.JPEG).Quality(82))
	benchSink = serve(b, app, ctx, u) // fill LRU + cache disk
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		benchSink = serve(b, app, ctx, u)
	}
}

// dropCache removes every cached derivative so the next request is a cold cache miss.
// It runs outside the timer.
func dropCache(b *testing.B, ctx context.Context) {
	b.Helper()
	b.StopTimer()
	if err := storage.From(ctx).DeleteDirectory(ctx, ".image-cache"); err != nil {
		b.Fatalf("drop cache: %v", err)
	}
	b.StartTimer()
}

// BenchmarkAnimatedGIFPassthrough is the AHL-702 default for an identity transform on an
// animated source: the container is served as-is (metadata filtered), never decoded. The
// memory LRU is off and the cache disk is cleared before every request, so each iteration
// takes the cold pass-through path instead of a cache hit.
func BenchmarkAnimatedGIFPassthrough(b *testing.B) {
	app, ctx, u := benchRouteApp(b, 0, "anim/sticker.gif", makeRouteAnimatedGIF(10, 800, 600),
		image.NewTransform())
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dropCache(b, ctx)
		benchSink = serve(b, app, ctx, u)
	}
}

// BenchmarkAnimatedGIFFirstFrameResize is the anim=first path: detect the container, decode
// the first frame only, cover 200x200, and re-encode as a static GIF. Like the pass-through
// benchmark, every iteration is a cold cache miss.
func BenchmarkAnimatedGIFFirstFrameResize(b *testing.B) {
	app, ctx, u := benchRouteApp(b, 0, "anim/sticker.gif", makeRouteAnimatedGIF(10, 800, 600),
		image.NewTransform().Width(200).Height(200).Fit(image.FitCover).FirstFrame().Format(image.GIF).Quality(82))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		dropCache(b, ctx)
		benchSink = serve(b, app, ctx, u)
	}
}
