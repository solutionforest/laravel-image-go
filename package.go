package image

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/routing"
	"go.laravel.com/storage"
	"go.laravel.com/web"
)

// maxSourceBytes is the largest source image the dynamic route will read (64 MiB).
const maxSourceBytes int64 = 64 << 20

// Config controls image decoding limits, signed dynamic URLs, caching, and output defaults.
type Config struct {
	// MaxPixels limits source and output pixel count (IMAGE_MAX_PIXELS, default 40_000_000).
	MaxPixels uint64
	// MaxDimension limits requested width/height after dpr (IMAGE_MAX_DIMENSION, default 4000).
	MaxDimension int
	// Quality sets default lossy encoding quality 1..100 (IMAGE_QUALITY, default 80).
	Quality int
	// Format sets default output format when URL omits fm (IMAGE_FORMAT, default extension or jpg).
	Format Format
	// SignKey sets HMAC-SHA256 signing key (IMAGE_SIGN_KEY, falls back to APP_KEY).
	SignKey string
	// PreviousSignKeys lists earlier APP_PREVIOUS_KEYS used only to verify signatures, so links
	// signed before a key rotation keep working. New URLs are always signed with SignKey.
	PreviousSignKeys []string
	// SourceDisk names the storage disk for source images (IMAGE_SOURCE_DISK, default app disk).
	SourceDisk string
	// CacheDisk names the storage disk for cached derivatives (IMAGE_CACHE_DISK, default app disk).
	CacheDisk string
	// CachePath is the subdirectory on CacheDisk (IMAGE_CACHE_PATH, default ".image-cache").
	CachePath string
	// MaxAge sets Cache-Control max-age seconds (IMAGE_MAX_AGE, default 31536000).
	MaxAge int
	// Private emits Cache-Control: private (IMAGE_PRIVATE, default false).
	Private bool
	// Route sets the dynamic route prefix (IMAGE_ROUTE, default "/img"; empty disables route).
	Route string
	// Presets maps named URL presets used via `p=<name>` (IMAGE_PRESETS).
	Presets Presets
	// PresetsOnly rejects any non-preset visual parameter (IMAGE_PRESETS_ONLY, default false).
	PresetsOnly bool
	// MemCacheBytes bounds an optional in-memory derivative LRU in bytes
	// (IMAGE_MEMORY_CACHE_BYTES, default 0 = disabled). When enabled, a short-TTL source
	// metadata cache is enabled too, so warm requests skip storage entirely.
	MemCacheBytes int64
	// StripICC drops ICC colour profiles from output by default (IMAGE_STRIP_ICC, default false).
	StripICC bool
	// MaxFrames caps the frames decoded when resizing an animated source
	// (IMAGE_MAX_FRAMES, default 200).
	MaxFrames int
	// Driver overrides the default PureGoDriver (optional).
	Driver Driver
	// CacheTags emits deterministic CDN purge headers Cache-Tag and Surrogate-Key
	// (IMAGE_CACHE_TAGS, default false).
	CacheTags bool
	// AutoWidths lists the responsive width breakpoints used by w=auto
	// (IMAGE_AUTO_WIDTHS, comma separated; default 320,640,960,1280).
	AutoWidths []int
	// RemoteHosts allowlists hosts for signed remote= source URLs
	// (IMAGE_REMOTE_HOSTS, comma separated; empty disables remote sources).
	RemoteHosts []string
}

// DefaultConfig returns safe production defaults.
func DefaultConfig() Config {
	return Config{
		MaxPixels:    DefaultMaxPixels,
		MaxDimension: 4000,
		Quality:      DefaultQuality,
		CachePath:    ".image-cache",
		MaxAge:       31_536_000,
		Route:        "/img",
		MaxFrames:    200,
		Driver:       PureGoDriver{},
	}
}

// Validate checks configuration invariants at application startup.
func (c *Config) Validate() error {
	if c.MaxPixels == 0 {
		return errors.New("image: IMAGE_MAX_PIXELS must be greater than 0")
	}
	if c.MaxDimension <= 0 {
		return errors.New("image: IMAGE_MAX_DIMENSION must be greater than 0")
	}
	if c.Quality < 1 || c.Quality > 100 {
		return errors.New("image: IMAGE_QUALITY must be between 1 and 100")
	}
	if c.Route != "" && !strings.HasPrefix(c.Route, "/") {
		return errors.New("image: IMAGE_ROUTE must start with '/' or be empty")
	}
	trimmed := strings.Trim(c.CachePath, "/")
	if trimmed == "" || strings.ContainsRune(trimmed, '\\') {
		return errors.New("image: IMAGE_CACHE_PATH must be a relative directory below the disk root")
	}
	for part := range strings.SplitSeq(trimmed, "/") {
		if part == "" || part == "." || part == ".." {
			return errors.New("image: IMAGE_CACHE_PATH must not contain empty, '.', or '..' segments")
		}
	}
	if err := ValidatePresets(c.Presets); err != nil {
		return fmt.Errorf("image: IMAGE_PRESETS: %w", err)
	}
	if c.MemCacheBytes < 0 {
		return errors.New("image: IMAGE_MEMORY_CACHE_BYTES must be zero or positive")
	}
	if c.MaxFrames <= 0 {
		return errors.New("image: IMAGE_MAX_FRAMES must be greater than 0")
	}
	for _, width := range c.AutoWidths {
		if width <= 0 || width > c.MaxDimension {
			return errors.New("image: IMAGE_AUTO_WIDTHS values must be between 1 and IMAGE_MAX_DIMENSION")
		}
	}
	return nil
}

// Manager is the Laravel Go package and service providing fluent image loading, signed URL
// generation, dynamic on-the-fly serving, and cache clearing.
type Manager struct {
	configure []func(cfg *Config)
	cfg       Config
	metrics   routeMetrics
	flights   singleflight.Group
	semOnce   sync.Once
	sem       chan struct{}
	memOnce   sync.Once
	mem       *lruCache
	meta      *metaCache
}

