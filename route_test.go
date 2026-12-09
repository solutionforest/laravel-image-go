package image_test

import (
	"bytes"
	"context"
	"fmt"
	stdimage "image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/storage"

	"github.com/gen2brain/webp"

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

	// 4b. fm=auto prefers AVIF over WebP, matching the Rust sibling.
	reqAVIF := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+autoURL, nil)
	reqAVIF.Header.Set("Accept", "image/avif,image/webp,*/*")
	recAVIF := httptest.NewRecorder()
	app.ServeHTTP(recAVIF, reqAVIF)
	if recAVIF.Code != http.StatusOK {
		t.Fatalf("auto AVIF GET = %d: %s", recAVIF.Code, recAVIF.Body.String())
	}
	if ct := recAVIF.Header().Get("Content-Type"); ct != "image/avif" {
		t.Fatalf("auto AVIF Content-Type = %q, want image/avif", ct)
	}
	if _, decErr := image.FromReader(bytes.NewReader(recAVIF.Body.Bytes())); decErr != nil {
		t.Fatalf("negotiated AVIF did not decode: %v", decErr)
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

func TestExpiryPresetsCacheEquivalenceAndPresetsOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	const key = "solutionforest-go-test-key-32bytes"
	presets := image.Presets{"thumb": "w=120&h=120&fit=cover&fm=png"}

	build := func(presetsOnly bool) *laravel.App {
		t.Helper()
		pkg := image.New(func(cfg *image.Config) {
			cfg.SignKey = key
			cfg.MaxDimension = 1000
			cfg.MaxPixels = 1_000_000
			cfg.Presets = presets
			cfg.PresetsOnly = presetsOnly
		})
		app, err := laravel.New(laravel.Options{
			Env: config.NewEnv(map[string]string{
				"APP_KEY":         "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
				"APP_DEBUG":       "true",
				"FILESYSTEM_DISK": "local",
			}),
			Packages: []laravel.Package{pkg},
		})
		if err != nil {
			t.Fatalf("laravel.New: %v", err)
		}
		t.Cleanup(func() { _ = app.Close() })
		return app
	}

	app := build(false)
	ctx := app.Context(context.Background())
	seedPNG, err := image.NewCanvasWithColor(400, 200, image.RGB(90, 40, 200)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode seed: %v", err)
	}
	if putErr := storage.From(ctx).Put(ctx, "photos/hero.png", seedPNG); putErr != nil {
		t.Fatalf("put seed: %v", putErr)
	}

	get := func(a *laravel.App, url string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+url, nil))
		return rec
	}

	now := time.Now().Unix()
	base := image.NewTransform().Width(120).Height(120).Fit(image.FitCover).Format(image.PNG)

	expired, _ := image.SignedURLUntil("/img", key, "photos/hero.png", base, now-60)
	if rec := get(app, expired); rec.Code != http.StatusForbidden {
		t.Fatalf("expired URL = %d, want 403", rec.Code)
	}

	future := now + 3600
	valid, _ := image.SignedURLUntil("/img", key, "photos/hero.png", base, future)
	tampered := strings.Replace(valid, fmt.Sprintf("exp=%d", future), fmt.Sprintf("exp=%d", future+3600), 1)
	if rec := get(app, tampered); rec.Code != http.StatusForbidden {
		t.Fatalf("tampered exp = %d, want 403", rec.Code)
	}

	recValid := get(app, valid)
	if recValid.Code != http.StatusOK {
		t.Fatalf("valid expiring URL = %d: %s", recValid.Code, recValid.Body.String())
	}
	cc := recValid.Header().Get("Cache-Control")
	_, after, _ := strings.Cut(cc, "max-age=")
	maxAge, _, _ := strings.Cut(after, ",")
	if age, _ := strconv.Atoi(maxAge); int64(age) > 3600 {
		t.Fatalf("Cache-Control max-age %d must not run past exp", age)
	}

	mgr := image.From(ctx)
	presetURL, err := mgr.PresetURL("photos/hero.png", "thumb", image.NewTransform())
	if err != nil {
		t.Fatalf("PresetURL: %v", err)
	}
	explicitURL, err := image.URL(ctx, "photos/hero.png", base)
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	recPreset := get(app, presetURL)
	recExplicit := get(app, explicitURL)
	if recPreset.Code != http.StatusOK || recExplicit.Code != http.StatusOK {
		t.Fatalf("preset=%d explicit=%d", recPreset.Code, recExplicit.Code)
	}
	if recPreset.Header().Get("ETag") != recExplicit.Header().Get("ETag") {
		t.Fatalf("preset ETag %q != explicit ETag %q", recPreset.Header().Get("ETag"), recExplicit.Header().Get("ETag"))
	}
	cacheKey := strings.TrimSuffix(strings.TrimPrefix(recPreset.Header().Get("ETag"), `W/"`), `"`)
	if _, getErr := storage.From(ctx).Get(ctx, ".image-cache/photos/hero.png/"+cacheKey+".png"); getErr != nil {
		t.Fatalf("preset-populated cache file missing: %v", getErr)
	}

	// Unknown preset -> 400.
	if rec := get(app, "/img/photos/hero.png?p=nope&s=00000000000000000000000000000000"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown preset = %d, want 400", rec.Code)
	}

	// srcset helpers.
	srcset, err := mgr.Srcset("photos/hero.png", base, nil)
	if err != nil || !strings.Contains(srcset, " 320w") || !strings.Contains(srcset, " 1280w") {
		t.Fatalf("Srcset = %q, %v", srcset, err)
	}
	srcsetDPR, err := mgr.SrcsetDPR("photos/hero.png", base, []int{1, 2, 3})
	if err != nil || !strings.Contains(srcsetDPR, " 1x") || !strings.Contains(srcsetDPR, " 3x") {
		t.Fatalf("SrcsetDPR = %q, %v", srcsetDPR, err)
	}

	// Presets-only mode accepts a preset but rejects raw visual params -> 400.
	strict := build(true)
	strictCtx := strict.Context(context.Background())
	strictMgr := image.From(strictCtx)
	strictPreset, err := strictMgr.PresetURL("photos/hero.png", "thumb", image.NewTransform())
	if err != nil {
		t.Fatalf("strict PresetURL: %v", err)
	}
	if rec := get(strict, strictPreset); rec.Code != http.StatusOK {
		t.Fatalf("presets-only preset URL = %d", rec.Code)
	}
	if rec := get(strict, "/img/photos/hero.png?p=thumb&w=300&s=00000000000000000000000000000000"); rec.Code != http.StatusBadRequest {
		t.Fatalf("presets-only raw param = %d, want 400", rec.Code)
	}
	if rec := get(strict, "/img/photos/hero.png?w=300&s=00000000000000000000000000000000"); rec.Code != http.StatusBadRequest {
		t.Fatalf("presets-only no-preset = %d, want 400", rec.Code)
	}
}

