package image

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// TestFromURLRejectsSSRFTargets proves that the fluent remote source refuses loopback,
// metadata, private, IPv6-local, IPv6-transition, and credentialed targets before any network
// connection is attempted.
func TestFromURLRejectsSSRFTargets(t *testing.T) {
	cfg := DefaultRemoteConfig()
	targets := []string{
		"https://127.0.0.1/photo.jpg",
		"https://169.254.169.254/latest/meta-data/iam/security-credentials/",
		"https://[::1]/photo.jpg",
		"https://10.0.0.5/photo.jpg",
		"https://172.16.4.4/photo.jpg",
		"https://192.168.1.10/photo.jpg",
		"https://[fd00::1]/photo.jpg",
		"https://[fe80::1]/photo.jpg",
		"https://[fe80::1%25eth0]/photo.jpg",
		"https://[::ffff:127.0.0.1]/photo.jpg",
		"https://[::ffff:169.254.169.254]/photo.jpg",
		"https://[::127.0.0.1]/photo.jpg",
		"https://[64:ff9b::169.254.169.254]/photo.jpg",
		"https://user:pass@images.example.com/photo.jpg",
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			_, err := FromURLWithConfig(target, cfg)
			if err == nil {
				t.Fatalf("FromURL(%q) succeeded, want SSRF rejection", target)
			}
			if !errors.Is(err, ErrInvalidParameter) {
				t.Fatalf("FromURL(%q) error = %v, want ErrInvalidParameter", target, err)
			}
		})
	}
}

// TestFromURLRejectsNonAllowlistedHost uses an allowlist so the host is rejected before DNS.
func TestFromURLRejectsNonAllowlistedHost(t *testing.T) {
	cfg := DefaultRemoteConfig()
	cfg.AllowedHosts = []string{"images.example.com", "*.cdn.example.com"}

	_, err := FromURLWithConfig("https://evil.example.net/photo.jpg", cfg)
	if err == nil || !errors.Is(err, ErrInvalidParameter) {
		t.Fatalf("FromURL(non-allowlisted) error = %v, want ErrInvalidParameter", err)
	}
}

