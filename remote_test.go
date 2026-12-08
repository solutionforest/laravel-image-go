package image

import (
	"context"
	"errors"
	"net"
	"testing"
)

// TestFromURLRejectsSSRFTargets proves that the fluent remote source refuses loopback,
// metadata, private, and IPv6-local targets before any network connection is attempted.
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

// TestRedirectTargetValidationRejectsPrivateIP covers the check re-run on every redirect hop:
// CheckRedirect calls validateRemoteURL with the resolved Location, which rejects private IPs.
func TestRedirectTargetValidationRejectsPrivateIP(t *testing.T) {
	cfg := DefaultRemoteConfig()
	for _, target := range []string{
		"https://10.1.2.3/photo.jpg",
		"https://127.0.0.1/photo.jpg",
		"https://169.254.169.254/photo.jpg",
		"https://[::1]/photo.jpg",
	} {
		if err := validateRemoteURL(context.Background(), target, cfg); err == nil {
			t.Fatalf("redirect target %q was not rejected", target)
		}
	}
}

func TestFromURLRequiresHTTPSByDefault(t *testing.T) {
	if _, err := FromURLWithConfig("http://images.example.com/photo.jpg", DefaultRemoteConfig()); err == nil {
		t.Fatal("expected plaintext http:// to be rejected")
	}
	cfg := DefaultRemoteConfig()
	cfg.AllowedHosts = []string{"images.example.com"}
	if !hostAllowed("images.example.com", cfg.AllowedHosts) {
		t.Fatal("expected exact host to be allowlisted")
	}
	if !hostAllowed("a.cdn.example.com", []string{"*.example.com"}) {
		t.Fatal("expected wildcard subdomain to be allowlisted")
	}
	if hostAllowed("example.com.evil.net", []string{"*.example.com"}) {
		t.Fatal("wildcard must not match a suffix attack")
	}
}

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "10.0.0.1", "172.16.0.1", "192.168.0.1",
		"169.254.169.254", "0.0.0.0", "100.64.0.1", "240.0.0.1",
		"fc00::1", "fe80::1", "ff02::1",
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