func TestValidatePresetsRejectsUnsafeDefinitions(t *testing.T) {
	t.Parallel()
	cases := map[string]image.Presets{
		"exp in preset":     {"thumb": "w=100&exp=4102444800"},
		"signature":         {"thumb": "w=100&s=abc"},
		"nested":            {"a": "p=b", "b": "w=1"},
		"unsafe name":       {"th umb": "w=100"},
		"name with amp":     {"a&w=9": "w=100"},
		"duplicate param":   {"thumb": "w=100&w=200"},
		"unknown parameter": {"thumb": "zoom=2"},
	}
	for name, presets := range cases {
		cfg := image.DefaultConfig()
		cfg.Presets = presets
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want error", name)
		}
	}
	cfg := image.DefaultConfig()
	cfg.Presets = image.Presets{"thumb_v2.sm-1": "w=100&h=100&fit=cover"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid preset rejected: %v", err)
	}
	if _, err := image.ParsePresets("bad name=w=1"); err == nil {
		t.Fatal("ParsePresets accepted an unsafe name")
	}
}

// blockingDriver blocks inside Decode until its release channel is closed, so a test can hold
// the CPU semaphore slots and cancel a request at a precise point.
type blockingDriver struct {
	inner   image.Driver
	started chan struct{}
	release chan struct{}
}