// Metrics is a snapshot of the signed dynamic route counters.
type Metrics struct {
	Requests    uint64
	CacheHits   uint64
	CacheMisses uint64
	Transforms  uint64
	Errors      uint64
	BytesServed uint64
}

type routeMetrics struct {
	requests    atomic.Uint64
	cacheHits   atomic.Uint64
	cacheMisses atomic.Uint64
	transforms  atomic.Uint64
	errors      atomic.Uint64
	bytesServed atomic.Uint64
}

// Metrics returns a snapshot of the route counters.
func (m *Manager) Metrics() Metrics {
	return Metrics{
		Requests:    m.metrics.requests.Load(),
		CacheHits:   m.metrics.cacheHits.Load(),
		CacheMisses: m.metrics.cacheMisses.Load(),
		Transforms:  m.metrics.transforms.Load(),
		Errors:      m.metrics.errors.Load(),
		BytesServed: m.metrics.bytesServed.Load(),
	}
}

// ResetMetrics resets the route counters to zero.
func (m *Manager) ResetMetrics() {
	m.metrics.requests.Store(0)
	m.metrics.cacheHits.Store(0)
	m.metrics.cacheMisses.Store(0)
	m.metrics.transforms.Store(0)
	m.metrics.errors.Store(0)
	m.metrics.bytesServed.Store(0)
}

// New constructs a new Laravel Go image Package ready for laravel.Options{Packages: ...}.
func New(configure ...func(cfg *Config)) *Manager {
	m := &Manager{configure: configure}
	cfg := DefaultConfig()
	for _, fn := range configure {
		if fn != nil {
			fn(&cfg)
		}
	}
	if cfg.Driver == nil {
		cfg.Driver = PureGoDriver{}
	}
	m.cfg = cfg
	return m
}

// From retrieves the installed *Manager from a Laravel Go context.
func From(ctx context.Context) *Manager {
	return laravel.ServicesOf[*Manager](ctx)
}

// Config returns the active configuration.
func (m *Manager) Config() Config { return m.cfg }

// Register implements laravel.Package, loading IMAGE_* environment settings, registering the
// Manager service, mounting the signed dynamic route on Bare routes, and adding image:clear.
func (m *Manager) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := DefaultConfig()
	cfg.MaxPixels = uint64(env.Int("IMAGE_MAX_PIXELS", int(cfg.MaxPixels)))
	cfg.MaxDimension = env.Int("IMAGE_MAX_DIMENSION", cfg.MaxDimension)
	cfg.Quality = env.Int("IMAGE_QUALITY", cfg.Quality)
	if fmStr := env.String("IMAGE_FORMAT", ""); fmStr != "" {
		f, err := ParseFormat(fmStr)
		if err != nil {
			return fmt.Errorf("image: IMAGE_FORMAT: %w", err)
		}
		cfg.Format = f
	}
	cfg.SignKey = env.String("IMAGE_SIGN_KEY", "")
	cfg.SourceDisk = env.String("IMAGE_SOURCE_DISK", "")
	cfg.CacheDisk = env.String("IMAGE_CACHE_DISK", "")
	cfg.CachePath = env.String("IMAGE_CACHE_PATH", cfg.CachePath)
	cfg.MaxAge = env.Int("IMAGE_MAX_AGE", cfg.MaxAge)
	cfg.Private = env.Bool("IMAGE_PRIVATE", cfg.Private)
	cfg.Route = env.String("IMAGE_ROUTE", cfg.Route)
	cfg.PresetsOnly = env.Bool("IMAGE_PRESETS_ONLY", cfg.PresetsOnly)
	if rawPresets := env.String("IMAGE_PRESETS", ""); rawPresets != "" {
		presets, parseErr := ParsePresets(rawPresets)
		if parseErr != nil {
			return parseErr
		}
		cfg.Presets = presets
	}
	cfg.MemCacheBytes = int64(env.Int("IMAGE_MEMORY_CACHE_BYTES", 0))
	cfg.StripICC = env.Bool("IMAGE_STRIP_ICC", cfg.StripICC)
	cfg.MaxFrames = env.Int("IMAGE_MAX_FRAMES", cfg.MaxFrames)
	cfg.CacheTags = env.Bool("IMAGE_CACHE_TAGS", cfg.CacheTags)
	if rawHosts := strings.TrimSpace(env.String("IMAGE_REMOTE_HOSTS", "")); rawHosts != "" {
		for part := range strings.SplitSeq(rawHosts, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				cfg.RemoteHosts = append(cfg.RemoteHosts, part)
			}
		}
	}
	if rawWidths := strings.TrimSpace(env.String("IMAGE_AUTO_WIDTHS", "")); rawWidths != "" {
		for part := range strings.SplitSeq(rawWidths, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			width, parseErr := strconv.Atoi(part)
			if parseErr != nil {
				return errors.New("image: IMAGE_AUTO_WIDTHS values must be positive integers")
			}
			cfg.AutoWidths = append(cfg.AutoWidths, width)
		}
	}

	// Driver selection (IMAGE_DRIVER, default "pure"). The vips driver is only compiled in
	// behind the `vips` build tag; selecting it without it fails here at boot instead of
	// silently falling back to the pure driver.
	switch driverName := strings.ToLower(strings.TrimSpace(env.String("IMAGE_DRIVER", "pure"))); driverName {
	case "", "pure":
		cfg.Driver = PureGoDriver{}
	case "vips":
		driver, driverErr := NewVipsDriver()
		if driverErr != nil {
			return driverErr
		}
		cfg.Driver = driver
	default:
		return fmt.Errorf("image: IMAGE_DRIVER must be \"pure\" or \"vips\", got %q", driverName)
	}

	for _, fn := range m.configure {
		if fn != nil {
			fn(&cfg)
		}
	}
	if cfg.Driver == nil {
		cfg.Driver = PureGoDriver{}
	}
	if cfg.SignKey == "" && app.Config() != nil {
		cfg.SignKey = app.Config().App.Key
		// Previous APP_KEY values verify older links after a key rotation; they never sign.
		cfg.PreviousSignKeys = append([]string(nil), app.Config().App.PreviousKeys...)
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.Route != "" && cfg.SignKey == "" {
		return errors.New("image: set IMAGE_SIGN_KEY or APP_KEY to sign image URLs")
	}

	m.cfg = cfg
	app.Services(m)

	if cfg.Route != "" {
		prefix := strings.TrimRight(cfg.Route, "/")
		app.Bare(func(route *routing.Router, _ *config.Config) {
			route.Get(prefix+"/{path...}", m.Show)
		})
	}

	app.Commands(&clearCommand{manager: m}, &warmCommand{manager: m})

	return nil
}

