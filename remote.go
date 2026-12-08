package image

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultRemoteMaxBytes is the default cap for a remote source body (32 MiB).
	DefaultRemoteMaxBytes int64 = 32 << 20
	// DefaultRemoteTimeout bounds a whole remote fetch, including redirects.
	DefaultRemoteTimeout = 10 * time.Second
	// DefaultRemoteMaxRedirects is the maximum number of redirect hops followed.
	DefaultRemoteMaxRedirects = 3
	// remoteSniffBytes is the header prefix read before streaming the rest of a remote image.
	remoteSniffBytes int64 = 16
)

// RemoteConfig configures FromURL remote source fetching and its SSRF protections.
//
// Requests are HTTPS-only by default. Even with no allowlist the resolved addresses are checked
// on every hop, so loopback, private, link-local, multicast, unspecified, and cloud-metadata
// ranges are rejected. Provide AllowedHosts to restrict fetching to known image hosts; entries
// may be exact (`images.example.com`) or a subdomain wildcard (`*.example.com`).
type RemoteConfig struct {
	// AllowedHosts restricts which hosts may be fetched. Empty allows any public host.
	AllowedHosts []string
	// MaxBytes caps the response body size in bytes (<= 0 uses the 32 MiB default).
	MaxBytes int64
	// Timeout bounds the entire fetch, including redirects (<= 0 uses the 10s default).
	Timeout time.Duration
	// MaxRedirects caps redirect hops (<= 0 uses the default of 3).
	MaxRedirects int
	// AllowHTTP permits plaintext http:// URLs (default false; HTTPS only).
	AllowHTTP bool
	// MaxPixels caps decoded dimensions (0 uses DefaultMaxPixels).
	MaxPixels uint64
}

// DefaultRemoteConfig returns the safe defaults used by FromURL.
func DefaultRemoteConfig() RemoteConfig {
	return RemoteConfig{
		MaxBytes:     DefaultRemoteMaxBytes,
		Timeout:      DefaultRemoteTimeout,
		MaxRedirects: DefaultRemoteMaxRedirects,
		MaxPixels:    DefaultMaxPixels,
	}
}

func (c RemoteConfig) withDefaults() RemoteConfig {
	if c.MaxBytes <= 0 {
		c.MaxBytes = DefaultRemoteMaxBytes
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultRemoteTimeout
	}
	if c.MaxRedirects <= 0 {
		c.MaxRedirects = DefaultRemoteMaxRedirects
	}
	if c.MaxPixels == 0 {
		c.MaxPixels = DefaultMaxPixels
	}
	return c
}

type (
	remoteLookupFunc func(ctx context.Context, host string) ([]netip.Addr, error)
	remoteDialFunc   func(ctx context.Context, network string, addr netip.Addr, port string) (net.Conn, error)
)

type remoteDeps struct {
	lookup remoteLookupFunc
	dial   remoteDialFunc
}

func defaultRemoteDeps(timeout time.Duration) remoteDeps {
	dialer := &net.Dialer{Timeout: timeout}
	return remoteDeps{
		lookup: defaultLookupAddrs,
		dial: func(ctx context.Context, network string, addr netip.Addr, port string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
		},
	}
}

func defaultLookupAddrs(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		parsed, ok := netip.AddrFromSlice(a.IP)
		if !ok {
			return nil, fmt.Errorf("invalid resolved address %q", a.IP.String())
		}
		if a.Zone != "" {
			parsed = parsed.WithZone(a.Zone)
		}
		out = append(out, parsed)
	}
	return out, nil
}

// FromURL downloads and decodes an image from a remote URL using the default SSRF policy.
func FromURL(rawURL string) (*Image, error) {
	return FromURLWithConfig(rawURL, DefaultRemoteConfig())
}

// FromURLWithConfig downloads and decodes an image from a remote URL with a custom SSRF policy.
func FromURLWithConfig(rawURL string, cfg RemoteConfig) (*Image, error) {
	return FromURLContext(context.Background(), rawURL, cfg)
}

// FromURLContext downloads and decodes an image from a remote URL, bounding the work by ctx.
//
// This is the fluent API (Laravel PHP `Image::fromUrl` parity); the signed HTTP route never
// fetches remote sources in v1.
func FromURLContext(ctx context.Context, rawURL string, cfg RemoteConfig) (*Image, error) {
	cfg = cfg.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	data, err := fetchRemoteWithDeps(ctx, rawURL, cfg, defaultRemoteDeps(cfg.Timeout))
	if err != nil {
		return nil, err
	}
	return FromBytesWithLimit(data, cfg.MaxPixels)
}