func (d *blockingDriver) Dimensions(data []byte) (int, int, image.Format, error) {
	return d.inner.Dimensions(data)
}

func (d *blockingDriver) Decode(data []byte, maxPixels uint64) (*image.DecodedImage, error) {
	d.started <- struct{}{}
	<-d.release
	return d.inner.Decode(data, maxPixels)
}

func (d *blockingDriver) Encode(img *stdimage.NRGBA, format image.Format, quality int) ([]byte, error) {
	return d.inner.Encode(img, format, quality)
}

// TestConcurrentWaitersSurviveLeaderCancellation reproduces the singleflight bug where the shared
// job inherited the leader's request context: once the leader's client disconnects, every waiter
// failed. The shared work now runs on a detached context, so waiters still receive a result.
func TestConcurrentWaitersSurviveLeaderCancellation(t *testing.T) {
	t.Chdir(t.TempDir())
	driver := &blockingDriver{
		inner:   image.PureGoDriver{},
		started: make(chan struct{}, 256),
		release: make(chan struct{}),
	}
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
		cfg.Driver = driver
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

	baseCtx := app.Context(context.Background())
	seed, err := image.NewCanvasWithColor(200, 200, image.RGB(60, 120, 220)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode seed: %v", err)
	}
	if putErr := storage.From(baseCtx).Put(baseCtx, "photos/hero.png", seed); putErr != nil {
		t.Fatalf("put seed: %v", putErr)
	}

	// Saturate every CPU semaphore slot with distinct derivatives that block inside Decode.
	slots := runtime.GOMAXPROCS(0)
	var satWG sync.WaitGroup
	for i := range slots {
		url, urlErr := image.URL(baseCtx, "photos/hero.png", image.NewTransform().Width(20+i))
		if urlErr != nil {
			t.Fatalf("saturator URL: %v", urlErr)
		}
		satWG.Add(1)
		go func(u string) {
			defer satWG.Done()
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, httptest.NewRequestWithContext(baseCtx, http.MethodGet, "http://localhost"+u, nil))
		}(url)
	}
	for range slots {
		<-driver.started
	}

	// The leader's derivative cannot get a CPU slot yet; cancel its request while it waits.
	leaderURL, err := image.URL(baseCtx, "photos/hero.png", image.NewTransform().Width(300).Height(300).Fit(image.FitCover))
	if err != nil {
		t.Fatalf("leader URL: %v", err)
	}
	leaderCtx, cancelLeader := context.WithCancel(baseCtx)
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequestWithContext(leaderCtx, http.MethodGet, "http://localhost"+leaderURL, nil))
	}()
	// Waiters arrive and join the leader's in-flight job while it waits for a CPU slot.
	time.Sleep(50 * time.Millisecond) // let the leader become the singleflight leader
	waiters := 4
	var wg sync.WaitGroup
	for range waiters {
		wg.Go(func() {
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, httptest.NewRequestWithContext(baseCtx, http.MethodGet, "http://localhost"+leaderURL, nil))
			if rec.Code != http.StatusOK {
				t.Errorf("waiter GET = %d, want 200", rec.Code)
			}
		})
	}
	time.Sleep(100 * time.Millisecond) // let the waiters block inside singleflight

	// Now cancel the leader's request. With a leader-bound context every waiter fails; the
	// detached context lets the shared job finish and serve all waiters.
	cancelLeader()

	close(driver.release) // release the saturators; the leader then gets a slot and completes
	<-leaderDone
	wg.Wait()
	satWG.Wait()
}