type clearCommand struct {
	manager *Manager
}

func (*clearCommand) Name() string        { return "image:clear" }
func (*clearCommand) Description() string { return "Delete cached dynamic image derivatives" }
func (*clearCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "path", Description: "Optional source image path or folder prefix"}}
}

func (cmd *clearCommand) Run(ctx context.Context, c *console.Console) error {
	var target string
	if len(c.Args) > 0 {
		target = c.Args[0]
	}
	if err := cmd.manager.ClearCache(ctx, target); err != nil {
		return err
	}
	if target != "" {
		c.Successf("Cleared cached images for %q.", target)
	} else {
		c.Success("Cleared all cached images.")
	}
	return nil
}

type warmCommand struct {
	manager *Manager
}

func (*warmCommand) Name() string { return "image:warm" }
func (*warmCommand) Description() string {
	return "Pre-generate and cache a transformed image derivative"
}

func (*warmCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{
		{Name: "path", Description: "Source image path (for example photos/hero.jpg)"},
		{Name: "query", Description: "Optional transform query (for example p=thumb or w=800&fit=cover)"},
	}
}

func (cmd *warmCommand) Run(ctx context.Context, c *console.Console) error {
	if len(c.Args) == 0 || c.Args[0] == "" {
		return newInvalidParamError("image:warm requires a source image path")
	}
	query := ""
	if len(c.Args) > 1 {
		query = c.Args[1]
	}
	if err := cmd.manager.Warm(ctx, c.Args[0], query); err != nil {
		return err
	}
	c.Successf("Warmed image derivative for %q.", c.Args[0])
	return nil
}

// Warm generates and stores a derivative for sourcePath with query, reusing the full dynamic
// route pipeline (signature parsing, validation, transform, encoding and cache write).
func (m *Manager) Warm(ctx context.Context, sourcePath, query string) error {
	norm, err := NormalizePath(sourcePath)
	if err != nil {
		return err
	}
	transform, _, err := ParseTransformWithPresets(query, m.cfg.Presets, m.cfg.PresetsOnly)
	if err != nil {
		return err
	}
	if valErr := transform.Validate(&m.cfg); valErr != nil {
		return valErr
	}
	signed, err := m.URL(norm, transform)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, signed, http.NoBody)
	if err != nil {
		return err
	}
	req.SetPathValue("path", norm)
	resp := m.show(web.NewRequest(req)) //nolint:contextcheck // request carries the caller context
	if resp != nil && resp.Status >= 400 {
		return fmt.Errorf("image:warm: derivative request failed with status %d", resp.Status)
	}
	return nil
}

// URL builds a signed dynamic image URL using the Manager's configured route and signing key.
func (m *Manager) URL(sourcePath string, t Transform) (string, error) {
	if m.cfg.SignKey == "" {
		return "", errors.New("image: signing key is empty; set IMAGE_SIGN_KEY or APP_KEY")
	}
	return SignedURL(m.cfg.Route, m.cfg.SignKey, sourcePath, t)
}

// URL builds a signed dynamic image URL using the Manager installed in ctx.
func URL(ctx context.Context, sourcePath string, t Transform) (string, error) {
	return From(ctx).URL(sourcePath, t)
}

// URLUntil builds a signed dynamic image URL bound to a unix expiry (exp).
func (m *Manager) URLUntil(sourcePath string, t Transform, expiresAt int64) (string, error) {
	if m.cfg.SignKey == "" {
		return "", errors.New("image: signing key is empty; set IMAGE_SIGN_KEY or APP_KEY")
	}
	return SignedURLUntil(m.cfg.Route, m.cfg.SignKey, sourcePath, t, expiresAt)
}

// PresetURL builds a signed `p=<preset>` URL using the Manager's configured presets. Overrides
// replace the preset's matching parameters and are covered by the signature.
func (m *Manager) PresetURL(sourcePath, preset string, overrides Transform) (string, error) {
	if m.cfg.SignKey == "" {
		return "", errors.New("image: signing key is empty; set IMAGE_SIGN_KEY or APP_KEY")
	}
	return SignedPresetURL(m.cfg.Route, m.cfg.SignKey, sourcePath, preset, m.cfg.Presets, overrides)
}

// Srcset builds a width-descriptor srcset string (`"...?w=320&s=... 320w, ..."`) for the given
// widths, defaulting to 320, 640, 960, and 1280 when widths is empty.
func (m *Manager) Srcset(sourcePath string, t Transform, widths []int) (string, error) {
	if len(widths) == 0 {
		widths = []int{320, 640, 960, 1280}
	}
	parts := make([]string, 0, len(widths))
	for _, width := range widths {
		if width <= 0 {
			return "", newInvalidParamError("srcset widths must be positive")
		}
		u, err := m.URL(sourcePath, t.Width(width))
		if err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%s %dw", u, width))
	}
	return strings.Join(parts, ", "), nil
}

