# Laravel Image for Go

[![CI](https://github.com/solutionforest/laravel-image-go/actions/workflows/ci.yml/badge.svg)](https://github.com/solutionforest/laravel-image-go/actions/workflows/ci.yml)
[![Security](https://github.com/solutionforest/laravel-image-go/actions/workflows/security.yml/badge.svg)](https://github.com/solutionforest/laravel-image-go/actions/workflows/security.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Go: 1.27+](https://img.shields.io/badge/go-1.27+-00ADD8.svg)](go.mod)
[![CGO: Zero](https://img.shields.io/badge/CGO-disabled%20friendly-brightgreen.svg)](.github/workflows/ci.yml)

**Dynamic, on-the-fly image manipulation for [Laravel Go](https://laravel.com/go).**

Crop, resize, sharpen, adjust contrast, and apply filters through either a fluent **Laravel PHP 13 `Illuminate\Image`-parity API** or a **signed HTTP transformation route** (`GET /img/{path...}`) whose canonical URL grammar and HMAC-SHA256 signatures match its Rust sibling [`solutionforest/laravel-image-rust`](https://github.com/solutionforest/laravel-image-rust) byte-for-byte.

> **Table of Contents**
> [Highlights](#highlights) · [Why This Library?](#why-this-library) · [Quick Start](#quick-start) · [Fluent API](#fluent-manipulation-api) · [Dynamic Signed URLs](#dynamic-on-the-fly-signed-urls) · [Configuration](#configuration) · [Extensibility](#custom-drivers--transformations) · [Quality & Testing](#quality--testing)

---

## Highlights

- **100% Zero-CGO by default (`CGO_ENABLED=0`)** — supports JPEG, PNG, lossy & lossless WebP (`gen2brain/webp`), GIF, and BMP with EXIF auto-orientation and goroutine-parallel color filters.
- **Laravel PHP 13 fluent parity** — `FromUpload`, `FromStorage`, `FromPath`, `FromBytes`, `FromBase64`, `CoverAt` (anchors & focal points), `Contain` (hex or automatic `DominantBackground()`), `Store` / `StoreAs` / `StorePublicly`, `When` / `Unless`, and `Response()`.
- **Full dynamic on-the-fly URL engine** — `GET /img/{path...}` mounted on Laravel Go's bare router (no session/CSRF overhead) with crop, resize, DPR, rotate, flip, sharpen, contrast, brightness, gamma, saturation, blur, pixelate, named presets (`warm`, `cool`, `vivid`, `vintage`, `noir`, `grayscale`, `sepia`, `invert`), and `fm=auto` (`Accept` WebP negotiation).
- **Production guardrails built in** — constant-time HMAC-SHA256 signature verification, strict query whitelist, pre-decode pixel limits (`IMAGE_MAX_PIXELS`), disk derivative caching, weak `ETag` + `304 Not Modified`, `singleflight` deduplication, `GOMAXPROCS` concurrency limiting, and `image:clear`.
- **Cross-language contract** — shares `contracts/golden-vectors.json` with [`solutionforest/laravel-image-rust`](https://github.com/solutionforest/laravel-image-rust), so Go and Rust services behind the same CDN generate and verify identical signed URLs.

---

## Why This Library?

Neither official `go.laravel.com` (v0.2) nor `laravel-rust` (v0.2) ships a first-party image manipulation package yet—Laravel's built-in `Illuminate\Image` is PHP-only and does not include a dynamic URL route or rich color filters.

| Capability | Laravel PHP `Image` | Community Go Packages | `solutionforest/laravel-image-go` |
| --- | :---: | :---: | :---: |
| Runs natively in Laravel Go (`go.laravel.com`) | No (PHP) | Yes | **Yes** |
| Fluent Laravel API (`FromUpload`, `FromStorage`, `Store*`, `DominantColor`) | Yes | Yes | **Yes** |
| Signed `/img/{path...}` with crop, sharpen, contrast & filters | No | No | **Full pipeline** |
| `fm=auto` (`Accept` WebP negotiation + `Vary: Accept`) | No | No | **Yes** |
| Disk cache + `singleflight` + weak `ETag`/304 + `image:clear` | No | No | **Yes** |
| Pluggable `Driver` (e.g. `libvips`) & custom `Transformation` hooks | Yes | No | **Yes** |
| Identical signed URL contract with Laravel Rust | No | No | **Yes (shared golden vectors)** |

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
g := image.NewCanvasWithColor(800, 600, image.RGB(18, 24, 38))
```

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
| `w`, `h` | positive integer | Target CSS pixels (multiplied by `dpr`) |
| `dpr` | `1..4` | Device pixel ratio (default `1`, omitted) |
| `fit` | `scale-down`, `scale`, `cover`, `contain`, `resize` | Resize strategy (default `scale-down`) |
| `pos` | `center`, `top`, `bottom`, `left`, `right`, `top-left`, `top-right`, `bottom-left`, `bottom-right`, or `fx,fy` (`0.00..1.00`) | Focal anchor for `cover` / `contain` |
| `crop` | `w,h,x,y` | Explicit pre-resize pixel crop |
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
| `fm` | `auto`, `jpg`, `png`, `webp`, `avif`, `gif`, `bmp` | `auto` negotiates WebP -> fallback + `Vary: Accept` |
| `q` | `1..100` | Lossy output quality |
| `s` | 32-char lowercase hex | Required truncated HMAC-SHA256 signature |

### Clearing Cached Derivatives

```sh
go run . image:clear                   # Clear entire cache directory
go run . image:clear photos/hero.jpg   # Clear derivatives for a specific image or folder
```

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

---

## Custom Drivers & Transformations

Swap in a custom codec backend (such as `libvips` via `cshum/vipsgen`) by implementing `image.Driver`, or hook custom pixel algorithms via `image.Transformation`:

```go
img.Transform(image.TransformationFunc(func(n *stdimage.NRGBA) error {
	for i := 0; i < len(n.Pix); i += 4 {
		n.Pix[i] = min(255, n.Pix[i]+30)
	}
	return nil
}))
```

---

## Quality & Testing

This module enforces maximum-strictness static analysis in `.golangci.yml` and GitHub Actions:

- `golangci-lint` v2 with **50+ strict linters** (`errcheck` incl. blank & type assertions, `govet` enable-all + `shadow`, `staticcheck` all, `gosec`, `gocritic`, `revive`, `errorlint`, `nilerr`, `nilnil`, `noctx`, `exhaustive`, `modernize`, `testableexamples`, etc.) — **0 issues, 0 `//nolint` suppressions**
- Race detector (`-race`), statement coverage tracking (~90%), and `CGO_ENABLED=0` cross-platform builds (Linux, macOS, Windows)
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

## License

MIT — Copyright (c) 2026 Solution Forest Limited. See [LICENSE](LICENSE).
