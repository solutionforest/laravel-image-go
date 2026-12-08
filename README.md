# Laravel Image for Go (`solutionforest/laravel-image-go`)

Dynamic image manipulation library for [Laravel Go](https://laravel.com/go) — combining a fluent **Laravel PHP 13 `Illuminate\Image`-parity API**, parallel pure-Go color adjustments & preset filters, zero-CGO WebP encoding, and a **signed on-the-fly dynamic URL route** (`GET /img/{path...}`) whose canonical URL grammar and HMAC-SHA256 signatures match [`solutionforest/laravel-image-rust`](https://github.com/solutionforest/laravel-image-rust) byte-for-byte.

- **License:** MIT
- **Default engine:** 100% zero-CGO (`CGO_ENABLED=0` friendly) supporting JPEG, PNG, WebP (lossy & lossless via `gen2brain/webp`), GIF, and BMP with EXIF auto-orientation and pluggable `Driver` interface for optional `libvips` (`cshum/vipsgen`).

## Installation

```bash
go get github.com/solutionforest/laravel-image-go
```

Register `image.New()` in your Laravel Go application:

```go
import (
	laravel "go.laravel.com"
	image "github.com/solutionforest/laravel-image-go"
)

laravel.Options{
	Packages: []laravel.Package{image.New()},
}
```

## 1. Fluent Manipulation API

```go
img, err := image.From(r).Upload(form.Avatar)
if err != nil {
	return web.Fail(err)
}

path, err := img.
	CoverAt(400, 400, image.Focal(0.5, 0.3)).
	Sharpen(15).
	Contrast(10).
	Filter(image.FilterWarm).
	ToWebP().
	Quality(82).
	StorePublicly(r, nil, "avatars")
```

Or return directly as an HTTP response:

```go
return img.Cover(256, 256).Filter(image.FilterNoir).ToWebP().Quality(80).Response()
```

### Supported Operations
- **Sources:** `FromUpload`, `FromStorage`, `FromPath`, `FromBytes`, `FromBytesWithLimit`, `FromBase64` (raw or `data:` URI), `FromReader`, `NewCanvas`, `NewCanvasWithColor`, plus `image.From(ctx).Upload/Load/Decode`
- **Geometry:** `Resize`, `Scale`, `ScaleDown`, `Cover`, `CoverAt` (anchors or `Focal(x, y)`), `Contain` / `ContainAt` (hex or `DominantBackground()`), `Crop`
- **Transforms & Filters:** `Orient`, `Rotate` (90/180/270 or arbitrary angle with hex/`dominant` fill), `FlipHorizontal`, `FlipVertical`, `Sharpen(0..100)`, `Contrast(-100..100)`, `Brightness(-100..100)`, `Gamma(0.1..10.0)`, `Saturation(-100..100)`, `Blur(0..100)`, `Pixelate(1..100)`, `Colorize(r, g, b)`, `Grayscale`, `Sepia`, `Invert`, `Filter(FilterWarm | FilterCool | FilterVivid | FilterVintage | FilterNoir | FilterGrayscale | FilterSepia | FilterInvert)`, `Place` (watermark), `When` / `Unless`
- **Extensibility:** `WithDriver(Driver)` and `Transform(Transformation)`
- **Inspection & Outputs:** `Width`, `Height`, `Dimensions`, `DominantColor`, `MimeType`, `Extension`, `ToWebP`, `ToJPG`/`ToJPEG`, `ToPNG`, `ToGIF`, `ToBMP`, `Quality`, `Optimize`, `Encode`, `Bytes`, `Base64`, `DataURI`, `Save`, `Store`, `StoreAs`, `StorePublicly`, `StorePubliclyAs`, `Response`

## 2. Dynamic On-the-Fly Signed URL Route

`image.New()` mounts `GET /img/{path...}` on Laravel Go's bare router (no session/CSRF overhead) with HMAC-SHA256 verification, decompression-bomb protection, disk caching, weak `ETag` + `304 Not Modified`, `singleflight` deduplication, `GOMAXPROCS` concurrency limiting, `Accept` header format negotiation (`fm=auto` + `Vary: Accept`), and an `image:clear [path]` CLI command.

```go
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
// => /img/photos/hero.jpg?w=800&h=600&dpr=2&fit=cover&pos=0.50,0.30&sharpen=15&contrast=10&filter=warm&fm=auto&q=82&s=...
```

### Dynamic URL Query Parameters (Shared Go + Rust Spec)

| Param | Values | Notes |
| --- | --- | --- |
| `w`, `h` | positive integer | CSS pixels (multiplied by `dpr`) |
| `dpr` | `1..4` | Default `1` (omitted) |
| `fit` | `scale-down`, `scale`, `cover`, `contain`, `resize` | Default `scale-down` |
| `pos` | `center`, `top`, `bottom`, `left`, `right`, `top-left`, `top-right`, `bottom-left`, `bottom-right`, or `fx,fy` (`0.00..1.00`) | Default `center` |
| `crop` | `w,h,x,y` | Explicit pre-resize pixel crop |
| `bg` | `dominant` or hex (`ffffff`, `ff000080`) | Background for `contain` and `rot` |
| `rot` | `-359..359` | Clockwise rotation degrees |
| `flip` | `h`, `v`, `hv` | Horizontal / vertical / both |
| `sharpen` | `1..100` | Unsharp mask strength |
| `contrast` | `-100..100` | Contrast adjustment |
| `brightness` | `-100..100` | Brightness adjustment |
| `gamma` | `0.1..10.0` | Gamma correction |
| `saturation` | `-100..100` | Saturation adjustment |
| `blur` | `1..100` | Gaussian blur |
| `pixelate` | `1..100` | Mosaic block size |
| `filter` | comma-separated presets (`grayscale`, `sepia`, `invert`, `warm`, `cool`, `vivid`, `vintage`, `noir`) | Applied in order |
| `fm` | `auto`, `jpg`, `png`, `webp`, `avif`, `gif`, `bmp` | `auto` negotiates WebP → fallback + `Vary: Accept` |
| `q` | `1..100` | Encoding quality |
| `s` | 32-char lowercase hex | Required HMAC-SHA256 signature |

Clear cached derivatives via CLI:

```sh
go run . image:clear
go run . image:clear photos/hero.jpg
```

## Configuration (`IMAGE_*`)

| Env Var | Default | Description |
| --- | --- | --- |
| `IMAGE_MAX_PIXELS` | `40000000` | Max decoded or output pixel count |
| `IMAGE_MAX_DIMENSION` | `4000` | Max requested width/height after `dpr` |
| `IMAGE_QUALITY` | `80` | Default lossy quality |
| `IMAGE_FORMAT` | path ext / `jpg` | Default output format when `fm` is omitted |
| `IMAGE_SIGN_KEY` | `APP_KEY` | HMAC-SHA256 signing key |
| `IMAGE_SOURCE_DISK` | default disk | Storage disk for source images |
| `IMAGE_CACHE_DISK` | default disk | Storage disk for cached derivatives |
| `IMAGE_CACHE_PATH` | `.image-cache` | Subdirectory on cache disk |
| `IMAGE_MAX_AGE` | `31536000` | `Cache-Control` `max-age` seconds |
| `IMAGE_PRIVATE` | `false` | Emit `Cache-Control: private` |
| `IMAGE_ROUTE` | `/img` | Route prefix (empty disables route registration) |

## License

MIT — Copyright (c) 2026 Solution Forest Limited.