// SrcsetDPR builds a DPR-descriptor srcset string (`"...?dpr=2&s=... 2x, ..."`) for the given
// device pixel ratios, defaulting to 1, 2, and 3 when dprs is empty.
func (m *Manager) SrcsetDPR(sourcePath string, t Transform, dprs []int) (string, error) {
	if len(dprs) == 0 {
		dprs = []int{1, 2, 3}
	}
	parts := make([]string, 0, len(dprs))
	for _, dpr := range dprs {
		if dpr < 1 || dpr > 4 {
			return "", newInvalidParamError("srcset dprs must be between 1 and 4")
		}
		u, err := m.URL(sourcePath, t.DPR(dpr))
		if err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%s %dx", u, dpr))
	}
	return strings.Join(parts, ", "), nil
}

// Decode decodes bytes using the Manager's pixel limit and configured Driver.
func (m *Manager) Decode(data []byte) (*Image, error) {
	return FromBytesWithDriver(data, m.cfg.MaxPixels, m.cfg.Driver)
}

// decodeForTransform decodes bytes for the dynamic route, passing the transform's target output
// box to a HintedDecoder so it can shrink on load. The hint is omitted when the pipeline needs
// full-resolution pixels.
func (m *Manager) decodeForTransform(data []byte, transform Transform) (*Image, error) {
	width, height, ok := transform.decodeHint()
	if !ok {
		width, height = 0, 0
	}
	return fromBytesWithHint(data, m.cfg.MaxPixels, m.cfg.Driver, width, height, transform.fit == FitCover)
}

// Upload decodes an uploaded file using the Manager's pixel limit and configured Driver.
func (m *Manager) Upload(upload *web.Upload) (img *Image, err error) {
	if upload == nil {
		return nil, errors.New("image: upload is nil")
	}
	f, openErr := upload.Open()
	if openErr != nil {
		return nil, fmt.Errorf("image: opening upload %s: %w", upload.Name, openErr)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("image: closing upload %s: %w", upload.Name, closeErr)
		}
	}()
	data, readErr := readAllWithLimit(f, maxSourceBytes)
	if readErr != nil {
		return nil, readErr
	}
	return m.Decode(data)
}

// Load reads and decodes an image from a storage disk using the Manager's limits and Driver.
func (m *Manager) Load(ctx context.Context, disk *storage.Disk, sourcePath string) (*Image, error) {
	if disk == nil {
		disk = m.resolveDisk(ctx, m.cfg.SourceDisk)
	}
	data, err := disk.GetWithLimit(ctx, sourcePath, maxSourceBytes)
	if err != nil {
		return nil, mapStorageErr(err)
	}
	return m.Decode(data)
}

// ClearCache removes all cached derivatives (or those under sourcePath) on the cache disk.
func (m *Manager) ClearCache(ctx context.Context, sourcePath string) error {
	root := strings.Trim(m.cfg.CachePath, "/")
	dir := root
	if sourcePath != "" {
		norm, err := NormalizePath(sourcePath)
		if err != nil {
			return err
		}
		dir = root + "/" + norm
	}
	disk := m.resolveDisk(ctx, m.cfg.CacheDisk)
	if err := disk.DeleteDirectory(ctx, dir); err != nil {
		return err
	}
	// Drop warm in-memory derivatives too, so a cleared cache is really regenerated.
	if mem, meta := m.memCache(); mem != nil {
		mem.clear()
		meta.clear()
	}
	return nil
}

// verifySignature checks sig against the current signing key and any previous APP_PREVIOUS_KEYS.
// New URLs are only ever signed with the current key (see [Manager.URL]).
func (m *Manager) verifySignature(sourcePath string, t Transform, sig string) bool {
	if Verify(m.cfg.SignKey, sourcePath, t, sig) {
		return true
	}
	for _, key := range m.cfg.PreviousSignKeys {
		if key != "" && Verify(key, sourcePath, t, sig) {
			return true
		}
	}
	return false
}

// Show is the Laravel Go handler serving signed dynamic transforms at GET /img/{path...}.
// Show serves signed dynamic image transforms at GET /img/{path...}.
func (m *Manager) Show(r *web.Request) *web.Response {
	m.metrics.requests.Add(1)
	resp := m.show(r)
	if resp != nil && resp.Status >= 400 {
		m.metrics.errors.Add(1)
	}
	return resp
}

