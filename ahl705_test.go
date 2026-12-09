package image_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/storage"

	image "github.com/solutionforest/laravel-image-go"
)

//go:embed testdata/DisplayP3.icc
var displayP3ICC []byte

func newAHL705App(t *testing.T, cfgFn func(*image.Config)) *laravel.App {
	t.Helper()
	t.Chdir(t.TempDir())
	pkg := image.New(func(cfg *image.Config) {
		cfg.SignKey = "solutionforest-go-test-key-32bytes"
		cfg.MaxDimension = 1000
		cfg.MaxPixels = 1_000_000
		if cfgFn != nil {
			cfgFn(cfg)
		}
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

func serveGo(t *testing.T, app *laravel.App, ctx context.Context, rawURL string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+rawURL, nil)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

// srgbICC builds a minimal ICC profile whose `desc` tag describes sRGB.
func srgbICC() []byte {
	text := []byte("sRGB IEC61966-2.1")
	header := make([]byte, 128)
	copy(header[16:20], "RGB ") // data colour space signature
	out := make([]byte, 0, 256)
	out = append(out, header...)
	var tagCount [4]byte
	binary.BigEndian.PutUint32(tagCount[:], 1)
	out = append(out, tagCount[:]...)
	out = append(out, []byte("desc")...)
	var offset [4]byte
	binary.BigEndian.PutUint32(offset[:], 144)
	out = append(out, offset[:]...)
	tag := []byte("desc\x00\x00\x00\x00")
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(text)+1))
	tag = append(tag, length[:]...)
	tag = append(tag, text...)
	tag = append(tag, 0)
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(tag)))
	out = append(out, size[:]...)
	return append(out, tag...)
}

func jpegWithICC(t *testing.T, icc []byte) []byte {
	t.Helper()
	data, err := image.NewCanvasWithColor(64, 48, image.RGB(210, 140, 60)).
		WithICCProfile(icc).
		ToJPEG().
		Quality(90).
		Bytes()
	if err != nil {
		t.Fatalf("encode JPEG with ICC: %v", err)
	}
	return data
}

func TestAnimatedFallbackAliasReturns304WithoutReloadingSource(t *testing.T) {
	app := newAHL705App(t, func(cfg *image.Config) { cfg.MemCacheBytes = 4 << 20 })
	ctx := app.Context(context.Background())

	gifBytes := makeRouteAnimatedGIF(4, 32, 24)
	if err := storage.From(ctx).Put(ctx, "anim/sticker.gif", gifBytes); err != nil {
		t.Fatalf("put gif: %v", err)
	}
	autoURL, err := image.URL(ctx, "anim/sticker.gif", image.NewTransform().Width(16).AutoFormat())
	if err != nil {
		t.Fatalf("auto URL: %v", err)
	}

	first := serveGo(t, app, ctx, autoURL, map[string]string{"Accept": "image/webp,*/*"})
	if first.Code != http.StatusOK || first.Header().Get("Content-Type") != "image/gif" {
		t.Fatalf("first = %d %q", first.Code, first.Header().Get("Content-Type"))
	}
	if first.Header().Get("Vary") != "Accept" {
		t.Fatalf("Vary = %q", first.Header().Get("Vary"))
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}

	// Delete the source; the alias must answer a conditional request without touching it.
	if err := storage.From(ctx).Delete(ctx, "anim/sticker.gif"); err != nil {
		t.Fatalf("delete source: %v", err)
	}

	conditional := serveGo(t, app, ctx, autoURL, map[string]string{
		"Accept":        "image/webp,*/*",
		"If-None-Match": etag,
	})
	if conditional.Code != http.StatusNotModified {
		t.Fatalf("conditional = %d, want 304", conditional.Code)
	}

	warm := serveGo(t, app, ctx, autoURL, map[string]string{"Accept": "image/webp,*/*"})
	if warm.Code != http.StatusOK || warm.Header().Get("ETag") != etag {
		t.Fatalf("warm = %d etag=%q, want 200 %q", warm.Code, warm.Header().Get("ETag"), etag)
	}
	if warm.Header().Get("Content-Type") != "image/gif" {
		t.Fatalf("warm Content-Type = %q", warm.Header().Get("Content-Type"))
	}
}

