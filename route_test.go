package image_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/storage"

	image "github.com/solutionforest/laravel-image-go"
)

func TestSignedDynamicImageRouteEndToEnd(t *testing.T) {
	t.Chdir(t.TempDir())
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
	})

	app, err := laravel.New(laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_KEY":         "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			"APP_DEBUG":       "true",
			"FILESYSTEM_DISK": "local",
		}),
		Packages: []laravel.Package{imgPkg},
	})
	if err != nil {
		t.Fatalf("laravel.New: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })

	// Seed a 400x200 PNG on the local disk.
	seedPNG, err := image.NewCanvasWithColor(400, 200, image.RGB(50, 110, 210)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode seed: %v", err)
	}

	ctx := app.Context(context.Background())
	if putErr := storage.From(ctx).Put(ctx, "photos/hero.png", seedPNG); putErr != nil {
		t.Fatalf("put seed image: %v", putErr)
	}

	t1 := image.NewTransform().
		Width(120).
		Height(120).
		Fit(image.FitCover).
		Sharpen(15).
		Contrast(10).
		Filter(image.FilterWarm).
		Format(image.PNG)

	signedURL, err := image.URL(ctx, "photos/hero.png", t1)
	if err != nil {
		t.Fatalf("image.URL: %v", err)
	}

	// 1. Valid signed request transforms on the fly and caches derivative.
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+signedURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", signedURL, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "public") || !strings.Contains(cc, "immutable") {
		t.Fatalf("Cache-Control = %q", cc)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header")
	}
	decoded, err := image.FromBytes(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("decode response image: %v", err)
	}
	if w, h := decoded.Dimensions(); w != 120 || h != 120 {
		t.Fatalf("response dimensions = %dx%d, want 120x120", w, h)
	}

	// 2. Second request serves from disk cache with identical ETag.
	recHit := httptest.NewRecorder()
	app.ServeHTTP(recHit, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+signedURL, nil))
	if recHit.Code != http.StatusOK || recHit.Header().Get("ETag") != etag {
		t.Fatalf("cache hit status=%d etag=%q", recHit.Code, recHit.Header().Get("ETag"))
	}

	// 3. Conditional GET with matching weak ETag and wildcard `*` returns 304.
	for _, header := range []string{etag, "*"} {
		req304 := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+signedURL, nil)
		req304.Header.Set("If-None-Match", header)
		rec304 := httptest.NewRecorder()
		app.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("conditional GET (%q) = %d, want 304", header, rec304.Code)
		}
	}

	// 4. fm=auto negotiates WebP and emits Vary: Accept.
	autoURL, err := image.URL(ctx, "photos/hero.png", image.NewTransform().Width(80).AutoFormat())
	if err != nil {
		t.Fatalf("auto URL: %v", err)
	}
	reqWebP := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+autoURL, nil)
	reqWebP.Header.Set("Accept", "image/webp,image/png,*/*")
	recWebP := httptest.NewRecorder()
	app.ServeHTTP(recWebP, reqWebP)
	if recWebP.Code != http.StatusOK {
		t.Fatalf("auto WebP GET = %d: %s", recWebP.Code, recWebP.Body.String())
	}
	if ct := recWebP.Header().Get("Content-Type"); ct != "image/webp" {
		t.Fatalf("auto Content-Type = %q, want image/webp", ct)
	}
	if vary := recWebP.Header().Get("Vary"); vary != "Accept" {
		t.Fatalf("Vary = %q, want Accept", vary)
	}

	// 5. Concurrent singleflight requests to an uncached derivative all succeed cleanly.
	sfURL, err := image.URL(ctx, "photos/hero.png", image.NewTransform().Width(64).Height(64).Fit(image.FitContain).Format(image.PNG))
	if err != nil {
		t.Fatalf("sf URL: %v", err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			r := httptest.NewRecorder()
			app.ServeHTTP(r, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+sfURL, nil))
			if r.Code != http.StatusOK {
				t.Errorf("concurrent GET = %d", r.Code)
			}
		})
	}
	wg.Wait()

	// 6. Tampered or missing signature -> 403.
	rec403 := httptest.NewRecorder()
	app.ServeHTTP(rec403, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+signedURL+"0", nil))
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("tampered sig = %d, want 403", rec403.Code)
	}

	// 7. Unknown parameter or oversized dimension -> 400.
	rec400 := httptest.NewRecorder()
	app.ServeHTTP(rec400, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/img/photos/hero.png?foo=bar&s=00000000000000000000000000000000", nil))
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("unknown param = %d, want 400", rec400.Code)
	}
	oversizedURL, _ := image.URL(ctx, "photos/hero.png", image.NewTransform().Width(1500))
	recDim := httptest.NewRecorder()
	app.ServeHTTP(recDim, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+oversizedURL, nil))
	if recDim.Code != http.StatusBadRequest {
		t.Fatalf("oversized dimension = %d, want 400", recDim.Code)
	}

	// 8. Missing source image with valid signature -> 404.
	missingURL, _ := image.URL(ctx, "photos/missing.png", image.NewTransform().Width(50))
	rec404 := httptest.NewRecorder()
	app.ServeHTTP(rec404, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+missingURL, nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("missing image = %d, want 404", rec404.Code)
	}

	// 9. ClearCache removes cached derivatives for a single path and globally.
	mgr := image.From(ctx)
	if mgr.Config().MaxDimension != 1000 {
		t.Fatalf("Config().MaxDimension = %d", mgr.Config().MaxDimension)
	}
	if clearErr := mgr.ClearCache(ctx, "photos/hero.png"); clearErr != nil {
		t.Fatalf("ClearCache(path): %v", clearErr)
	}
	if clearErr := mgr.ClearCache(ctx, ""); clearErr != nil {
		t.Fatalf("ClearCache(all): %v", clearErr)
	}
	if clearErr := mgr.ClearCache(ctx, "../escape"); clearErr == nil {
		t.Fatal("expected ClearCache to reject traversal path")
	}
}