func fetchRemoteWithDeps(ctx context.Context, rawURL string, cfg RemoteConfig, deps remoteDeps) (_ []byte, err error) {
	if urlErr := validateRemoteURL(ctx, rawURL, cfg, deps.lookup); urlErr != nil {
		return nil, urlErr
	}

	transport := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   cfg.Timeout,
		ResponseHeaderTimeout: cfg.Timeout,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, splitErr := net.SplitHostPort(addr)
			if splitErr != nil {
				return nil, newInvalidParamError(fmt.Sprintf("remote address %q is invalid", addr))
			}
			addrs, resolveErr := resolvePublicAddrs(ctx, host, deps.lookup)
			if resolveErr != nil {
				return nil, resolveErr
			}
			var lastErr error
			for _, ip := range addrs {
				conn, dialErr := deps.dial(ctx, network, ip, port)
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, newInvalidParamError(fmt.Sprintf("could not connect to remote host: %v", lastErr))
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   cfg.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > cfg.MaxRedirects {
				return newInvalidParamError("remote source redirected too many times")
			}
			return validateRemoteURL(req.Context(), req.URL.String(), cfg, deps.lookup)
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, newInvalidParamError(fmt.Sprintf("invalid remote URL: %v", err))
	}
	req.Header.Set("Accept", "image/avif,image/webp,image/*,*/*;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return nil, newInvalidParamError(fmt.Sprintf("remote fetch failed: %v", err))
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, newInvalidParamError(fmt.Sprintf("remote source returned HTTP %d", resp.StatusCode))
	}
	if resp.ContentLength > cfg.MaxBytes {
		return nil, remoteTooLargeError(cfg.MaxBytes)
	}
	if ctErr := checkRemoteContentType(resp.Header.Get("Content-Type")); ctErr != nil {
		return nil, ctErr
	}

	return readRemoteImageBody(resp.Body, cfg.MaxBytes)
}

func readRemoteImageBody(body io.Reader, maxBytes int64) ([]byte, error) {
	sniffLimit := min(remoteSniffBytes, maxBytes+1)
	header, err := io.ReadAll(io.LimitReader(body, sniffLimit))
	if err != nil {
		return nil, newInvalidParamError(fmt.Sprintf("reading remote source: %v", err))
	}
	if int64(len(header)) > maxBytes {
		return nil, remoteTooLargeError(maxBytes)
	}
	if !looksLikeImage(header) {
		return nil, newInvalidParamError("remote source payload is not a supported image")
	}

	remaining := maxBytes - int64(len(header)) + 1
	rest, err := io.ReadAll(io.LimitReader(body, remaining))
	if err != nil {
		return nil, newInvalidParamError(fmt.Sprintf("reading remote source: %v", err))
	}
	if int64(len(header))+int64(len(rest)) > maxBytes {
		return nil, remoteTooLargeError(maxBytes)
	}

	data := make([]byte, 0, len(header)+len(rest))
	data = append(data, header...)
	data = append(data, rest...)
	return data, nil
}

func remoteTooLargeError(maxBytes int64) error {
	return &wrappedStatusError{
		base:   ErrTooLarge,
		detail: fmt.Sprintf("image: remote source exceeds %d bytes", maxBytes),
		status: http.StatusUnprocessableEntity,
	}
}

func checkRemoteContentType(contentType string) error {
	if strings.TrimSpace(contentType) == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return newInvalidParamError(fmt.Sprintf("remote source has invalid Content-Type %q", contentType))
	}
	if mediaType == "image/svg+xml" {
		return newInvalidParamError(fmt.Sprintf("remote source is not a supported raster image (Content-Type %q)", mediaType))
	}
	if strings.HasPrefix(mediaType, "image/") || mediaType == "application/octet-stream" {
		return nil
	}
	return newInvalidParamError(fmt.Sprintf("remote source is not an image (Content-Type %q)", mediaType))
}