func TestFMAutoFallsBackToWebPForNonSRGBSources(t *testing.T) {
	app := newAHL705App(t, nil)
	ctx := app.Context(context.Background())

	p3 := displayP3ICC
	if err := storage.From(ctx).Put(ctx, "photos/p3.jpg", jpegWithICC(t, p3)); err != nil {
		t.Fatalf("put P3 JPEG: %v", err)
	}
	autoURL, err := image.URL(ctx, "photos/p3.jpg", image.NewTransform().Width(32).AutoFormat())
	if err != nil {
		t.Fatalf("auto URL: %v", err)
	}

	// AVIF is accepted but would drop the P3 profile, so WebP is served instead.
	res := serveGo(t, app, ctx, autoURL, map[string]string{"Accept": "image/avif,image/webp,*/*"})
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("res = %d %q, want 200 image/webp", res.Code, res.Header().Get("Content-Type"))
	}
	if !bytes.Contains(res.Body.Bytes(), p3) {
		t.Fatal("WebP fallback must keep the source ICC profile")
	}
	if _, decErr := image.FromBytes(res.Body.Bytes()); decErr != nil {
		t.Fatalf("WebP fallback must decode: %v", decErr)
	}

	// icc=strip removes the profile, so AVIF is safe again.
	stripURL, err := image.URL(ctx, "photos/p3.jpg", image.NewTransform().Width(32).AutoFormat().StripICC(true))
	if err != nil {
		t.Fatalf("strip URL: %v", err)
	}
	strip := serveGo(t, app, ctx, stripURL, map[string]string{"Accept": "image/avif,image/webp,*/*"})
	if strip.Code != http.StatusOK || strip.Header().Get("Content-Type") != "image/avif" {
		t.Fatalf("strip = %d %q, want 200 image/avif", strip.Code, strip.Header().Get("Content-Type"))
	}

	// An sRGB profile is AVIF-safe.
	if putErr := storage.From(ctx).Put(ctx, "photos/srgb.jpg", jpegWithICC(t, srgbICC())); putErr != nil {
		t.Fatalf("put sRGB JPEG: %v", putErr)
	}
	srgbURL, err := image.URL(ctx, "photos/srgb.jpg", image.NewTransform().Width(32).AutoFormat())
	if err != nil {
		t.Fatalf("srgb URL: %v", err)
	}
	srgb := serveGo(t, app, ctx, srgbURL, map[string]string{"Accept": "image/avif,image/webp,*/*"})
	if srgb.Code != http.StatusOK || srgb.Header().Get("Content-Type") != "image/avif" {
		t.Fatalf("srgb = %d %q, want 200 image/avif", srgb.Code, srgb.Header().Get("Content-Type"))
	}

	// Explicit fm=avif is honoured even for a non-sRGB source (documented limitation).
	explicitURL, err := image.URL(ctx, "photos/p3.jpg", image.NewTransform().Width(32).Format(image.AVIF))
	if err != nil {
		t.Fatalf("explicit URL: %v", err)
	}
	explicit := serveGo(t, app, ctx, explicitURL, map[string]string{"Accept": "image/avif,image/webp,*/*"})
	if explicit.Code != http.StatusOK || explicit.Header().Get("Content-Type") != "image/avif" {
		t.Fatalf("explicit = %d %q, want 200 image/avif", explicit.Code, explicit.Header().Get("Content-Type"))
	}
}