func TestStorageHelpersLoadAndPrivateCacheControl(t *testing.T) {
	t.Chdir(t.TempDir())
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.Private = true
	})

	app, err := laravel.New(laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_KEY":         "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			"FILESYSTEM_DISK": "local",
		}),
		Packages: []laravel.Package{imgPkg},
	})
	if err != nil {
		t.Fatalf("laravel.New: %v", err)
	}
	t.Cleanup(func() { _ = app.Close() })

	ctx := app.Context(context.Background())
	disk := storage.From(ctx)
	img := image.NewCanvasWithColor(60, 40, image.RGB(20, 180, 90)).ToPNG()

	storedHash, err := img.Store(ctx, disk, "uploads")
	if err != nil || !strings.HasPrefix(storedHash, "uploads/") || !strings.HasSuffix(storedHash, ".png") {
		t.Fatalf("Store = %q, %v", storedHash, err)
	}
	storedAs, err := img.StoreAs(ctx, disk, "uploads", "avatar.jpg")
	if err != nil || storedAs != "uploads/avatar.jpg" {
		t.Fatalf("StoreAs = %q, %v", storedAs, err)
	}
	pubHash, err := img.StorePublicly(ctx, disk, "avatars")
	if err != nil || !strings.HasPrefix(pubHash, "avatars/") {
		t.Fatalf("StorePublicly = %q, %v", pubHash, err)
	}
	pubAs, err := img.StorePubliclyAs(ctx, disk, "avatars", "hero.webp")
	if err != nil || pubAs != "avatars/hero.webp" {
		t.Fatalf("StorePubliclyAs = %q, %v", pubAs, err)
	}

	// FromStorage & Manager.Load roundtrip.
	loaded, err := image.FromStorage(ctx, disk, storedHash)
	if err != nil || loaded.Width() != 60 || loaded.Height() != 40 {
		t.Fatalf("FromStorage = %v, %v", loaded, err)
	}
	mgrLoaded, err := image.From(ctx).Load(ctx, nil, storedHash)
	if err != nil || mgrLoaded.Width() != 60 {
		t.Fatalf("Manager.Load = %v, %v", mgrLoaded, err)
	}

	// Private Cache-Control header check.
	signedURL, err := image.URL(ctx, storedHash, image.NewTransform().Width(30))
	if err != nil {
		t.Fatalf("image.URL: %v", err)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+signedURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("private GET = %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=31536000" {
		t.Fatalf("private Cache-Control = %q", cc)
	}

	// Nil upload guard.
	if _, upErr := image.FromUpload(nil); upErr == nil {
		t.Fatal("expected error for nil FromUpload")
	}
	if _, upErr := image.From(ctx).Upload(nil); upErr == nil {
		t.Fatal("expected error for nil Manager.Upload")
	}
}