func (m *Manager) show(r *web.Request) *web.Response {
	rawPath := r.PathValue("path")
	sourcePath, err := NormalizePath(rawPath)
	if err != nil {
		return web.Fail(err)
	}

	transform, sig, err := ParseTransformWithPresets(r.URL.RawQuery, m.cfg.Presets, m.cfg.PresetsOnly)
	if err != nil {
		return web.Fail(err)
	}
	if sig == "" || !m.verifySignature(sourcePath, transform, sig) {
		return web.Fail(ErrInvalidSignature)
	}
	if valErr := transform.Validate(&m.cfg); valErr != nil {
		return web.Fail(valErr)
	}
	if addonName, _, addonSelected := transform.AddonSpec(); addonSelected && !hasAddon(addonName) {
		return web.Fail(newInvalidParamError(fmt.Sprintf("unknown addon %q", addonName)))
	}
	autoWidthRequested := transform.IsAutoWidth()
	if autoWidthRequested {
		transform = transform.WithResolvedWidth(resolveAutoWidth(r, &m.cfg))
	}
	varyHints := autoWidthRequested

	remoteURL, hasRemote := transform.RemoteURL()
	if hasRemote && len(m.cfg.RemoteHosts) == 0 {
		return web.Fail(newInvalidParamError("remote sources are disabled; configure IMAGE_REMOTE_HOSTS"))
	}

	maxAge := m.cfg.MaxAge
	if exp, ok := transform.Expiry(); ok {
		now := time.Now().Unix()
		if now >= exp {
			return web.Fail(ErrExpired)
		}
		if remaining := exp - now; remaining < int64(maxAge) {
			maxAge = int(remaining)
		}
	}

	accept := r.Header.Get("Accept")
	varyAccept := transform.OutputFormat() == FormatAuto
	outFormat := transform.ResolveFormat(sourcePath, accept, m.cfg.Format)
	outQuality := transform.OutputQuality()
	if outQuality == 0 {
		outQuality = m.cfg.Quality
	}
	autoQuality := transform.AutoQualityMode()
	qualityKey := strconv.Itoa(outQuality)
	if autoQuality != "" {
		qualityKey = string(autoQuality)
	}
	cacheTags := ""
	if m.cfg.CacheTags {
		cacheTags = cacheTagValue(sourcePath)
	}

	sourceDisk := m.resolveDisk(r, m.cfg.SourceDisk)
	mem, meta := m.memCache()
	var size, modUnix int64
	if !hasRemote {
		haveMeta := false
		if meta != nil {
			if cachedSize, cachedMod, ok := meta.get(sourcePath); ok {
				size, modUnix, haveMeta = cachedSize, cachedMod, true
			}
		}
		if !haveMeta {
			info, statErr := sourceDisk.Stat(r, sourcePath)
			if statErr != nil {
				return web.Fail(mapStorageErr(statErr))
			}
			size = info.Size
			if !info.LastModified.IsZero() {
				modUnix = info.LastModified.Unix()
			}
			if meta != nil {
				meta.put(sourcePath, size, modUnix)
			}
		}
		if size > maxSourceBytes {
			return web.Fail(ErrTooLarge)
		}
	}

	overlay, hasOverlay := transform.OverlayPlacement()
	var overlayVersion uint64
	if hasOverlay {
		info, statErr := sourceDisk.Stat(r, overlay.Path)
		if statErr != nil {
			return web.Fail(mapStorageErr(statErr))
		}
		if info.Size > maxSourceBytes {
			return web.Fail(ErrTooLarge)
		}
		var overlayMod int64
		if !info.LastModified.IsZero() {
			overlayMod = info.LastModified.Unix()
		}
		overlayVersion = uint64(info.Size)*1_000_003 ^ uint64(overlayMod)
	}

	stripICC := transform.EffectiveStripICC(m.cfg.StripICC)
	keyHash := cacheHash(sourcePath, size, modUnix, overlayVersion, &transform, outFormat, qualityKey, stripICC)
	cacheDisk := m.resolveDisk(r, m.cfg.CacheDisk)
	cacheRoot := strings.Trim(m.cfg.CachePath, "/")
	aliasPath := fmt.Sprintf("%s/%s/%s.alias", cacheRoot, sourcePath, keyHash)

	// Resolve a derivative alias (animated and ICC fallbacks) BEFORE the conditional and cache
	// checks so warm requests get a 304 or the cached derivative without fetching the source.
	served := derivativeAlias{format: outFormat, hash: keyHash}
	if alias, ok := loadAlias(r, mem, cacheDisk, aliasPath); ok {
		served = alias
	}
	etag := `W/"` + served.hash + `"`
	if ifNoneMatchHit(r.Header.Get("If-None-Match"), etag) {
		return m.notModifiedResponse(etag, varyAccept, varyHints, maxAge, cacheTags)
	}
	if data, ok := cachedDerivative(r, mem, cacheDisk, derivativeFile(cacheRoot, sourcePath, served)); ok {
		m.metrics.cacheHits.Add(1)
		return m.buildResponse(data, served.format, etag, varyAccept, varyHints, maxAge, cacheTags)
	}

	// Singleflight deduplication per negotiated key. The shared work must not inherit the
	// leader's request context: if the first client disconnects, every waiter would otherwise
	// fail. WithoutCancel keeps it alive (bounded by our own timeout) so waiters still get a
	// result.
	workCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	m.metrics.cacheMisses.Add(1)
	val, flightErr, _ := m.flights.Do(keyHash, func() (any, error) {
		// A concurrent winner may have written the alias and derivative while we waited.
		served := derivativeAlias{format: outFormat, hash: keyHash}
		if alias, ok := loadAlias(workCtx, mem, cacheDisk, aliasPath); ok {
			served = alias
		}
		if data, ok := cachedDerivative(workCtx, mem, cacheDisk, derivativeFile(cacheRoot, sourcePath, served)); ok {
			m.metrics.cacheHits.Add(1)
			return derivativeResult{data: data, format: served.format, hash: served.hash}, nil
		}

		// Fetch the source first: I/O should not hold a CPU slot.
		var raw []byte
		if hasRemote {
			remoteCfg := RemoteConfig{
				AllowedHosts: m.cfg.RemoteHosts,
				MaxBytes:     maxSourceBytes,
				Timeout:      DefaultRemoteTimeout,
				MaxRedirects: DefaultRemoteMaxRedirects,
				MaxPixels:    m.cfg.MaxPixels,
			}.withDefaults()
			var remoteErr error
			raw, remoteErr = fetchRemoteWithDeps(workCtx, remoteURL, remoteCfg, defaultRemoteDeps(remoteCfg.Timeout))
			if remoteErr != nil {
				return nil, remoteErr
			}
		} else {
			var getErr error
			raw, getErr = sourceDisk.GetWithLimit(workCtx, sourcePath, maxSourceBytes)
			if getErr != nil {
				return nil, mapStorageErr(getErr)
			}
		}

		// Detect animation from the container header and pick the effective format/path.
		anim := detectAnimation(raw)
		serveFormat := outFormat
		passthrough := false
		animatedJob := false
		if anim.animated {
			if transform.IsIdentity() {
				// Metadata is filtered below; the animated container (and its frames) is kept.
				serveFormat = anim.format
				passthrough = true
			} else if !transform.IsFirstFrame() {
				explicit, hasExplicit := transform.ExplicitFormat()
				switch anim.format {
				case GIF:
					if hasExplicit {
						if explicit != GIF && explicit != WebP {
							return nil, newUnsupportedFormatError(fmt.Sprintf(
								"animated gif cannot be encoded as %s; add anim=first to flatten it", explicit))
						}
						serveFormat = explicit
					} else {
						serveFormat = GIF
					}
				case WebP:
					if hasExplicit {
						if explicit != GIF && explicit != WebP {
							return nil, newUnsupportedFormatError(fmt.Sprintf(
								"animated webp cannot be encoded as %s; add anim=first to flatten it", explicit))
						}
						serveFormat = explicit
					} else {
						// Go can encode animated WebP, so keep the source container (and its
						// alpha) for default/negotiated requests; use GIF only when explicit.
						serveFormat = WebP
					}
				default:
					return nil, newUnsupportedFormatError(fmt.Sprintf(
						"animated %s is not supported; add anim=first to flatten it", anim.format))
				}
				animatedJob = true
			}
		}

		if animatedJob && hasOverlay {
			return nil, newUnsupportedFormatError("overlay is not supported on animated images; add anim=first to flatten it")
		}
		if animatedJob {
			if _, _, ok := transform.AddonSpec(); ok {
				return nil, newUnsupportedFormatError("addons are not supported on animated images; add anim=first to flatten it")
			}
		}

		// Reject over-budget animated sources before allocating per-frame buffers. Pass-through is
		// exempt because it never decodes.
		if animatedJob {
			if anim.frames > m.cfg.MaxFrames {
				return nil, newTooManyFramesError(anim.frames, m.cfg.MaxFrames)
			}
			if anim.width > 0 && anim.height > 0 {
				total := uint64(anim.width) * uint64(anim.height) * uint64(anim.frames)
				if total > m.cfg.MaxPixels {
					return nil, newTooLargeError(anim.width, anim.height, m.cfg.MaxPixels)
				}
			}
		}

		// ICC fallback: a negotiated/defaulted AVIF cannot carry a non-sRGB colour profile, so
		// serve WebP (the next accepted format) instead. Explicit fm=avif is honoured as before.
		negotiatedAuto := transform.OutputFormat() == "" || transform.OutputFormat() == FormatAuto
		if !animatedJob && !passthrough && serveFormat == AVIF && !stripICC && negotiatedAuto &&
			readSourceICC(raw) == SourceICCNonSRGB {
			fallback := m.cfg.Format
			if fallback == "" {
				if inferred, ok := FormatFromPath(sourcePath); ok {
					fallback = inferred
				} else {
					fallback = JPEG
				}
			}
			serveFormat = applyICCFallback(AVIF, accept, fallback, SourceICCNonSRGB, true)
		}

		// A negotiated/defaulted format can resolve to a different effective format (animation or
		// ICC fallback). Recompute the cache key/file so bytes are stored and labelled under the
		// real format, and record an alias on the negotiated key for warm requests.
		serveHash := keyHash
		if serveFormat != outFormat {
			serveHash = cacheHash(sourcePath, size, modUnix, overlayVersion, &transform, serveFormat, qualityKey, stripICC)
		}
		targetFile := derivativeFile(cacheRoot, sourcePath, derivativeAlias{format: serveFormat, hash: serveHash})
		if serveHash != keyHash {
			if data, ok := cachedDerivative(workCtx, mem, cacheDisk, targetFile); ok {
				storeAlias(workCtx, mem, cacheDisk, aliasPath, derivativeAlias{format: serveFormat, hash: serveHash})
				return derivativeResult{data: data, format: serveFormat, hash: serveHash}, nil
			}
		}

		if passthrough {
			data := raw
			switch anim.format {
			case WebP:
				sanitized, ok := sanitizeAnimatedWebP(raw, stripICC)
				if !ok {
					return nil, newDecodeError("malformed animated WebP container; refusing to pass through unsanitised metadata")
				}
				data = sanitized
			case GIF:
				sanitized, ok := sanitizeGIF(raw)
				if !ok {
					return nil, newDecodeError("malformed GIF container; refusing to pass through unsanitised metadata")
				}
				data = sanitized
			case JPEG, PNG, AVIF, BMP, TIFF:
				// Static formats never reach the pass-through branch.
			}
			if serveHash != keyHash {
				storeAlias(workCtx, mem, cacheDisk, aliasPath, derivativeAlias{format: serveFormat, hash: serveHash})
			}
			if mem != nil {
				mem.put(targetFile, data)
			}
			// Best-effort cache write; serving the image must still succeed if caching fails.
			if putErr := cacheDisk.Put(workCtx, targetFile, data); putErr != nil {
				return derivativeResult{data: data, format: serveFormat, hash: serveHash}, nil
			}
			return derivativeResult{data: data, format: serveFormat, hash: serveHash}, nil
		}

		// Bound CPU concurrency to GOMAXPROCS only around decode/transform/encode.
		sem := m.semaphore()
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-workCtx.Done():
			return nil, workCtx.Err()
		}

		progressive := transform.IsProgressive()
		if progressive && (animatedJob || (serveFormat != JPEG && serveFormat != PNG)) {
			return nil, newUnsupportedFormatError("progressive applies to static JPEG/PNG output only")
		}
		var encoded []byte
		var encErr error
		if animatedJob {
			if anim.format == GIF && serveFormat == GIF {
				encoded, encErr = transformAnimatedGIF(raw, transform, m.cfg.MaxPixels, m.cfg.MaxFrames)
			} else {
				encoded, encErr = transformAnimatedFrames(raw, anim.format, serveFormat, transform, m.cfg.MaxPixels, m.cfg.MaxFrames, outQuality)
			}
		} else {
			img, decErr := m.decodeForTransform(raw, transform)
			if decErr != nil {
				return nil, decErr
			}
			processed, applyErr := transform.ApplyWithLimit(img, m.cfg.MaxPixels)
			if applyErr != nil {
				return nil, applyErr
			}
			if hasOverlay {
				overlayRaw, overlayErr := sourceDisk.GetWithLimit(workCtx, overlay.Path, maxSourceBytes)
				if overlayErr != nil {
					return nil, mapStorageErr(overlayErr)
				}
				overlayImg, overlayDecErr := FromBytesWithDriver(overlayRaw, m.cfg.MaxPixels, m.cfg.Driver)
				if overlayDecErr != nil {
					return nil, overlayDecErr
				}
				processed.Place(overlayImg, overlay.Position, overlay.X, overlay.Y, overlay.Opacity)
			}
			if addonName, addonOpts, ok := transform.AddonSpec(); ok {
				addon, found := lookupAddon(addonName)
				if !found {
					return nil, newInvalidParamError(fmt.Sprintf("unknown addon %q", addonName))
				}
				var addonErr error
				processed, addonErr = addon.Apply(workCtx, processed, addonOpts)
				if addonErr != nil {
					return nil, addonErr
				}
				if processed == nil {
					return nil, errors.New("image: addon returned a nil image")
				}
			}
			if stripICC {
				processed.StripICC()
			}
			switch {
			case autoQuality != "":
				encoded, encErr = processed.EncodeAutoWithOptions(serveFormat, autoQuality, progressive)
			case serveFormat == PNG && transform.OutputQuality() == 0:
				// PNG is palette-quantized only when the URL asks for it (q=1..99 or q=auto*);
				// the configured default quality never makes PNG output lossy.
				encoded, encErr = processed.EncodeWithOptions(serveFormat, 100, progressive)
			default:
				encoded, encErr = processed.EncodeWithOptions(serveFormat, outQuality, progressive)
			}
		}
		if encErr != nil {
			return nil, encErr
		}
		m.metrics.transforms.Add(1)
		if metaMode := transform.MetadataMode(); metaMode != "" {
			encoded, encErr = spliceMetadata(raw, encoded, serveFormat, metaMode)
			if encErr != nil {
				return nil, encErr
			}
		}
		if serveHash != keyHash {
			storeAlias(workCtx, mem, cacheDisk, aliasPath, derivativeAlias{format: serveFormat, hash: serveHash})
		}
		if mem != nil {
			mem.put(targetFile, encoded)
		}
		// Best-effort cache write; serving the transformed image must still succeed if caching fails.
		if putErr := cacheDisk.Put(workCtx, targetFile, encoded); putErr != nil {
			return derivativeResult{data: encoded, format: serveFormat, hash: serveHash}, nil
		}
		return derivativeResult{data: encoded, format: serveFormat, hash: serveHash}, nil
	})
	if flightErr != nil {
		return web.Fail(flightErr)
	}

	result, ok := val.(derivativeResult)
	if !ok {
		return web.Fail(ErrEncode)
	}
	return m.buildResponse(result.data, result.format, `W/"`+result.hash+`"`, varyAccept, varyHints, maxAge, cacheTags)
}

