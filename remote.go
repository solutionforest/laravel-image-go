package image

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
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
	// MaxBytes caps the response body size in bytes (default 32 MiB).
	MaxBytes int64
	// Timeout bounds the entire fetch, including redirects (default 10s).
	Timeout time.Duration
	// MaxRedirects caps redirect hops (default 3).
	MaxRedirects int
	// AllowHTTP permits plaintext http:// URLs (default false; HTTPS only).
	AllowHTTP bool
	// MaxPixels caps decoded dimensions (default DefaultMaxPixels).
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

	data, err := fetchRemote(ctx, rawURL, cfg)
	if err != nil {
		return nil, err
	}
	return FromBytesWithLimit(data, cfg.MaxPixels)
}

func fetchRemote(ctx context.Context, rawURL string, cfg RemoteConfig) (_ []byte, err error) {
	if urlErr := validateRemoteURL(ctx, rawURL, cfg); urlErr != nil {
		return nil, urlErr
	}

	dialer := &net.Dialer{Timeout: cfg.Timeout}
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
			ips, resolveErr := resolvePublicIPs(ctx, host)
			if resolveErr != nil {
				return nil, resolveErr
			}
			var lastErr error
			for _, ip := range ips {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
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
			return validateRemoteURL(req.Context(), req.URL.String(), cfg)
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
	if ctErr := checkRemoteContentType(resp.Header.Get("Content-Type")); ctErr != nil {
		return nil, ctErr
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, cfg.MaxBytes+1))
	if err != nil {
		return nil, newInvalidParamError(fmt.Sprintf("reading remote source: %v", err))
	}
	if int64(len(data)) > cfg.MaxBytes {
		return nil, &wrappedStatusError{
			base:   ErrTooLarge,
			detail: fmt.Sprintf("image: remote source exceeds %d bytes", cfg.MaxBytes),
			status: http.StatusUnprocessableEntity,
		}
	}
	return data, nil
}

func checkRemoteContentType(contentType string) error {
	if contentType == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return newInvalidParamError(fmt.Sprintf("remote source has invalid Content-Type %q", contentType))
	}
	if strings.HasPrefix(mediaType, "image/") || mediaType == "application/octet-stream" {
		return nil
	}
	return newInvalidParamError(fmt.Sprintf("remote source is not an image (Content-Type %q)", mediaType))
}

func validateRemoteURL(ctx context.Context, rawURL string, cfg RemoteConfig) error {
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
	host := parsed.Hostname()
	if host == "" {
		return newInvalidParamError("remote source URL has no host")
	}
	if !hostAllowed(host, cfg.AllowedHosts) {
		return newInvalidParamError(fmt.Sprintf("remote host %q is not allowlisted", host))
	}
	if _, resolveErr := resolvePublicIPs(ctx, host); resolveErr != nil {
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
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if suffix, ok := strings.CutPrefix(entry, "*."); ok {
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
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

// resolvePublicIPs resolves host and rejects any address outside the public internet so that
// loopback, RFC1918/ULA, link-local (including 169.254.169.254), multicast, and unspecified
// targets cannot be reached. A host that resolves to any blocked address is rejected entirely.
func resolvePublicIPs(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return nil, newInvalidParamError(fmt.Sprintf("remote host %q resolves to a blocked address", host))
		}
		return []net.IP{ip}, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, newInvalidParamError(fmt.Sprintf("could not resolve remote host %q: %v", host, err))
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if isBlockedIP(addr.IP) {
			return nil, newInvalidParamError(fmt.Sprintf("remote host %q resolves to a blocked address", host))
		}
		ips = append(ips, addr.IP)
	}
	if len(ips) == 0 {
		return nil, newInvalidParamError(fmt.Sprintf("remote host %q has no addresses", host))
	}
	return ips, nil
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	// Ranges Go's helpers do not classify but that must never be reachable from a URL fetch:
	// carrier-grade NAT (100.64.0.0/10), IETF protocol assignments (192.0.0.0/24),
	// benchmarking (198.18.0.0/15), reserved (240.0.0.0/4), and IPv6 unique-local.
	for _, cidr := range blockedCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 0 // 0.0.0.0/8 "this network"
	}
	return false
}

var blockedCIDRs = mustCIDRs(
	"100.64.0.0/10",
	"192.0.0.0/24",
	"198.18.0.0/15",
	"240.0.0.0/4",
	"fc00::/7",
	"fe80::/10",
)

func mustCIDRs(raw ...string) []*net.IPNet {
	nets := make([]*net.IPNet, 0, len(raw))
	for _, entry := range raw {
		_, network, err := net.ParseCIDR(entry)
		if err != nil {
			panic("image: invalid blocked CIDR " + entry)
		}
		nets = append(nets, network)
	}
	return nets
}