// TestMemoryCacheServesWarmDerivative verifies IMAGE_MEMORY_CACHE_BYTES wiring: once a derivative
// is warm in memory it is served without touching the cache disk again.
func TestMemoryCacheServesWarmDerivative(t *testing.T) {
	t.Chdir(t.TempDir())
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
		cfg.MemCacheBytes = 4 << 20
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
	seed, err := image.NewCanvasWithColor(120, 90, image.RGB(20, 160, 90)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode seed: %v", err)
	}
	if putErr := storage.From(ctx).Put(ctx, "photos/warm.png", seed); putErr != nil {
		t.Fatalf("put seed: %v", putErr)
	}

	url, err := image.URL(ctx, "photos/warm.png", image.NewTransform().Width(50).Height(50).Fit(image.FitCover).Format(image.PNG))
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	rec1 := httptest.NewRecorder()
	app.ServeHTTP(rec1, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+url, nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("first GET = %d", rec1.Code)
	}
	body1 := rec1.Body.Bytes()

	// Delete every cached derivative on disk behind the Manager's back; the warm in-memory entry
	// must still serve.
	if delErr := storage.From(ctx).DeleteDirectory(ctx, ".image-cache"); delErr != nil {
		t.Fatalf("delete cache dir: %v", delErr)
	}

	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+url, nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("warm GET = %d", rec2.Code)
	}
	if !bytes.Equal(body1, rec2.Body.Bytes()) {
		t.Fatal("warm response differs from cold response")
	}

	// ClearCache must also drop the warm in-memory entry, so the next request regenerates the
	// derivative and writes it back to the cache disk.
	if clearErr := image.From(ctx).ClearCache(ctx, ""); clearErr != nil {
		t.Fatalf("ClearCache: %v", clearErr)
	}
	rec3 := httptest.NewRecorder()
	app.ServeHTTP(rec3, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+url, nil))
	if rec3.Code != http.StatusOK {
		t.Fatalf("post-clear GET = %d", rec3.Code)
	}
	etag := strings.TrimSuffix(strings.TrimPrefix(rec3.Header().Get("ETag"), `W/"`), `"`)
	if _, getErr := storage.From(ctx).Get(ctx, ".image-cache/photos/warm.png/"+etag+".png"); getErr != nil {
		t.Fatalf("ClearCache left a stale in-memory entry; derivative was not regenerated: %v", getErr)
	}
}

func makeRouteAnimatedGIF(frames, width, height int) []byte {
	g := &gif.GIF{Config: stdimage.Config{Width: width, Height: height}}
	for i := range frames {
		pm := stdimage.NewPaletted(stdimage.Rect(0, 0, width, height), palette.Plan9)
		fill := color.NRGBA{R: uint8(i * 20), G: 90, B: 130, A: 255}
		for y := range height {
			for x := range width {
				pm.Set(x, y, fill)
			}
		}
		g.Image = append(g.Image, pm)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestAnimatedGIFRoutePassthroughAndFrameCap(t *testing.T) {
	t.Chdir(t.TempDir())
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
		cfg.MaxFrames = 3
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

	seed := makeRouteAnimatedGIF(10, 40, 20)
	ctx := app.Context(context.Background())
	if putErr := storage.From(ctx).Put(ctx, "anim/sticker.gif", seed); putErr != nil {
		t.Fatalf("put animated gif: %v", putErr)
	}
	get := func(u string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+u, nil))
		return rec
	}

	identity, err := image.URL(ctx, "anim/sticker.gif", image.NewTransform())
	if err != nil {
		t.Fatalf("identity url: %v", err)
	}
	rec := get(identity)
	if rec.Code != http.StatusOK {
		t.Fatalf("identity GET = %d: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), seed) {
		t.Fatal("identity request must pass the animated source through verbatim")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/gif" {
		t.Fatalf("Content-Type = %q, want image/gif", ct)
	}

	resize, err := image.URL(ctx, "anim/sticker.gif", image.NewTransform().Width(20).Format(image.GIF))
	if err != nil {
		t.Fatalf("resize url: %v", err)
	}
	if rec := get(resize); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("frame-cap GET = %d, want 422", rec.Code)
	}
}

