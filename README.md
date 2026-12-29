# Laravel Image for Go

[![CI](https://github.com/solutionforest/laravel-image-go/actions/workflows/ci.yml/badge.svg)](https://github.com/solutionforest/laravel-image-go/actions/workflows/ci.yml)
[![Security](https://github.com/solutionforest/laravel-image-go/actions/workflows/security.yml/badge.svg)](https://github.com/solutionforest/laravel-image-go/actions/workflows/security.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Go: 1.27+](https://img.shields.io/badge/go-1.27+-00ADD8.svg)](go.mod)
[![CGO: Zero](https://img.shields.io/badge/CGO-disabled%20friendly-brightgreen.svg)](.github/workflows/ci.yml)

**Dynamic, on-the-fly image manipulation for [Laravel Go](https://laravel.com/go).**

Crop, resize, sharpen, adjust contrast, and apply filters through either a fluent **Laravel PHP 13 `Illuminate\Image`-parity API** or a **signed HTTP transformation route** (`GET /img/{path...}`) whose canonical URL grammar and HMAC-SHA256 signatures match its Rust sibling [`solutionforest/laravel-image-rust`](https://github.com/solutionforest/laravel-image-rust) byte-for-byte.

[![Copper sandstone cliffs frame a turquoise river at sunset](docs/assets/social.jpg)](https://solutionforest.github.io/laravel-image-go/)

[Documentation](https://solutionforest.github.io/laravel-image-go/) · [Quick start](https://solutionforest.github.io/laravel-image-go/#quick-start) · [Signed image URLs](https://solutionforest.github.io/laravel-image-go/#signed-urls)

> **Table of Contents**
> [Highlights](#highlights) · [Why This Library?](#why-this-library) · [Compatibility](#compatibility) · [Quick Start](#quick-start) · [Fluent API](#fluent-manipulation-api) · [Dynamic Signed URLs](#dynamic-on-the-fly-signed-urls) · [Performance](#performance) · [Configuration](#configuration) · [Drivers](#image-drivers-built-in-and-custom) · [libvips](#optional-libvips-driver-throughput-builds) · [Quality & Testing](#quality--testing)

---

## Highlights

- **100% Zero-CGO by default (`CGO_ENABLED=0`)** — supports JPEG, PNG, lossy & lossless WebP (`gen2brain/webp`), AVIF encode/decode (`gen2brain/avif`), GIF, and BMP with EXIF auto-orientation and goroutine-parallel color filters.
- **Laravel PHP 13 fluent parity** — `FromUpload`, `FromStorage`, `FromPath`, `FromURL`, `FromBytes`, `FromBase64`, `CoverAt` (anchors & focal points), `Contain` (hex or automatic `DominantBackground()`), `Store` / `StoreAs` / `StorePublicly`, `When` / `Unless`, and `Response()`.
- **Full dynamic on-the-fly URL engine** — `GET /img/{path...}` mounted on Laravel Go's bare router (no session/CSRF overhead) with crop, resize, DPR, rotate, flip, sharpen, contrast, brightness, gamma, saturation, blur, pixelate, named presets (`warm`, `cool`, `vivid`, `vintage`, `noir`, `grayscale`, `sepia`, `invert`), and `fm=auto` (`Accept` AVIF → WebP → fallback negotiation).
- **Expiring links, named URL presets & `srcset`** — optional signed `exp=<unix>` expiry, `p=<name>` presets from `IMAGE_PRESETS`, an `IMAGE_PRESETS_ONLY` lockdown mode, and width/DPR `srcset` helpers.
- **Production guardrails built in** — constant-time HMAC-SHA256 signature verification, strict query whitelist, pre-decode pixel limits (`IMAGE_MAX_PIXELS`), disk derivative caching, weak `ETag` + `304 Not Modified`, `singleflight` deduplication, `GOMAXPROCS` concurrency limiting, and `image:clear`.
- **Pluggable image drivers** — the default `pure` driver is zero-CGO; the built-in, opt-in **libvips driver** (`-tags vips`, `IMAGE_DRIVER=vips`) cuts a cold 6 MP → 400×400 JPEG request from **73 ms to 25 ms**; or plug in your own `image.Driver`.
- **TinyPNG & Cloudflare Images parity** — perceptual `q=auto*`, MIT palette-quantized PNG (roughly half the bytes on colourful UI/icon PNGs, transparency preserved), `pos=smart` saliency cropping, `trim`, opt-in `Cache-Tag`/`Surrogate-Key` purge headers, and a ThumbHash LQIP helper.
- **Addon/plugin API** — register named post-transform plugins (`addon=<name>` / `addon_opt`) for background removal sidecars, ML hooks, or brand-specific effects without changing the core.
- **Cross-language contract** — shares `contracts/golden-vectors.json` with [`solutionforest/laravel-image-rust`](https://github.com/solutionforest/laravel-image-rust), so Go and Rust services behind the same CDN generate and verify identical signed URLs.

---

## Why This Library?

Neither official `go.laravel.com` (v0.7) nor `laravel-rust` (v0.7) ships a first-party image manipulation package yet—Laravel's built-in `Illuminate\Image` is PHP-only and does not include a dynamic URL route or rich color filters.

| Capability | Laravel PHP `Image` | Community Go Packages | `solutionforest/laravel-image-go` |
| --- | :---: | :---: | :---: |
| Runs natively in Laravel Go (`go.laravel.com`) | No (PHP) | Yes | **Yes** |
| Fluent Laravel API (`FromUpload`, `FromStorage`, `Store*`, `DominantColor`) | Yes | Yes | **Yes** |
| Signed `/img/{path...}` with crop, sharpen, contrast & filters | No | No | **Full pipeline** |
| `fm=auto` (`Accept` AVIF/WebP negotiation + `Vary: Accept`) | No | No | **Yes** |
| Disk cache + `singleflight` + weak `ETag`/304 + `image:clear` | No | No | **Yes** |
| Pluggable `Driver` & custom `Transformation` hooks | Yes | No | **Yes** (pure Go default, built-in libvips opt-in) |
| Identical signed URL contract with Laravel Rust | No | No | **Yes (shared golden vectors)** |

---

## Compatibility

| `laravel-image-go` | `go.laravel.com` | Go |
| --- | --- | --- |
| `main` (next release) | 0.7 | 1.27.5+ |
| `v0.4.0` | 0.4 | 1.27.5+ |
| `v0.3.0` | 0.4 | 1.27.5+ |
| `v0.2.0` | 0.3 | 1.27.5+ |
| `v0.1.0` | 0.2 | 1.27.4+ |

The library tracks Laravel Go minor releases; because `go.laravel.com` is pre-1.0, each new minor requires a matching library release.

---

## Quick Start

### 1. Install the module

```bash
go get github.com/solutionforest/laravel-image-go
```

### 2. Register the package in Laravel Go

```go
package main

import (
	laravel "go.laravel.com"

	image "github.com/solutionforest/laravel-image-go"
)

func main() {
	app, err := laravel.New(laravel.Options{
		Packages: []laravel.Package{image.New()},
	})
	// ...
}
```

### 3. Manipulate fluently or generate a signed URL

```go
// Fluent upload pipeline
img, err := image.From(r).Upload(form.Avatar)
if err != nil {
	return web.Fail(err)
}

savedPath, err := img.
	CoverAt(400, 400, image.Focal(0.5, 0.3)).
	Sharpen(15).
	Contrast(10).
	Filter(image.FilterWarm).
	ToWebP().
	Quality(82).
	StorePublicly(r, nil, "avatars")

// Or serve dynamically on the fly via GET /img/{path...}
signedURL, err := image.URL(r, "photos/hero.jpg", image.NewTransform().
	Width(800).
	Height(600).
	DPR(2).
	Fit(image.FitCover).
	Position(image.Focal(0.5, 0.3)).
	Sharpen(15).
	Contrast(10).
	Filter(image.FilterWarm).
	AutoFormat().
	Quality(82),
)
```

---

## Fluent Manipulation API

Errors accumulate safely across fluent chains and are returned on terminal output calls (`Bytes`, `Encode`, `Save`, `Store*`, `Response`, or `Err()`):

### Sources & Creation
```go
a, err := image.From(r).Upload(form.Avatar)
b, err := image.From(r).Load(r, nil, "photos/hero.jpg")
c, err := image.FromStorage(ctx, disk, "photos/hero.jpg")
d, err := image.FromPath("assets/logo.png")
e, err := image.FromBytes(rawBytes)
f, err := image.FromBase64("data:image/png;base64,...")
g, err := image.FromURL("https://images.example.com/hero.jpg") // HTTPS-only, SSRF-guarded
h, err := image.FromURLWithConfig("https://images.example.com/hero.jpg", image.RemoteConfig{
	AllowedHosts: []string{"images.example.com", "*.cdn.example.com"},
	MaxBytes:     16 << 20,
	Timeout:      5 * time.Second,
})
i := image.NewCanvasWithColor(800, 600, image.RGB(18, 24, 38))
```

`FromURL` / `FromURLWithConfig` are the fluent API (Laravel PHP `Image::fromUrl` parity). They are not wired into the signed HTTP route in v1. Remote fetching is HTTPS-only by default, honours an optional host allowlist, rejects loopback/private/link-local/metadata addresses (re-checked on every redirect, max 3 hops), caps the body size and duration, and validates the response content type before decoding.

### Geometry, Crops & Orientation
```go
img.
	Orient().                                                 // EXIF auto-orient (applied on Decode)
	Crop(600, 400, 50, 20).                                   // Explicit pixel crop (w, h, x, y)
	CoverAt(400, 400, image.Focal(0.5, 0.25)).                // Smart fill + focal crop
	Contain(500, 500, image.DominantBackground()).            // Fit inside canvas with dominant fill
	ScaleDown(1200, 0).                                       // Fit within max width without upscaling
	Rotate(90, image.BackgroundColor(image.White)).           // Fast 90/180/270 or arbitrary angle
	FlipHorizontal()                                          // Or FlipVertical() / Flip(image.FlipBoth)
```

### Adjustments, Presets, Watermarks & Conditionals
```go
img.
	Brightness(8).                  // -100..100
	Contrast(12).                   // -100..100
	Gamma(1.1).                     // 0.1..10.0
	Saturation(15).                 // -100..100
	Sharpen(20).                    // 0..100
	Blur(0).                        // 0..100
	Pixelate(1).                    // 1..100
	Colorize(5, 0, -5).             // RGB shifts (-100..100 each)
	Filter(image.FilterVivid).      // FilterWarm | FilterCool | FilterVivid | FilterVintage | FilterNoir | ...
	Place(watermark, image.BottomRight, 16, 16, 75).
	When(isThumb, func(i *image.Image) *image.Image { return i.Sharpen(10) }).
	Unless(keepColor, func(i *image.Image) *image.Image { return i.Grayscale() })
```

### Inspection & Outputs
```go
w, h := img.Dimensions()
avg := img.DominantColor()

data, err := img.ToWebP().Quality(82).Bytes()
uri, err := img.ToPNG().DataURI()
resp := img.Cover(256, 256).Filter(image.FilterNoir).ToWebP().Quality(80).Response()

err = img.Save("out/thumb.jpg")
stored, err := img.StorePublicly(r, nil, "avatars")
named, err := img.StorePubliclyAs(r, nil, "avatars", "user-42.webp")
```

---

## Dynamic On-the-Fly Signed URLs

```mermaid
flowchart LR
    Req["GET /img/{path...}?w&h&crop&sharpen&filter&fm=auto&s=..."] --> Sig["Verify HMAC-SHA256 + Bounds"]
    Sig --> ETag{"If-None-Match?"}
    ETag -- "Match" --> R304["304 Not Modified"]
    ETag -- "Miss" --> Cache{"Disk Cache Hit?"}
    Cache -- "Hit" --> Resp["200 OK (ETag, Vary: Accept, Cache-Control)"]
    Cache -- "Miss" --> SF["singleflight + GOMAXPROCS Semaphore"]
    SF --> Pipe["Decode -> Crop/Fit -> Filters -> Encode"]
    Pipe --> Store["Write Cache Derivative"] --> Resp
```

### Query Parameter Reference (Shared Go + Rust Spec)

| Parameter | Accepted Values | Description |
| --- | --- | --- |
| `w`, `h` | positive integer (`w=auto` supported) | Target CSS pixels (multiplied by `dpr`); `w=auto` selects a responsive width from Client Hints (`Sec-CH-Width`/`Width`/`Viewport-Width`) using `IMAGE_AUTO_WIDTHS` |
| `dpr` | `1..4` | Device pixel ratio (default `1`, omitted) |
| `fit` | `scale-down`, `scale`, `cover`, `contain`, `resize` | Resize strategy (default `scale-down`) |
| `pos` | `center`, `top`, `bottom`, `left`, `right`, `top-left`, `top-right`, `bottom-left`, `bottom-right`, `smart`, or `fx,fy` (`0.00..1.00`) | Focal anchor for `cover` / `contain`. `smart` picks a content-aware saliency point (edge-energy + centre bias); `face` uses the driver's optional face detector or the in-tree skin-tone heuristic, falling back to saliency |
| `crop` | `w,h,x,y` | Explicit pre-resize pixel crop |
| `trim` | `true` or `1..100` | Auto-trim a solid/transparent border before resize; the number is the per-channel tolerance |
| `bg` | `dominant`, `transparent`, or hex (`ffffff`, `ff000080`) | Background fill for `contain` and `rot` |
| `rot` | `-359..359` | Clockwise rotation in degrees |
| `flip` | `h`, `v`, `hv` | Horizontal, vertical, or both |
| `sharpen` | `1..100` | Unsharp mask strength |
| `contrast` | `-100..100` | Contrast adjustment |
| `brightness` | `-100..100` | Brightness adjustment |
| `gamma` | `0.1..10.0` | Gamma curve correction |
| `saturation` | `-100..100` | Color saturation adjustment |
| `blur` | `1..100` | Separable Gaussian blur |
| `pixelate` | `1..100` | Mosaic block size |
| `filter` | comma-separated: `grayscale`, `sepia`, `invert`, `warm`, `cool`, `vivid`, `vintage`, `noir` | Named filter presets applied in order |
| `fm` | `auto`, `jpg`, `png`, `webp`, `avif`, `gif`, `bmp` | `auto` negotiates AVIF -> WebP -> fallback + `Vary: Accept` |
| `q` | `1..100` or `auto`, `auto:eco`, `auto:best` | Fixed lossy quality, or perceptual auto-quality (in-tree windowed SSIM; `auto` ≥ 80, `auto:eco` ≥ 70, `auto:best` ≥ 88) via a bounded encode search |
| `icc` | `strip`, `keep` | Drop or keep the source ICC colour profile (default: keep; EXIF/GPS is always stripped). With `fm=auto` a non-sRGB profile falls back to WebP so the profile survives AVIF's encoder limitation |
| `anim` | `first` | Explicitly flatten an animated GIF/WebP to its first frame. Without it, identity requests serve the animated original verbatim and GIF→GIF resizes keep every frame |
| `p` | a name from `IMAGE_PRESETS` | Expands the named preset first; explicit params override it |
| `exp` | positive unix timestamp | Optional expiry bound into the HMAC; `403` once passed |
| `progressive` | `true` or `false` | Enable progressive JPEG or interlaced PNG output (requires `IMAGE_DRIVER=vips`; pure driver returns 400) |
| `metadata` | `strip`, `copyright`, `keep` | Metadata policy: default strips EXIF/GPS/XMP/IPTC/C2PA; `copyright` preserves XMP/IPTC/C2PA (JPEG/PNG); `keep` also preserves EXIF (JPEG/PNG) |
| `addon` | addon name (`[A-Za-z0-9_.-]+`) | Optional registered addon/plugin (`register_addon` / `RegisterAddon`); runs after transform/overlay before encoding |
| `addon_opt` | percent-encoded string | Optional decoded options passed to the selected addon (requires `addon`) |
| `border` | `<width>[,<color>]` | Draw a solid border (`1..=1000` px) in a hex/`transparent` color (default white) around the output |
| `radius` | `0..=1000` | Round the output corners with an anti-aliased alpha mask |
| `pad` | `<all>` or `<v>,<h>` or `<t>,<r>,<b>,<l>` | Expand the canvas around the output using the `bg` color (default transparent) |
| `overlay` | `<path>[,<opacity>[,<anchor>[,<x>,<y>]]]` | Place an overlay asset from the source disk (signed URLs only; not supported on animated output) |
| `remote` | percent-encoded HTTPS URL | Fetch the source from an allowlisted remote origin (`IMAGE_REMOTE_HOSTS`) instead of the source disk; reuses the SSRF guards |
| `s` | 32-char lowercase hex | Required truncated HMAC-SHA256 signature |

### Expiring Links, Named Presets & `srcset`

```go
mgr := image.From(ctx)

// Link that stops working after a unix timestamp; Cache-Control max-age is capped to it.
expiring, _ := mgr.URLUntil("photos/hero.jpg", image.NewTransform().Width(800).Fit(image.FitCover), time.Now().Add(time.Hour).Unix())

// Configure presets via IMAGE_PRESETS or cfg.Presets, then reference them with `p=thumb`.
thumb, _ := mgr.PresetURL("photos/hero.jpg", "thumb", image.NewTransform()) // -> /img/photos/hero.jpg?p=thumb&s=...

// Responsive helpers return signed srcset strings. Widths/DPRs default to 320/640/960/1280 and 1x/2x/3x.
widths, _ := mgr.Srcset("photos/hero.jpg", image.NewTransform().Fit(image.FitCover), nil)
dpis, _ := mgr.SrcsetDPR("photos/hero.jpg", image.NewTransform().Fit(image.FitCover), nil)
```

A preset expands before the cache key is hashed, so a preset URL and its explicit equivalent share one cache file, and `exp` is omitted from the cache key so different expiry links reuse the same derivative. In `IMAGE_PRESETS_ONLY=true` mode only `p`, `exp`, and `s` are accepted; raw `w`/`h`/`filter`/... params return `400`, which prevents cache-busting with arbitrary signed variants.

### Derivative Aliases

When the served format differs from the negotiated one — animated fallbacks (`fm=auto` + `Accept: image/webp` serving an animated GIF) and the non-sRGB ICC fallback (AVIF → WebP) — the route writes a tiny `{key_hash}.alias` file beside the derivative. It holds `<format> <serve_hash>` on one ASCII line (and is mirrored in the in-memory cache when enabled), so repeat requests resolve to the real cached derivative and return `304` or the bytes without fetching the source again. Aliases live in the same cache directory, so `image:clear` removes them, and a changed source (size/mtime) produces a new `key_hash` that never reuses a stale alias.

### Clearing Cached Derivatives

```sh
go run . image:clear                   # Clear entire cache directory
go run . image:clear photos/hero.jpg   # Clear derivatives for a specific image or folder
```

### Compression & Delivery Parity (`q=auto*`, PNG, `pos=smart`, `trim`, CDN tags, ThumbHash)

```go
// Perceptual auto-quality: smallest quality meeting the tier's perceptual target.
t := image.NewTransform().Width(800).Fit(image.FitCover).AutoQuality(image.AutoQualityEco)

// Smart attention crop and auto-trim run before the resize/cover step. With the libvips driver
// (IMAGE_DRIVER=vips) they use libvips' native smartcrop (attention) and find_trim; the pure
// driver uses the in-tree saliency focal point and edge scanner.
smart := image.NewTransform().Width(400).Height(400).Fit(image.FitCover).Position(image.Smart)
trimmed := image.NewTransform().Width(300).Trim(25)

// PNG is palette-quantized (median cut + Floyd–Steinberg dithering for opaque images, per-entry
// alpha, best-compression DEFLATE) only when a quality below 100 is requested: q=1..99 or q=auto*
// in the URL, or Quality()/Encode() in code. Without one, and at q=100, PNG stays 32-bit lossless.
// PNGs that keep an ICC profile also stay lossless.
thumb, _ := img.Encode(image.PNG, 80)

// ThumbHash LQIP: ~25 bytes, Base64, and a ready-to-use blurred data URI.
hash := img.ThumbHash()
placeholder, _ := img.ThumbHashDataURI()
```

Set `IMAGE_CACHE_TAGS=true` to add `Cache-Tag: img,img:<sha256-prefix>` and the equivalent
`Surrogate-Key` on both `200` and `304`, so a CDN can purge every variant of one source image in a
single API call.

The Go auto-quality search scores probes with an in-tree windowed SSIM (8×8 luma windows) mapped
to a 0..100 scale as `100 - 1000 × (1 - SSIM)`, so the tier targets 70 / 80 / 88 correspond to a
mean SSIM of 0.970 / 0.980 / 0.988. Rust scores with SSIMULACRA2 instead, so the two may pick
slightly different qualities for the same image; the signed URL contract is still byte-identical.
If no probe reaches the target, the highest-quality probe is served.

---

## Configuration

All settings load automatically from `IMAGE_*` environment variables and can be overridden via `image.New(func(cfg *image.Config) { ... })`:

| Env Var | Default | Description |
| --- | --- | --- |
| `IMAGE_MAX_PIXELS` | `40000000` | Maximum decoded or output pixel count (`w * h`) |
| `IMAGE_MAX_DIMENSION` | `4000` | Maximum requested width or height after `dpr` |
| `IMAGE_QUALITY` | `80` | Default lossy encoding quality (`1..100`) |
| `IMAGE_FORMAT` | source ext / `jpg` | Default output format when `fm` is omitted |
| `IMAGE_SIGN_KEY` | `APP_KEY` | HMAC-SHA256 signing key |
| `IMAGE_SOURCE_DISK` | default disk | Storage disk for source images |
| `IMAGE_CACHE_DISK` | default disk | Storage disk for cached derivatives |
| `IMAGE_CACHE_PATH` | `.image-cache` | Subdirectory inside cache disk |
| `IMAGE_MAX_AGE` | `31536000` | `Cache-Control` `max-age` seconds |
| `IMAGE_PRIVATE` | `false` | Emit `Cache-Control: private` instead of `public, immutable` |
| `IMAGE_ROUTE` | `/img` | Route prefix (set empty string `""` to disable automatic route) |
| `IMAGE_PRESETS` | none | Named presets: `name=query` pairs separated by `;` (e.g. `thumb=w=200&h=200&fit=cover&fm=auto`). Names must match `[A-Za-z0-9_.-]+`; definitions may not contain `p`, `s`, or `exp` (set expiry per link instead) |
| `IMAGE_PRESETS_ONLY` | `false` | Reject raw visual params and only allow `p`/`exp` (with `s`) |
| `IMAGE_MEMORY_CACHE_BYTES` | `0` (off) | Byte budget for an optional in-memory derivative LRU; when set, also enables a 2s source-metadata cache so warm requests skip storage entirely |
| `IMAGE_AVIF_SPEED` | `8` | AVIF encode speed `0` (slowest/best) .. `10` (fastest); mirrors the Rust sibling |
| `IMAGE_STRIP_ICC` | `false` | Strip ICC colour profiles from output by default (override per link with `icc=keep`) |
| `IMAGE_MAX_FRAMES` | `200` | Maximum frames decoded/resized for an animated GIF; more frames (or total pixels across frames above `IMAGE_MAX_PIXELS`) return `422` |
| `IMAGE_DRIVER` | `pure` | Codec backend: `pure` (zero-CGO, default) or `vips` (requires a build with `-tags vips` and libvips ≥ 8.15) |
| `IMAGE_CACHE_TAGS` | `false` | Emit deterministic `Cache-Tag` and `Surrogate-Key` headers (`img,img:<sha256-prefix-of-path>`) on `200`/`304` for one-call CDN purges |
| `IMAGE_AUTO_WIDTHS` | `320,640,960,1280` | Responsive width breakpoints for `w=auto` (comma separated) |
| `IMAGE_REMOTE_HOSTS` | none | Comma-separated host allowlist for signed `remote=` source URLs (exact or `*.example.com`); empty disables remote sources |

### Metadata & animation limitations

- EXIF/XMP is never re-encoded. Animated pass-through strips WebP `EXIF`/`XMP ` chunks and GIF `XMP DataXMP` application extensions (keeping `NETSCAPE2.0` and other blocks), and strips `ICCP` with `icc=strip`. A malformed container that cannot be walked to its end is refused rather than served unsanitised.
- The pure-Go driver keeps ICC for JPEG/PNG/WebP. The `gen2brain/avif` encoder does not embed ICC profiles, so when `fm=auto` (including presets and the default `IMAGE_FORMAT`) resolves to AVIF while `icc` is kept and the source carries a non-sRGB profile (Display P3, Adobe RGB, …), the route serves WebP instead so colours are preserved. An explicit `fm=avif` is still honoured and drops the profile (documented limitation); `icc=strip` makes AVIF safe.
- Animated GIF and WebP are resized frame-by-frame; `fm=webp` produces animated WebP and `fm=gif` produces animated GIF. Negotiated/defaulted formats keep animation instead of flattening.

> **Progressive JPEG / interlaced PNG:** supported with `progressive=true` when the optional [libvips driver](#optional-libvips-driver-throughput-builds) is active (`-tags vips` + `IMAGE_DRIVER=vips`). The default pure-Go stdlib encoders have no progressive encoder and return a clear `400` (`UnsupportedFormat`).

---

## Image drivers (built-in and custom)

A **driver** is the codec backend: it reads the image header, decodes bytes into pixels, and encodes pixels back into JPEG/PNG/WebP/AVIF/GIF/BMP. Crop, resize, filters and the signed URL contract are the same whichever driver you use.

| Driver | How to select | Needs | Use it when |
| --- | --- | --- | --- |
| `pure` (default) | nothing, or `IMAGE_DRIVER=pure` | nothing (`CGO_ENABLED=0`) | you want one portable static binary, cross-compiles, Windows |
| `vips` (built-in, opt-in) | build with `-tags vips`, then `IMAGE_DRIVER=vips` | cgo + libvips ≥ 8.15 | you are throughput-bound and control the container/VM (~3× faster cold path) |
| your own | `cfg.Driver = myDriver{}` | whatever your driver needs | you need a codec or behaviour the built-ins don't have |

### Use the built-in libvips driver

1. Install libvips ≥ 8.15 ([commands below](#install-libvips)).
2. Build with cgo and the `vips` tag:

   ```sh
   CGO_ENABLED=1 go build -tags vips -o app .
   ```

3. Turn it on at runtime:

   ```sh
   IMAGE_DRIVER=vips ./app
   ```

That is all: the package initialises and hardens libvips once at boot, and the `/img` route and the fluent API (`image.From(r).Upload(...)`, `Load`, `Decode`) use it automatically. If the binary was built **without** `-tags vips`, boot fails with a "rebuild with `-tags vips`" error rather than quietly using the pure driver.

To choose the driver in code instead of the environment (a `configure` function runs after `IMAGE_DRIVER` is read, so it wins):

```go
app, err := laravel.New(laravel.Options{
	Packages: []laravel.Package{image.New(func(cfg *image.Config) {
		driver, err := image.NewVipsDriver() // returns an error in builds without -tags vips
		if err != nil {
			log.Fatal(err)
		}
		cfg.Driver = driver
	})},
})
```

Outside Laravel Go (for example in a CLI or a worker), pass the driver to the fluent API directly:

```go
driver, err := image.NewVipsDriver()
if err != nil {
	return err
}
img, err := image.FromBytesWithDriver(data, 40_000_000, driver)
if err != nil {
	return err
}
out, err := img.Cover(400, 400).Encode(image.WebP, 82)
```

### Write your own driver

Implement `image.Driver` and set it on the config:

```go
type Driver interface {
	Dimensions(data []byte) (width, height int, format image.Format, err error)
	Decode(data []byte, maxPixels uint64) (*image.DecodedImage, error)
	Encode(img *stdimage.NRGBA, format image.Format, quality int) ([]byte, error)
}
```

- `Dimensions` must read the header only; it powers the pre-decode `IMAGE_MAX_PIXELS` check. Embedding or delegating to `image.PureGoDriver{}` is the easiest way to reuse it.
- `Decode` must return an EXIF-upright `*image.NRGBA`, the detected `Format`, and the source ICC profile (or `nil`). Return a `422` error for images over `maxPixels`.
- Optional speed-ups: implement `image.HintedDecoder` (`DecodeWithHint`, result fits inside the box) and/or `image.CoverHintedDecoder` (`DecodeWithCoverHint`, result covers the box) to shrink on load. The route only passes a hint for pure downscales (no crop, filters or arbitrary rotation), so the hint can never change the output.

```go
type myDriver struct{ image.PureGoDriver } // reuse Dimensions/Decode, override Encode

func (myDriver) Encode(img *stdimage.NRGBA, format image.Format, quality int) ([]byte, error) {
	if format == image.JPEG {
		return encodeWithMozJPEG(img, quality) // your encoder
	}
	return image.PureGoDriver{}.Encode(img, format, quality)
}

image.New(func(cfg *image.Config) { cfg.Driver = myDriver{} })
```

### Custom transformations

Hook custom pixel algorithms via `image.Transformation`; they run on any driver:

```go
img.Transform(image.TransformationFunc(func(n *stdimage.NRGBA) error {
	for i := 0; i < len(n.Pix); i += 4 {
		n.Pix[i] = min(255, n.Pix[i]+30)
	}
	return nil
}))
```

---

## Optional libvips driver (throughput builds)

The module ships an **opt-in** libvips driver built on [`github.com/cshum/vipsgen`](https://github.com/cshum/vipsgen) (MIT). It is compiled in only behind the `vips` build tag and used only when `IMAGE_DRIVER=vips` is set. The default build, the default driver and the default CI jobs stay pure Go with `CGO_ENABLED=0`.

The driver implements the same `image.Driver` interface (dimensions, decode, decode-with-hint, encode). Decode uses libvips shrink-on-load (JPEG DCT scaling and `thumbnail_buffer`), while resize and filters still run in our own code. Encoding uses libvips savers for JPEG, PNG and WebP and libheif (AV1) for AVIF. GIF and BMP fall back to the pure encoder.

### Install libvips

| Platform | Command |
| --- | --- |
| Debian/Ubuntu | `apt-get install -y libvips-dev` |
| Alpine | `apk add vips-dev` |
| macOS (Homebrew) | `brew install vips pkg-config` |
| Docker | install `libvips-dev` in the build stage, `libvips` in the runtime stage |

Requires **libvips ≥ 8.15** (Ubuntu 24.04+, Debian 13 "trixie"+, Alpine 3.20+, current Homebrew; Debian 12 and Ubuntu 22.04 ship older versions); the version is checked at boot and a clear error is returned if it is older. On macOS you may also need `export CGO_CFLAGS_ALLOW="-Xpreprocessor"` for the cgo build.

### Build and enable

See [Use the built-in libvips driver](#use-the-built-in-libvips-driver) for the steps and the in-code option. A Docker example:

```dockerfile
FROM golang:1.27 AS build
RUN apt-get update && apt-get install -y libvips-dev
WORKDIR /src
COPY . .
RUN CGO_ENABLED=1 go build -tags vips -o /app .

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends libvips42t64 && rm -rf /var/lib/apt/lists/*
COPY --from=build /app /app
ENV IMAGE_DRIVER=vips
ENTRYPOINT ["/app"]
```

`IMAGE_DRIVER=vips` in a binary built **without** `-tags vips` (or with `CGO_ENABLED=0`) **fails at boot** with a message telling you to rebuild; it never silently falls back to the pure driver. Go's default `go build`, `CGO_ENABLED=0`, and the cross-builds stay byte-for-byte unaffected because the vips code is excluded by the build tag.

### Security hardening

libvips is opt-in partly because it loads many formats. When selected, the driver:

- calls `vips_block_untrusted_set(TRUE)` and blocks the svg/pdf/magick/tiff/raw/mat/fits/jxl loaders;
- only ever dispatches to format-specific loaders for jpeg, png, webp, gif and heif/avif (bmp is decoded by the pure driver);
- runs libvips with the operation cache off and concurrency 1 per operation, since our CPU semaphore already bounds parallelism;
- keeps every behavioural guarantee of the pure driver: pre-decode `IMAGE_MAX_PIXELS` check from the header, EXIF auto-orientation, ICC kept by default (`icc=strip` drops it), EXIF/XMP/GPS always stripped, the same animated-image semantics and error mapping (400/403/404/422). The signed-URL contract is unchanged.

### When to choose it

Choose `IMAGE_DRIVER=vips` when you are throughput-bound and can ship a C dependency (a container or VM you control). Keep the pure driver when you need a single portable static binary, `CGO_ENABLED=0`, or a Windows/cross-compiled build.

> **Licence:** libvips is LGPL-2.1 and is dynamically linked when you build with `-tags vips`; this module stays MIT.

---

## Addons & plugins

Optional capabilities (such as background removal via a sidecar/model, branded filters or custom ML post-processing) can be registered as named addons without adding dependencies to the core library:

```go
type removeBg struct{}

func (removeBg) Name() string { return "removebg" }
func (removeBg) Apply(ctx context.Context, img *image.Image, options string) (*image.Image, error) {
    // Call your sidecar/model here and return an image with alpha.
    return img, nil
}

if err := image.RegisterAddon(removeBg{}); err != nil {
    return err
}
```

Enable it with the signed URL `addon=removebg` plus optional `addon_opt=<percent-encoded value>` (for example `addon=removebg&addon_opt=mode%3Dfast`), or fluently with `img.ApplyAddon(ctx, "removebg", "mode=fast")`. Addons run after the standard transform/overlay and before encoding; the derivative cache and metrics apply automatically. Unknown addons return `400`, and animated output requires `anim=first` when an addon is selected. Addon plugins are opt-in at runtime: register them at boot, keep heavy sidecars/queues outside request hot paths, and cache the result.

## Observability, warming & shared cache

- **Metrics:** the route tracks requests, cache hits/misses, transforms, errors and bytes served. Read a snapshot with `laravel_image::metrics()` (Rust) or `manager.Metrics()` (Go); reset with `reset_metrics()` / `manager.ResetMetrics()`.
- **Prewarming:** run `laravel image:warm <path> [query]` (Rust) or `go run . image:warm <path> [query]` (Go) to generate and cache a derivative through the same signed-route pipeline before traffic arrives.
- **Shared/distributed cache:** point `IMAGE_CACHE_DISK` at a shared object-store disk (S3/R2/GCS) so every app node reuses the same derivatives; keep `IMAGE_MEMORY_CACHE_BYTES` as a per-node hot LRU and use `Cache-Tag`/`Surrogate-Key` for CDN purges.

## Performance

### At a glance

Cold cache miss, 6 MP (3000×2000) JPEG source, Apple M3 Max. Lower is better.

| Cover 400×400 → | Original Go (`0187329`) | Pure Go today | libvips driver | Rust sibling |
| --- | :---: | :---: | :---: | :---: |
| JPEG q82 | 169.9 ms | 73.2 ms | **24.6 ms** | 25.7 ms |
| WebP q82 | 171.4 ms | 74.5 ms | **34.2 ms** | — |
| AVIF q82 | — | 133 ms | **38.7 ms** | — |
| Cache hit (in-memory LRU) | — | **19 µs** | 19 µs | — |

- The pure driver is now **2.3× faster** than the first release and on par with `disintegration/imaging`.
- The libvips driver is another **~3× faster** on the cold path, matching the Rust sibling, at the cost of a C dependency.
- Cache hits never decode, so they cost the same on every driver.

The details and reproduction commands follow.

[`benchmark_test.go`](benchmark_test.go) measures the exact decode → transform → encode pipeline the signed `/img` route executes on a cache miss. Reproduce it with:

```sh
go test -run '^$' -bench . -benchmem ./...
```

**Test rig:** Apple M3 Max (14 cores), macOS 26.3.1, Go 1.27.4, `CGO_ENABLED=0`. Source: a synthetic 3000×2000 (6.0 MP) JPEG at 1.79 MiB — a typical web hero photo. Re-run on this rig after AHL-700–703; the machine is shared, so expect ±10% run-to-run.

| Scenario | Before (`0187329`) | After (`a7eb886`) | Speed-up |
| --- | :---: | :---: | :---: |
| Decode 6 MP JPEG only | 108.4 ms | **68.8 ms** | 1.6× |
| Cover 400×400 → JPEG q82 | 169.9 ms | **73.2 ms** | 2.3× |
| Cover 400×400 → WebP q82 | 171.4 ms | **74.5 ms** | 2.3× |
| Cover 400×400 → AVIF q82 | — | **133 ms**¹ | — |
| Cover 400×400 + sharpen + contrast + warm → WebP q82 | 177.1 ms | **76.2 ms** | 2.3× |
| Thumbnail 200×200 → WebP q80 | 174.5 ms | **70.8 ms** | 2.5× |
| Cover 400×400 → JPEG q82, Display-P3 source (ICC kept) | — | **72.4 ms** | — |

¹ Go AVIF encoding is ~2× the JPEG path. `gen2brain/avif` runs libavif compiled to WebAssembly under `wazero` so the build stays `CGO_ENABLED=0`: no C dependency, but noticeably slower than native `ravif` in Rust. The first call also pays a one-off ~0.6 s WASM-compile cost. Since `fm=auto` now prefers AVIF (matching Rust), this is the cost of the default negotiated format on Go — keep `fm=webp`/`fm=jpg` for latency-critical paths until a native or faster AVIF encoder lands.

### libvips driver (optional, `-tags vips`)

Same rig, same 6 MP JPEG source, same cold “decode → cover 400×400 → q82” pipeline. Pure rows use `CGO_ENABLED=0`; vips rows use `CGO_ENABLED=1 -tags vips` with libvips 8.18.4 and `IMAGE_DRIVER=vips`:

| Scenario | Pure Go | libvips | Speed-up |
| --- | :---: | :---: | :---: |
| Cover 400×400 → JPEG q82 | 73.3 ms | **24.6 ms** | 3.0× |
| Cover 400×400 → WebP q82 | 74.8 ms | **34.2 ms** | 2.2× |
| Cover 400×400 → AVIF q82 | 132.2 ms | **38.7 ms** | 3.4× |

The JPEG path is DCT shrink-on-load (power-of-two factor) followed by a small final resize; WebP/AVIF use `thumbnail_buffer`. Per-request allocations also fall sharply for JPEG (≈35 MB → ≈14 MB). The **≤ 30 ms** AHL-708 target for cold cover → JPEG is met at 24.6 ms. Reproduce with `CGO_ENABLED=1 go test -tags vips -run '^$' -bench 'BenchmarkVips' ./...`.

What changed to close the gap:

- **Row-parallel `YCbCr`/`Gray`/`RGBA` → `NRGBA` conversion** with no extra copy for already-`NRGBA` sources, replacing the single-threaded generic `draw.Draw` path (this was most of the decode gap).
- **Shrink-on-load** in the resampler: for downscales ≥2×, box-reduce by the largest integer factor in parallel, then finish with a final Catmull-Rom pass (the libvips `shrink` + `reduce` approach).
- **Rotate/flip after resizing** for right-angle rotations (target dimensions are swapped for 90°/270°), so only the output-sized pixels are transformed.
- **Opaque-aware JPEG encoding** (no full white-flatten copy) and a **`sync.Pool`** for encode scratch buffers.
- The source is fetched **before** taking a CPU slot, so slow storage no longer blocks processing.
- The singleflight job runs on `context.WithoutCancel` + timeout, so a disconnecting first client no longer fails every waiter.

### Cache-hit and AHL-702 code paths

[`benchmark_route_test.go`](benchmark_route_test.go) drives the real `/img` handler (HMAC verify → cache lookup → response) rather than the fluent API:

```sh
go test -run '^$' -bench 'Route|Animated' ./...
```

| Path | M3 Max | Linux, AMD EPYC (4 vCPU)¹ |
| --- | :---: | :---: |
| Cache hit, cache disk only (`IMAGE_MEMORY_CACHE_BYTES=0`) | 130 µs | 378 µs |
| Cache hit, in-memory LRU (`IMAGE_MEMORY_CACHE_BYTES` set) | **19 µs** | **74 µs** |
| Animated GIF pass-through, cold (identity transform) | — | 1.0 ms |
| Animated GIF → first frame → cover 200×200 → GIF, cold | — | 17.7 ms |

¹ The animated rows are cache misses: the memory LRU is off and the cache disk is cleared before every request. They were measured on a different machine than the M3 Max tables, so the cache-hit rows are repeated there for scale. The fixture is a 10-frame 800×600 GIF.

The in-memory LRU removes the source metadata stat and cache-disk read, making a warm request ~5–7× cheaper; on S3 the saving is larger still. Pass-through serves the container without decoding it, so it costs about one cache-disk write more than a disk cache hit. The first-frame path decodes one 800×600 frame and re-encodes a GIF; that is new work, not a slowdown of an existing path. The ICC row above matches the non-ICC path, so AHL-702 added no measurable cost to the regular cold path.

### Same-language comparison

The identical “decode → cover 400×400 → JPEG q82” pipeline using [`disintegration/imaging`](https://github.com/disintegration/imaging) (the most widely used pure-Go image library, Lanczos resampling):

| Implementation | Decode only | Decode + cover 400×400 → JPEG q82 |
| --- | :---: | :---: |
| `disintegration/imaging` | 65.0 ms | 72.8 ms |
| **`solutionforest/laravel-image-go`** | 68.8 ms | **73.2 ms** |

Decode is now within ~5% of `imaging`, and the full cold path is **on par** with it. The wide-kernel resample that previously ran over all 6 MP is gone (integer box-reduce first); the remaining decode cost is the portable `image/jpeg` entropy decode, which is the floor for a pure-Go build.

### Cross-language comparison

Same machine, same 3000×2000 JPEG, same “cover 400×400 → JPEG q82” workload, against the Rust sibling (which uses JPEG shrink-on-load):

| Implementation | Latency | Relative |
| --- | :---: | :---: |
| Rust (`laravel-image-rust`, shrink-on-load) | **25.7 ms** | **1.0×** |
| Go (`laravel-image-go`, this repo, pure driver) | 73.2 ms | 2.8× slower |
| Go (`laravel-image-go`, libvips driver, `-tags vips`) | **24.6 ms** | ~1.0× |

**Reading the numbers:** the Go cold path is now decode-bound — the stdlib `image/jpeg` entropy decode of 6 MP is most of the ~69 ms, and the resample/encode additions are single digits. The AHL-700 target of **Go cold cover ≤ 80 ms is met** (73.2 ms, on par with `imaging`). After the first request the `/img` route serves the cached derivative without decoding (weak `ETag` + disk cache + `singleflight`); set `IMAGE_MEMORY_CACHE_BYTES` to also serve warm derivatives from an in-memory LRU and skip storage round-trips entirely.

For native-code pipelines (`imgproxy`/`imagor` built on `libvips`), the zero-CGO path still trades some decode speed for portable, dependency-free binaries. These are single-machine micro-benchmarks for regression tracking, not absolute server capacity.

### Compression benchmark (`q=auto*`, PNG, JPEG/WebP/AVIF)

Generated deterministically by the gated test [`compression_bench_test.go`](compression_bench_test.go)
from a 3-image synthetic corpus (a 6 MP photo, a 1440×900 UI screenshot, and a 512×512 transparent
icon). No third-party images are used, so the corpus is reproducible and licence-clean. Quality is
the package's **windowed SSIM on a 0–100 scale** (`SSIM × 100`, 8×8 luma windows), measured after
compositing both the source and the output onto white so a flattened format (JPEG) compares fairly
with alpha-carrying ones. `q=auto*` rows use WebP.

| Image | Variant | Size (KB) | SSIM ×100 |
| --- | --- | ---: | ---: |
| 6 MP photo | PNG lossless | 2696.4 | 100.0 |
| 6 MP photo | PNG q=80 | 1775.2 | 80.7 |
| 6 MP photo | JPEG q=85 | 272.8 | 99.6 |
| 6 MP photo | WebP q=85 | 79.8 | 98.8 |
| 6 MP photo | AVIF q=85 | 113.0 | 99.6 |
| 6 MP photo | WebP q=auto:eco | 36.2 | 97.9 |
| 6 MP photo | WebP q=auto | 38.5 | 98.1 |
| 6 MP photo | WebP q=auto:best | 47.7 | 98.8 |
| UI screenshot | PNG lossless | 27.5 | 100.0 |
| UI screenshot | PNG q=80 | 4.8 | 99.9 |
| UI screenshot | JPEG q=85 | 65.9 | 99.9 |
| UI screenshot | WebP q=85 | 12.6 | 99.5 |
| UI screenshot | AVIF q=85 | 4.9 | 100.0 |
| UI screenshot | WebP q=auto:eco | 9.2 | 99.4 |
| UI screenshot | WebP q=auto | 9.2 | 99.4 |
| UI screenshot | WebP q=auto:best | 9.2 | 99.4 |
| transparent icon | PNG lossless | 15.6 | 100.0 |
| transparent icon | PNG q=80 | 2.9 | 98.7 |
| transparent icon | JPEG q=85 | 10.7 | 99.7 |
| transparent icon | WebP q=85 | 18.0 | 99.8 |
| transparent icon | AVIF q=85 | 7.5 | 99.8 |
| transparent icon | WebP q=auto:eco | 17.9 | 99.8 |
| transparent icon | WebP q=auto | 17.9 | 99.8 |
| transparent icon | WebP q=auto:best | 17.9 | 99.8 |

Reproduce with:

```sh
COMPRESSION_BENCH=1 go test -run TestCompressionBenchmarkTable -v .
```

The test is skipped unless `COMPRESSION_BENCH` is set, so the normal suite stays fast. Note the Go
`q=auto` search uses a steeper `100 - 1000×(1-SSIM)` mapping internally to spread out the narrow
0.97–0.99 band; the table reports raw `SSIM × 100` because that mapping saturates at 0 for palette
PNG. Sizes are deterministic for the pinned codec versions.

---

## Quality & Testing

This module enforces maximum-strictness static analysis in `.golangci.yml` and GitHub Actions:

- `golangci-lint` v2 with **50+ strict linters** (`errcheck` incl. blank & type assertions, `govet` enable-all + `shadow`, `staticcheck` all, `gosec`, `gocritic`, `revive`, `errorlint`, `nilerr`, `nilnil`, `noctx`, `exhaustive`, `modernize`, `testableexamples`, etc.) — **0 issues, 0 `//nolint` suppressions**
- Race detector (`-race`), statement coverage tracking (~90%), and `CGO_ENABLED=0` cross-platform builds (Linux, macOS, Windows)
- A separate `vips` CI job installs libvips and runs build, lint and `-race` tests with `-tags vips`; the default jobs still need no C libraries
- Automated `govulncheck` vulnerability scanning

Run the full local verification suite:

```sh
golangci-lint run ./...
go vet ./...
go test -race -count=1 -covermode=atomic ./...
CGO_ENABLED=0 go test -count=1 ./...
govulncheck ./...
```

---

## Sibling Repository

- Rust (`laravel-rust`): [`solutionforest/laravel-image-rust`](https://github.com/solutionforest/laravel-image-rust)

## CDN deployment recipes & migration guide

### Put a CDN in front

- **Cloudflare:** create a Cache Rule for `/img/*` with Edge TTL respecting origin `Cache-Control`; enable `Vary: Accept` handling (Cloudflare respects `Vary` by default for cache keys; if using client hints for `w=auto`, also vary on the sent hint headers). Purge by URL, or by Cache-Tag on plans that support tag purge.
- **Fastly:** cache `/img/*` with query-string caching enabled, forward `Accept` and the `Sec-CH-*`/`Width` headers when using `fm=auto`/`w=auto`, and purge with the `Surrogate-Key` header emitted when `IMAGE_CACHE_TAGS=true`.
- **CloudFront:** use a managed/custom cache policy that includes all query strings (signed transform params live in the query), forwards `Accept` and client-hint headers, and sets a long TTL matching `IMAGE_MAX_AGE`; invalidate `/img/*` or purge by tag where supported.
- Keep the derivative cache on a shared disk (`IMAGE_CACHE_DISK`) for multi-node origins, and use `image:warm` after deploys or content changes.

### Parameter migration map

| Platform parameter | laravel-image equivalent |
| --- | --- |
| Imgix `w`, `h`, `dpr` | `w`, `h`, `dpr` |
| Imgix `fit=crop` / `crop=faces` / `fp-x/fp-y` | `fit=cover` + `pos=face` / `pos=smart` / `pos=fx,fy` |
| Imgix `auto=format,compress`, `q` | `fm=auto`, `q=auto` (or `q=1..100`) |
| Imgix `trim` | `trim=true` or `trim=1..100` |
| Imgix `mark` / `blend` | `overlay` (path/opacity/anchor/offsets) |
| Cloudinary `w_`, `h_`, `c_fill`, `g_auto`/`g_face` | `w`, `h`, `fit=cover`, `pos=smart`/`pos=face` |
| Cloudinary `f_auto`, `q_auto` | `fm=auto`, `q=auto`/`auto:eco`/`auto:best` |
| Cloudinary `e_trim` | `trim=true` |
| Cloudflare `width`, `height`, `fit=cover`, `gravity=auto` | `w`, `h`, `fit=cover`, `pos=smart` (or `pos=face`) |
| Cloudflare `format=auto`, `quality=high` | `fm=auto`, `q=auto:best` |
| Cloudflare `dpr` | `dpr` (1..4) |
| Cloudflare `trim=color` | `trim=true` |
| Platform signed URL tokens | `s` HMAC-SHA256 + optional `exp`, or presets-only mode |

**Format note:** JPEG, PNG, WebP, GIF, BMP, AVIF and TIFF are supported. HEIC and SVG are intentionally rejected without a sanctioned decoder/rasterizer; convert them upstream or use a dedicated media pipeline.

## License

MIT — Copyright (c) 2026 Solution Forest Limited. See [LICENSE](LICENSE).