// derivativeResult is the encoded derivative plus the effective format and cache key it was
// stored under (which can differ from the requested format for animation fallbacks).
type derivativeResult struct {
	data   []byte
	format Format
	hash   string
}

// derivativeAlias maps a negotiated key to the format and hash actually served (animated and ICC
// fallbacks), persisted as a tiny `<key_hash>.alias` file beside the derivative.
type derivativeAlias struct {
	format Format
	hash   string
}

func derivativeFile(cacheRoot, sourcePath string, alias derivativeAlias) string {
	return fmt.Sprintf("%s/%s/%s.%s", cacheRoot, sourcePath, alias.hash, alias.format.Extension())
}

func encodeAlias(alias derivativeAlias) []byte {
	return []byte(string(alias.format) + " " + alias.hash + "\n")
}

func parseAlias(data []byte) (derivativeAlias, bool) {
	text := strings.TrimSpace(string(data))
	formatName, hash, ok := strings.Cut(text, " ")
	if !ok || hash == "" || len(hash) > 128 {
		return derivativeAlias{}, false
	}
	format, err := ParseFormat(formatName)
	if err != nil {
		return derivativeAlias{}, false
	}
	for _, r := range hash {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return derivativeAlias{}, false
		}
	}
	return derivativeAlias{format: format, hash: hash}, true
}