func TestNonSRGBFallbackWarmRequestSkipsSourceFetch(t *testing.T) {
	app := newAHL705App(t, func(cfg *image.Config) { cfg.MemCacheBytes = 4 << 20 })
	ctx := app.Context(context.Background())

	p3 := displayP3ICC
	if err := storage.From(ctx).Put(ctx, "photos/warm.jpg", jpegWithICC(t, p3)); err != nil {
		t.Fatalf("put JPEG: %v", err)
	}
	autoURL, err := image.URL(ctx, "photos/warm.jpg", image.NewTransform().Width(32).AutoFormat())
	if err != nil {
		t.Fatalf("auto URL: %v", err)
	}
	first := serveGo(t, app, ctx, autoURL, map[string]string{"Accept": "image/avif,image/webp,*/*"})
	if first.Code != http.StatusOK || first.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("first = %d %q", first.Code, first.Header().Get("Content-Type"))
	}
	etag := first.Header().Get("ETag")

	if err := storage.From(ctx).Delete(ctx, "photos/warm.jpg"); err != nil {
		t.Fatalf("delete source: %v", err)
	}
	warm := serveGo(t, app, ctx, autoURL, map[string]string{"Accept": "image/avif,image/webp,*/*"})
	if warm.Code != http.StatusOK || warm.Header().Get("ETag") != etag {
		t.Fatalf("warm = %d etag=%q, want 200 %q", warm.Code, warm.Header().Get("ETag"), etag)
	}
	if warm.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("warm Content-Type = %q", warm.Header().Get("Content-Type"))
	}
}

func gifWithXMPBlock(t *testing.T, base []byte) []byte {
	t.Helper()
	payload := []byte("<x:xmpmeta>secret</x:xmpmeta>")
	block := []byte{0x21, 0xFF, 11}
	block = append(block, []byte("XMP DataXMP")...)
	for offset := 0; offset < len(payload); {
		end := min(offset+255, len(payload))
		chunk := payload[offset:end]
		block = append(block, byte(len(chunk)))
		block = append(block, chunk...)
		offset = end
	}
	block = append(block, 0)
	if len(base) == 0 || base[len(base)-1] != 0x3B {
		t.Fatalf("base GIF does not end with a trailer")
	}
	out := make([]byte, 0, len(base)+len(block))
	out = append(out, base[:len(base)-1]...)
	out = append(out, block...)
	out = append(out, 0x3B)
	return out
}

func TestGIFPassthroughStripsXMPAndFailsClosed(t *testing.T) {
	app := newAHL705App(t, nil)
	ctx := app.Context(context.Background())

	withXMP := gifWithXMPBlock(t, makeRouteAnimatedGIF(3, 24, 16))
	if err := storage.From(ctx).Put(ctx, "anim/xmp.gif", withXMP); err != nil {
		t.Fatalf("put gif with XMP: %v", err)
	}
	if err := storage.From(ctx).Put(ctx, "anim/truncated.gif", withXMP[:len(withXMP)-1]); err != nil {
		t.Fatalf("put truncated gif: %v", err)
	}

	identityURL, err := image.URL(ctx, "anim/xmp.gif", image.NewTransform())
	if err != nil {
		t.Fatalf("identity URL: %v", err)
	}
	res := serveGo(t, app, ctx, identityURL, nil)
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "image/gif" {
		t.Fatalf("identity = %d %q", res.Code, res.Header().Get("Content-Type"))
	}
	if bytes.Contains(res.Body.Bytes(), []byte("XMP DataXMP")) {
		t.Fatal("pass-through must drop the XMP application extension")
	}
	if !bytes.Contains(res.Body.Bytes(), []byte("NETSCAPE2.0")) {
		t.Fatal("pass-through must keep the loop-count extension")
	}

	truncatedURL, err := image.URL(ctx, "anim/truncated.gif", image.NewTransform())
	if err != nil {
		t.Fatalf("truncated URL: %v", err)
	}
	if rec := serveGo(t, app, ctx, truncatedURL, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("truncated gif = %d, want 422", rec.Code)
	}
}