// injectWebPMetadata adds ICC, EXIF (GPS) and XMP chunks to the first VP8X-bearing WebP.
func injectWebPMetadata(data, icc []byte) []byte {
	var chunks [][2][]byte
	pos := 12
	for pos+8 <= len(data) {
		fourcc := append([]byte(nil), data[pos:pos+4]...)
		size := int(binaryLittleEndian(data[pos+4 : pos+8]))
		start := pos + 8
		chunks = append(chunks, [2][]byte{fourcc, data[start : start+size]})
		pos = start + size + (size & 1)
	}
	push := func(out []byte, fourcc []byte, payload []byte) []byte {
		out = append(out, fourcc...)
		var s [4]byte
		binaryPutUint32(s[:], uint32(len(payload)))
		out = append(out, s[:]...)
		out = append(out, payload...)
		if len(payload)&1 == 1 {
			out = append(out, 0)
		}
		return out
	}
	out := []byte("RIFF\x00\x00\x00\x00WEBP")
	for _, chunk := range chunks {
		if string(chunk[0]) == "VP8X" {
			patched := append([]byte(nil), chunk[1]...)
			patched[0] |= 0x02 | 0x08 | 0x04 | 0x20
			out = push(out, chunk[0], patched)
			out = push(out, []byte("ICCP"), icc)
			out = push(out, []byte("EXIF"), []byte("Exif\x00\x00GPS"))
			out = push(out, []byte("XMP "), []byte("<xmp/>gps"))
		} else {
			out = push(out, chunk[0], chunk[1])
		}
	}
	binaryPutUint32(out[4:8], uint32(len(out)-8))
	return out
}