// loadAlias reads an alias from memory, then the derivative cache disk.
func loadAlias(ctx context.Context, mem *lruCache, cacheDisk *storage.Disk, file string) (derivativeAlias, bool) {
	if mem != nil {
		if data, ok := mem.get(file); ok {
			if alias, parsed := parseAlias(data); parsed {
				return alias, true
			}
		}
	}
	if data, err := cacheDisk.GetWithLimit(ctx, file, 4096); err == nil {
		if alias, parsed := parseAlias(data); parsed {
			if mem != nil {
				mem.put(file, data)
			}
			return alias, true
		}
	}
	return derivativeAlias{}, false
}

// storeAlias persists an alias beside the derivative, best-effort on disk but always in memory.
func storeAlias(ctx context.Context, mem *lruCache, cacheDisk *storage.Disk, file string, alias derivativeAlias) {
	data := encodeAlias(alias)
	if mem != nil {
		mem.put(file, data)
	}
	// Best-effort: the in-memory alias still resolves warm requests if the write fails.
	if putErr := cacheDisk.Put(ctx, file, data); putErr != nil {
		return
	}
}

// cachedDerivative returns a cached derivative from memory or disk, if present.
func cachedDerivative(ctx context.Context, mem *lruCache, cacheDisk *storage.Disk, file string) ([]byte, bool) {
	if mem != nil {
		if data, ok := mem.get(file); ok {
			return data, true
		}
	}
	if data, err := cacheDisk.GetWithLimit(ctx, file, maxSourceBytes); err == nil {
		if mem != nil {
			mem.put(file, data)
		}
		return data, true
	}
	return nil, false
}