func TestFromURLRequiresHTTPSByDefault(t *testing.T) {
	if _, err := FromURLWithConfig("http://images.example.com/photo.jpg", DefaultRemoteConfig()); err == nil {
		t.Fatal("expected plaintext http:// to be rejected")
	}
	cfg := DefaultRemoteConfig()
	cfg.AllowedHosts = []string{"images.example.com."}
	if !hostAllowed("images.example.com", cfg.AllowedHosts) {
		t.Fatal("expected exact host to be allowlisted (ignoring trailing dot)")
	}
	if !hostAllowed("a.cdn.example.com", []string{"*.example.com"}) {
		t.Fatal("expected wildcard subdomain to be allowlisted")
	}
	if hostAllowed("example.com", []string{"*.example.com"}) {
		t.Fatal("wildcard must not match apex domain")
	}
	if hostAllowed("example.com.evil.net", []string{"*.example.com"}) {
		t.Fatal("wildcard must not match a suffix attack")
	}
	if hostAllowed("anything.com", []string{"*."}) {
		t.Fatal("empty wildcard must not match anything")
	}
}

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "10.0.0.1", "172.16.0.1", "192.168.0.1",
		"169.254.169.254", "0.0.0.0", "100.64.0.1", "192.0.2.1",
		"198.18.0.1", "203.0.113.1", "240.0.0.1", "255.255.255.255",
		"fc00::1", "fe80::1", "fec0::1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::127.0.0.1",
		"64:ff9b::169.254.169.254", "2002:7f00:0001::1", "2001:db8::1",
	}
	for _, raw := range blocked {
		if !isBlockedIP(parseTestIP(t, raw)) {
			t.Fatalf("%s should be blocked", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111"} {
		if isBlockedIP(parseTestIP(t, raw)) {
			t.Fatalf("%s should be allowed", raw)
		}
	}
}

func parseTestIP(t *testing.T, raw string) net.IP {
	t.Helper()
	ip := net.ParseIP(raw)
	if ip == nil {
		t.Fatalf("invalid test IP %q", raw)
	}
	return ip
}

// TestFetchRemoteEndToEndGuards exercises the real HTTP client, redirect handler, dialer IP
// checks, content-type/magic-byte sniffing, and byte caps against local httptest servers without
// relaxing any production SSRF validation.
func TestFetchRemoteEndToEndGuards(t *testing.T) {
	pngBytes, err := NewCanvasWithColor(12, 8, RGB(30, 120, 210)).ToPNG().Bytes()
	if err != nil {
		t.Fatalf("encode sample png: %v", err)
	}
	avifBytes, err := NewCanvasWithColor(12, 8, RGBA(30, 120, 210, 128)).ToAVIF().Quality(90).Bytes()
	if err != nil {
		t.Fatalf("encode sample avif: %v", err)
	}

	var privateHits atomic.Int32
	privateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		privateHits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer privateSrv.Close()

	publicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/ok.avif":
			w.Header().Set("Content-Type", "image/avif")
			_, _ = w.Write(avifBytes)
		case "/redirect-private":
			http.Redirect(w, r, privateSrv.URL+"/secret.png", http.StatusFound)
		case "/redirect-metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/redirect-disallowed":
			http.Redirect(w, r, "http://evil.example.net/photo.png", http.StatusFound)
		case "/hop1":
			http.Redirect(w, r, "/hop2", http.StatusFound)
		case "/hop2":
			http.Redirect(w, r, "/hop3", http.StatusFound)
		case "/hop3":
			http.Redirect(w, r, "/ok.png", http.StatusFound)
		case "/hop0":
			http.Redirect(w, r, "/hop1", http.StatusFound)
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html>not an image</html>"))
		case "/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`))
		case "/spoofed":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("<html>actually html</html>"))
		case "/huge":
			w.Header().Set("Content-Type", "image/png")
			payload := append([]byte{}, pngBytes...)
			payload = append(payload, make([]byte, 2048)...)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer publicSrv.Close()

	_, publicPort, err := net.SplitHostPort(publicSrv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split public addr: %v", err)
	}
	fakePublicIP := netip.MustParseAddr("93.184.216.34")
	var rebindCount atomic.Int32

	deps := remoteDeps{
		lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "public.test", "evil.example.net":
				return []netip.Addr{fakePublicIP}, nil
			case "rebind.test":
				if rebindCount.Add(1) == 1 {
					return []netip.Addr{fakePublicIP}, nil
				}
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			default:
				return nil, errors.New("unexpected lookup " + host)
			}
		},
		dial: func(ctx context.Context, network string, addr netip.Addr, _ string) (net.Conn, error) {
			if addr != fakePublicIP {
				return nil, errors.New("unexpected dial to " + addr.String())
			}
			var d net.Dialer
			return d.DialContext(ctx, network, publicSrv.Listener.Addr().String())
		},
	}

	baseURL := "http://public.test:" + publicPort
	cfg := RemoteConfig{
		AllowedHosts: []string{"public.test", "rebind.test"},
		MaxBytes:     1024,
		Timeout:      5 * time.Second,
		MaxRedirects: 3,
		AllowHTTP:    true,
		MaxPixels:    DefaultMaxPixels,
	}

	// 1. Valid PNG and AVIF (with alpha) fetch and decode cleanly.
	for _, path := range []string{"/ok.png", "/ok.avif"} {
		data, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+path, cfg, deps)
		if fetchErr != nil {
			t.Fatalf("fetch %s failed: %v", path, fetchErr)
		}
		img, decErr := FromBytesWithLimit(data, cfg.MaxPixels)
		if decErr != nil {
			t.Fatalf("decode %s failed: %v", path, decErr)
		}
		if w, h := img.Dimensions(); w != 12 || h != 8 {
			t.Fatalf("%s dims = %dx%d, want 12x8", path, w, h)
		}
	}

	// 2. Redirect to 127.0.0.1 is rejected and the private server receives 0 requests.
	if _, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+"/redirect-private", cfg, deps); !errors.Is(fetchErr, ErrInvalidParameter) {
		t.Fatalf("redirect-private err = %v, want ErrInvalidParameter", fetchErr)
	}
	if hits := privateHits.Load(); hits != 0 {
		t.Fatalf("private server was hit %d times, want 0", hits)
	}

	// 3. Redirect to metadata IP and non-allowlisted host are rejected.
	if _, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+"/redirect-metadata", cfg, deps); !errors.Is(fetchErr, ErrInvalidParameter) {
		t.Fatalf("redirect-metadata err = %v, want ErrInvalidParameter", fetchErr)
	}
	if _, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+"/redirect-disallowed", cfg, deps); !errors.Is(fetchErr, ErrInvalidParameter) {
		t.Fatalf("redirect-disallowed err = %v, want ErrInvalidParameter", fetchErr)
	}

	// 4. DNS rebinding between URL validation and DialContext is blocked.
	if _, fetchErr := fetchRemoteWithDeps(context.Background(), "http://rebind.test:"+publicPort+"/ok.png", cfg, deps); !errors.Is(fetchErr, ErrInvalidParameter) {
		t.Fatalf("rebind.test err = %v, want ErrInvalidParameter", fetchErr)
	}

	// 5. Exactly MaxRedirects (3) succeeds; 4 redirects fails.
	if _, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+"/hop1", cfg, deps); fetchErr != nil {
		t.Fatalf("3 redirects should succeed, got %v", fetchErr)
	}
	if _, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+"/hop0", cfg, deps); !errors.Is(fetchErr, ErrInvalidParameter) {
		t.Fatalf("4 redirects err = %v, want ErrInvalidParameter", fetchErr)
	}

	// 6. Content-Type and magic-byte sniffing reject HTML, SVG, and spoofed image headers.
	for _, path := range []string{"/html", "/svg", "/spoofed"} {
		if _, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+path, cfg, deps); !errors.Is(fetchErr, ErrInvalidParameter) {
			t.Fatalf("%s err = %v, want ErrInvalidParameter", path, fetchErr)
		}
	}

	// 7. Oversized body returns ErrTooLarge.
	if _, fetchErr := fetchRemoteWithDeps(context.Background(), baseURL+"/huge", cfg, deps); !errors.Is(fetchErr, ErrTooLarge) {
		t.Fatalf("/huge err = %v, want ErrTooLarge", fetchErr)
	}
}