func binaryLittleEndian(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func binaryPutUint32(dst []byte, v uint32) {
	dst[0], dst[1], dst[2], dst[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

func TestAnimatedWebPRoutePassthroughFiltersAndFallsBack(t *testing.T) {
	base, err := os.ReadFile("testdata/animated.webp")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	icc := []byte("SFICC-route-animated-webp")
	webpBytes := injectWebPMetadata(base, icc)

	t.Chdir(t.TempDir())
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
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
	if putErr := storage.From(ctx).Put(ctx, "anim/sticker.webp", webpBytes); putErr != nil {
		t.Fatalf("put animated webp: %v", putErr)
	}
	get := func(u string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+u, nil))
		return rec
	}
	cached := func(etag, ext string) []byte {
		key := strings.TrimSuffix(strings.TrimPrefix(etag, `W/"`), `"`)
		data, getErr := storage.From(ctx).Get(ctx, ".image-cache/anim/sticker.webp/"+key+"."+ext)
		if getErr != nil {
			t.Fatalf("read %s cache: %v", ext, getErr)
		}
		return data
	}
	urlFor := func(tr image.Transform) string {
		u, urlErr := image.URL(ctx, "anim/sticker.webp", tr)
		if urlErr != nil {
			t.Fatalf("url: %v", urlErr)
		}
		return u
	}

	// Identity pass-through keeps frames, drops EXIF/XMP, keeps ICC by default.
	rec := get(urlFor(image.NewTransform()))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("identity = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	data := cached(rec.Header().Get("ETag"), "webp")
	if bytes.Contains(data, []byte("EXIF")) || bytes.Contains(data, []byte("XMP ")) || bytes.Contains(data, []byte("GPS")) {
		t.Fatal("pass-through should strip EXIF/XMP/GPS")
	}
	if !bytes.Contains(data, []byte("ICCP")) || !bytes.Contains(data, []byte("ANIM")) {
		t.Fatal("passthrough should keep ICC and animation")
	}

	// icc=strip removes ICCP from the pass-through.
	rec = get(urlFor(image.NewTransform().StripICC(true)))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("strip = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	data = cached(rec.Header().Get("ETag"), "webp")
	if bytes.Contains(data, []byte("ICCP")) || bytes.Contains(data, []byte("EXIF")) {
		t.Fatal("icc=strip should remove ICCP and still strip EXIF")
	}

	// Defaulted output for an animated WebP keeps animated WebP (preserving alpha).
	rec = get(urlFor(image.NewTransform().Width(16)))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("resize = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	resized, webpErr := webp.DecodeAll(bytes.NewReader(cached(rec.Header().Get("ETag"), "webp")))
	if webpErr != nil {
		t.Fatalf("decode resized webp: %v", webpErr)
	}
	if len(resized.Image) != 4 || resized.Image[0].Bounds().Dx() != 16 {
		t.Fatalf("resized webp frames=%d width=%d, want 4x16", len(resized.Image), resized.Image[0].Bounds().Dx())
	}

	// anim=first flattens to a single frame.
	rec = get(urlFor(image.NewTransform().Width(16).Format(image.GIF).FirstFrame()))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/gif" {
		t.Fatalf("anim=first = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	flat, gifErr := gif.DecodeAll(bytes.NewReader(cached(rec.Header().Get("ETag"), "gif")))
	if gifErr != nil {
		t.Fatalf("decode flat gif: %v", gifErr)
	}
	if len(flat.Image) != 1 {
		t.Fatalf("anim=first frames=%d, want 1", len(flat.Image))
	}
}

func makeTransparentAnimatedWebP(frames, width, height int) []byte {
	anim := &webp.WEBP{LoopCount: 0, Delay: make([]int, frames)}
	for i := range frames {
		img := stdimage.NewNRGBA(stdimage.Rect(0, 0, width, height))
		fill := color.NRGBA{R: uint8(60 + i*30), G: 120, B: 200, A: 255}
		for y := height / 4; y < 3*height/4; y++ {
			for x := width / 4; x < 3*width/4; x++ {
				img.SetNRGBA(x, y, fill)
			}
		}
		anim.Image = append(anim.Image, img)
		anim.Delay[i] = 100
	}
	var buf bytes.Buffer
	if err := webp.EncodeAll(&buf, anim, webp.Options{Quality: 90, Lossless: true}); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestTransparentAnimatedWebPResizeKeepsAlpha(t *testing.T) {
	seed := makeTransparentAnimatedWebP(4, 32, 24)
	t.Chdir(t.TempDir())
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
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
	if putErr := storage.From(ctx).Put(ctx, "anim/transparent.webp", seed); putErr != nil {
		t.Fatalf("put transparent webp: %v", putErr)
	}
	get := func(tr image.Transform) *httptest.ResponseRecorder {
		u, urlErr := image.URL(ctx, "anim/transparent.webp", tr)
		if urlErr != nil {
			t.Fatalf("url: %v", urlErr)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+u, nil))
		return rec
	}
	cached := func(rec *httptest.ResponseRecorder, ext string) []byte {
		etag := rec.Header().Get("ETag")
		key := strings.TrimSuffix(strings.TrimPrefix(etag, `W/"`), `"`)
		data, getErr := storage.From(ctx).Get(ctx, ".image-cache/anim/transparent.webp/"+key+"."+ext)
		if getErr != nil {
			t.Fatalf("read %s cache: %v", ext, getErr)
		}
		return data
	}

	// No fm -> animated WebP output (not an opaque GIF).
	rec := get(image.NewTransform().Width(16))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("resize = %d %q, want image/webp", rec.Code, rec.Header().Get("Content-Type"))
	}
	anim, err := webp.DecodeAll(bytes.NewReader(cached(rec, "webp")))
	if err != nil {
		t.Fatalf("decode resized webp: %v", err)
	}
	if len(anim.Image) != 4 {
		t.Fatalf("webp frames = %d, want 4", len(anim.Image))
	}
	if _, _, _, a := anim.Image[0].At(0, 0).RGBA(); a != 0 {
		t.Fatalf("corner alpha = %d, want 0 (transparent)", a)
	}

	// Explicit fm=gif still keeps a transparent palette entry.
	rec = get(image.NewTransform().Width(16).Format(image.GIF))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/gif" {
		t.Fatalf("fm=gif = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	g, gifErr := gif.DecodeAll(bytes.NewReader(cached(rec, "gif")))
	if gifErr != nil {
		t.Fatalf("decode resized gif: %v", gifErr)
	}
	if _, _, _, a := g.Image[0].At(0, 0).RGBA(); a != 0 {
		t.Fatalf("gif corner alpha = %d, want 0", a)
	}
}

func TestPreviousAppKeysVerifyButNewSignaturesUseCurrentKey(t *testing.T) {
	const currentKey = "base64:current-rotation-key"
	const oldKey = "previous-rotation-key"

	imgPkg := image.New(func(cfg *image.Config) {
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
	})
	// FakeDisk replaces the real temp-dir disk with one the test framework cleans up.
	client := laraveltest.New(t, laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_KEY":           currentKey,
			"APP_PREVIOUS_KEYS": oldKey,
			"APP_DEBUG":         "true",
			"FILESYSTEM_DISK":   "local",
		}),
		Packages: []laravel.Package{imgPkg},
	}, laraveltest.FakeDisk("local"))

	ctx := client.Context()
	seedPNG, err := image.NewCanvasWithColor(64, 48, image.RGB(10, 20, 30)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode seed: %v", err)
	}
	if putErr := storage.From(ctx).Put(ctx, "photos/rot.png", seedPNG); putErr != nil {
		t.Fatalf("put seed: %v", putErr)
	}

	tr := image.NewTransform().Width(16)
	oldURL, err := image.SignedURL("/img", oldKey, "photos/rot.png", tr)
	if err != nil {
		t.Fatalf("old SignedURL: %v", err)
	}
	currentURL, err := image.URL(ctx, "photos/rot.png", tr)
	if err != nil {
		t.Fatalf("image.URL: %v", err)
	}
	forgedURL, err := image.SignedURL("/img", "attacker-key", "photos/rot.png", tr)
	if err != nil {
		t.Fatalf("forged SignedURL: %v", err)
	}

	// A link signed before the rotation (previous APP_KEY) still verifies.
	if res := client.Get("http://localhost" + oldURL); res.Status != http.StatusOK {
		t.Fatalf("previous-key URL = %d: %s", res.Status, res.Body)
	}
	// Current URLs verify and are signed with the current key only.
	if res := client.Get("http://localhost" + currentURL); res.Status != http.StatusOK {
		t.Fatalf("current-key URL = %d: %s", res.Status, res.Body)
	}
	currentSig := currentURL[strings.LastIndex(currentURL, "&s=")+3:]
	if got := image.Sign(currentKey, "photos/rot.png", tr); got != currentSig {
		t.Fatalf("signature = %q, want current-key signature %q", currentSig, got)
	}
	if image.Sign(oldKey, "photos/rot.png", tr) == currentSig {
		t.Fatal("new URL was signed with the previous key, expected the current key")
	}
	// A signature from a key that is neither current nor previous fails.
	if res := client.Get("http://localhost" + forgedURL); res.Status != http.StatusForbidden {
		t.Fatalf("forged URL = %d, want 403", res.Status)
	}
}

func TestGetRouteAnswersHead(t *testing.T) {
	imgPkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
	})
	client := laraveltest.New(t, laravel.Options{
		Env: config.NewEnv(map[string]string{
			"APP_DEBUG":       "true",
			"FILESYSTEM_DISK": "local",
		}),
		Packages: []laravel.Package{imgPkg},
	}, laraveltest.FakeDisk("local"))

	ctx := client.Context()
	seedPNG, err := image.NewCanvasWithColor(64, 48, image.RGB(20, 120, 200)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode seed: %v", err)
	}
	if putErr := storage.From(ctx).Put(ctx, "photos/head.png", seedPNG); putErr != nil {
		t.Fatalf("put seed: %v", putErr)
	}
	signedURL, err := image.URL(ctx, "photos/head.png", image.NewTransform().Width(24).Format(image.PNG))
	if err != nil {
		t.Fatalf("image.URL: %v", err)
	}

	getRes := client.Get("http://localhost" + signedURL)
	if getRes.Status != http.StatusOK {
		t.Fatalf("GET = %d: %s", getRes.Status, getRes.Body)
	}

	// Routes are matched per HTTP method in framework v0.3; a `Get` route must still answer `HEAD`.
	headRes := client.Head("http://localhost" + signedURL)
	if headRes.Status != http.StatusOK {
		t.Fatalf("HEAD = %d: %s", headRes.Status, headRes.Body)
	}
	if etag := headRes.Header.Get("ETag"); etag == "" || etag != getRes.Header.Get("ETag") {
		t.Fatalf("HEAD ETag = %q, GET ETag = %q", etag, getRes.Header.Get("ETag"))
	}
}