func (m *Manager) notModifiedResponse(etag string, varyAccept, varyHints bool, maxAge int, cacheTags string) *web.Response {
	resp := web.NoContent().
		WithStatus(http.StatusNotModified).
		WithHeader("ETag", etag).
		WithHeader("Cache-Control", cacheControlHeader(maxAge, m.cfg.Private))
	if vary := varyHeader(varyAccept, varyHints); vary != "" {
		resp = resp.WithHeader("Vary", vary)
	}
	if cacheTags != "" {
		resp = resp.WithHeader("Cache-Tag", cacheTags).WithHeader("Surrogate-Key", cacheTags)
	}
	return resp
}

func (m *Manager) buildResponse(data []byte, format Format, etag string, varyAccept, varyHints bool, maxAge int, cacheTags string) *web.Response {
	h := make(http.Header)
	h.Set("Content-Type", format.MimeType())
	h.Set("ETag", etag)
	h.Set("Cache-Control", cacheControlHeader(maxAge, m.cfg.Private))
	h.Set("X-Content-Type-Options", "nosniff")
	if vary := varyHeader(varyAccept, varyHints); vary != "" {
		h.Set("Vary", vary)
	}
	if cacheTags != "" {
		h.Set("Cache-Tag", cacheTags)
		h.Set("Surrogate-Key", cacheTags)
	}
	return &web.Response{
		Status: http.StatusOK,
		Header: h,
		Body:   data,
	}
}

func (m *Manager) resolveDisk(ctx context.Context, name string) *storage.Disk {
	d := storage.From(ctx)
	if name != "" {
		return d.Disk(name)
	}
	return d
}

func (m *Manager) semaphore() chan struct{} {
	m.semOnce.Do(func() {
		m.sem = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))
	})
	return m.sem
}

// memCache lazily constructs the optional derivative LRU and metadata cache when
// IMAGE_MEMORY_CACHE_BYTES is set. Both are nil when the feature is disabled.
func (m *Manager) memCache() (*lruCache, *metaCache) {
	m.memOnce.Do(func() {
		if m.cfg.MemCacheBytes > 0 {
			m.mem = newLRU(m.cfg.MemCacheBytes)
			m.meta = newMetaCache(2 * time.Second)
		}
	})
	return m.mem, m.meta
}

// cacheTagValue builds the deterministic CDN purge tag for a source path: img,img:<sha256-prefix>.
func cacheTagValue(sourcePath string) string {
	digest := sha256.Sum256([]byte(sourcePath))
	return "img,img:" + hex.EncodeToString(digest[:8])
}

func cacheHash(sourcePath string, size, modUnix int64, overlayVersion uint64, t *Transform, format Format, qualityKey string, stripICC bool) string {
	h := sha256.New()
	_, _ = h.Write([]byte(sourcePath))
	_, _ = h.Write([]byte{0})
	var buf [24]byte
	binary.LittleEndian.PutUint64(buf[0:8], uint64(size))
	binary.LittleEndian.PutUint64(buf[8:16], uint64(modUnix))
	binary.LittleEndian.PutUint64(buf[16:24], overlayVersion)
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(t.CacheQuery()))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(format))
	_, _ = h.Write([]byte(qualityKey))
	if stripICC {
		_, _ = h.Write([]byte{1})
	} else {
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

const autoWidthVaryHeaders = "Sec-CH-Width, Width, Sec-CH-Viewport-Width, Viewport-Width"

func varyHeader(varyAccept, varyHints bool) string {
	switch {
	case varyAccept && varyHints:
		return "Accept, " + autoWidthVaryHeaders
	case varyAccept:
		return "Accept"
	case varyHints:
		return autoWidthVaryHeaders
	default:
		return ""
	}
}

func resolveAutoWidth(r *web.Request, cfg *Config) int {
	breakpoints := append([]int(nil), cfg.AutoWidths...)
	if len(breakpoints) == 0 {
		for _, width := range []int{320, 640, 960, 1280} {
			if width <= cfg.MaxDimension {
				breakpoints = append(breakpoints, width)
			}
		}
	}
	if len(breakpoints) == 0 {
		breakpoints = []int{cfg.MaxDimension}
	}
	slices.Sort(breakpoints)
	breakpoints = slices.Compact(breakpoints)
	hint := 0
	for _, name := range []string{"Sec-CH-Width", "Width", "Sec-CH-Viewport-Width", "Viewport-Width"} {
		text := strings.TrimSpace(r.Header.Get(name))
		if text == "" {
			continue
		}
		if value, err := strconv.Atoi(text); err == nil && value > 0 {
			hint = value
			break
		}
	}
	selected := breakpoints[len(breakpoints)-1]
	if hint > 0 {
		for _, candidate := range breakpoints {
			if candidate >= hint {
				selected = candidate
				break
			}
		}
	}
	return min(selected, cfg.MaxDimension)
}

func cacheControlHeader(maxAge int, private bool) string {
	if private {
		return fmt.Sprintf("private, max-age=%d", maxAge)
	}
	return fmt.Sprintf("public, max-age=%d, immutable", maxAge)
}

func ifNoneMatchHit(header, etag string) bool {
	if header == "" {
		return false
	}
	norm := strings.TrimPrefix(etag, "W/")
	for candidate := range strings.SplitSeq(header, ",") {
		c := strings.TrimSpace(candidate)
		if c == "*" || c == etag || strings.TrimPrefix(c, "W/") == norm {
			return true
		}
	}
	return false
}

func mapStorageErr(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
		return ErrNotFound
	}
	if errors.Is(err, storage.ErrTooLarge) {
		return ErrTooLarge
	}
	return err
}

func readAllWithLimit(r io.Reader, limit int64) ([]byte, error) {
	limited := io.LimitReader(r, limit+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}
