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

	// Seed a 400x200 PNG on the local disk
	seedPNG, err := image.NewCanvasWithColor(400, 200, image.RGB(50, 110, 210)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode seed: %v", err)
	}

	ctx := app.Context(context.Background())
	if err := storage.From(ctx).Put(ctx, "photos/hero.png", seedPNG); err != nil {
		t.Fatalf("put seed image: %v", err)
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

	// 1. Valid signed request transforms on the fly
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+signedURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", signedURL, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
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

	// 2. Conditional GET with matching ETag returns 304
	req304 := httptest.NewRequest(http.MethodGet, "http://localhost"+signedURL, nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	app.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET = %d, want 304", rec304.Code)
	}

	// 3. fm=auto negotiates WebP and emits Vary: Accept
	autoURL, err := image.URL(ctx, "photos/hero.png", image.NewTransform().Width(80).AutoFormat())
	if err != nil {
		t.Fatalf("auto URL: %v", err)
	}
	reqWebP := httptest.NewRequest(http.MethodGet, "http://localhost"+autoURL, nil)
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

	// 4. Tampered signature -> 403
	rec403 := httptest.NewRecorder()
	app.ServeHTTP(rec403, httptest.NewRequest(http.MethodGet, "http://localhost"+signedURL+"0", nil))
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("tampered sig = %d, want 403", rec403.Code)
	}

	// 5. Unknown parameter -> 400
	rec400 := httptest.NewRecorder()
	app.ServeHTTP(rec400, httptest.NewRequest(http.MethodGet, "http://localhost/img/photos/hero.png?foo=bar&s=00000000000000000000000000000000", nil))
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("unknown param = %d, want 400", rec400.Code)
	}

	// 6. Missing source image with valid signature -> 404
	missingURL, _ := image.URL(ctx, "photos/missing.png", image.NewTransform().Width(50))
	rec404 := httptest.NewRecorder()
	app.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "http://localhost"+missingURL, nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("missing image = %d, want 404", rec404.Code)
	}
}