// looksLikeImage sniffs the leading magic bytes of the supported raster formats (JPEG, PNG, GIF,
// BMP, WebP, and AVIF/ISO BMFF) so non-image payloads are rejected before streaming up to MaxBytes.
func looksLikeImage(data []byte) bool {
	if len(data) < 2 {
		return false
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return true
	}
	if len(data) >= 8 &&
		data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G' &&
		data[4] == 0x0D && data[5] == 0x0A && data[6] == 0x1A && data[7] == 0x0A {
		return true
	}
	if len(data) >= 6 &&
		data[0] == 'G' && data[1] == 'I' && data[2] == 'F' && data[3] == '8' &&
		(data[4] == '7' || data[4] == '9') && data[5] == 'a' {
		return true
	}
	if data[0] == 'B' && data[1] == 'M' {
		return true
	}
	if len(data) >= 12 &&
		data[0] == 'R' && data[1] == 'I' && data[2] == 'F' && data[3] == 'F' &&
		data[8] == 'W' && data[9] == 'E' && data[10] == 'B' && data[11] == 'P' {
		return true
	}
	if len(data) >= 12 &&
		data[4] == 'f' && data[5] == 't' && data[6] == 'y' && data[7] == 'p' {
		switch string(data[8:12]) {
		case "avif", "avis", "mif1", "msf1", "miaf":
			return true
		}
	}
	return false
}

func validateRemoteURL(ctx context.Context, rawURL string, cfg RemoteConfig, lookup remoteLookupFunc) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return newInvalidParamError(fmt.Sprintf("invalid remote URL: %v", err))
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !cfg.AllowHTTP {
			return newInvalidParamError("remote source URLs must use https")
		}
	default:
		return newInvalidParamError(fmt.Sprintf("remote source scheme %q is not allowed", parsed.Scheme))
	}
	if parsed.User != nil {
		return newInvalidParamError("remote source URLs must not contain credentials")
	}
	host := parsed.Hostname()
	if host == "" {
		return newInvalidParamError("remote source URL has no host")
	}
	if !hostAllowed(host, cfg.AllowedHosts) {
		return newInvalidParamError(fmt.Sprintf("remote host %q is not allowlisted", host))
	}
	if _, resolveErr := resolvePublicAddrs(ctx, host, lookup); resolveErr != nil {
		return resolveErr
	}
	return nil
}

func hostAllowed(host string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, entry := range allowed {
		entry = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(entry), "."))
		if entry == "" {
			continue
		}
		if suffix, ok := strings.CutPrefix(entry, "*."); ok {
			if suffix != "" && strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if host == entry {
			return true
		}
	}
	return false
}

// resolvePublicAddrs resolves host and rejects any address outside the public internet so that
// loopback, RFC1918/ULA, link-local (including 169.254.169.254), multicast, unspecified, and
// IPv6 transition targets cannot be reached. A host resolving to any blocked address is rejected.
func resolvePublicAddrs(ctx context.Context, host string, lookup remoteLookupFunc) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		if isBlockedAddr(addr) {
			return nil, newInvalidParamError(fmt.Sprintf("remote host %q resolves to a blocked address", host))
		}
		return []netip.Addr{addr.Unmap()}, nil
	}
	addrs, err := lookup(ctx, host)
	if err != nil {
		return nil, newInvalidParamError(fmt.Sprintf("could not resolve remote host %q: %v", host, err))
	}
	ips := make([]netip.Addr, 0, len(addrs))
	for _, addr := range addrs {
		if isBlockedAddr(addr) {
			return nil, newInvalidParamError(fmt.Sprintf("remote host %q resolves to a blocked address", host))
		}
		ips = append(ips, addr.Unmap())
	}
	if len(ips) == 0 {
		return nil, newInvalidParamError(fmt.Sprintf("remote host %q has no addresses", host))
	}
	return ips, nil
}

func isBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedAddr(addr)
}

func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return true
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Special-use, transition, and non-global ranges that must never be reachable from a URL fetch:
// IPv4 "this network", CGNAT, IETF protocol assignments, TEST-NET-1/2/3, 6to4 relay, benchmarking,
// reserved/broadcast; IPv6 IPv4-compatible, NAT64, discard, Teredo, documentation, 6to4, ULA,
// link-local, and deprecated site-local.
var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8",
	"100.64.0.0/10",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.88.99.0/24",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"240.0.0.0/4",
	"::/96",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"100::/64",
	"2001::/32",
	"2001:db8::/32",
	"2002::/16",
	"fc00::/7",
	"fe80::/10",
	"fec0::/10",
)

func mustPrefixes(raw ...string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(raw))
	for _, entry := range raw {
		prefixes = append(prefixes, netip.MustParsePrefix(entry))
	}
	return prefixes
}
