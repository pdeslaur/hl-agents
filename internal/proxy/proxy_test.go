package proxy

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestIsBlockedIP(t *testing.T) {
	tests := []struct {
		ip      string
		blocked bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"10.0.0.5", true},
		{"172.16.1.10", true},
		{"192.168.1.50", true},
		{"169.254.169.254", true},
		{"100.64.0.1", true},      // Tailscale / CGNAT
		{"100.127.255.254", true}, // Tailscale / CGNAT
		{"fc00::1", true},
		{"fe80::1", true},
		{"0.0.0.0", true},
		{"1.1.1.1", false},
		{"140.82.112.4", false}, // github.com
		{"2606:4700:4700::1111", false},
	}

	for _, tc := range tests {
		ip := netip.MustParseAddr(tc.ip)
		if got := IsBlockedIP(ip); got != tc.blocked {
			t.Errorf("IsBlockedIP(%s) = %v, want %v", tc.ip, got, tc.blocked)
		}
	}
}

func TestDialSafeBlocksPrivateAndDisallowed(t *testing.T) {
	h := NewHandler(Policy{
		AllowHosts: []string{"api.anthropic.com", "*.github.com"},
		LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "api.anthropic.com" {
				return []netip.Addr{netip.MustParseAddr("192.168.1.10")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
		},
	})

	if _, err := h.dialSafe(context.Background(), "tcp", "evil.example:443"); err == nil {
		t.Error("expected disallowed host to fail")
	}
	if _, err := h.dialSafe(context.Background(), "tcp", "api.anthropic.com:443"); err == nil {
		t.Error("expected RFC1918 resolved IP to be blocked even when host is allowlisted")
	}
	if !h.Policy().hostAllowed(context.Background(), "api.github.com") {
		t.Error("expected wildcard *.github.com to match api.github.com")
	}
}

func TestPerAgentPolicyAndHealthz(t *testing.T) {
	h := NewHandler(Policy{
		AgentPolicies: map[string][]string{
			"restricted": {"api.anthropic.com"},
		},
		LookupIP: func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
		},
	})

	// Health check returns 200.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", rec.Code)
	}

	// Restricted agent cannot CONNECT to a non-allowlisted host.
	req := httptest.NewRequest(http.MethodConnect, "https://example.com:443", nil)
	req.Host = "example.com:443"
	req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("restricted:x")))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("restricted agent CONNECT example.com = %d, want 403", rec.Code)
	}
}

func TestSetPolicyAppliesToNewRequests(t *testing.T) {
	h := NewHandler(Policy{
		LookupIP: func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
		},
	})
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("claude:x"))
	connect := func() int {
		req := httptest.NewRequest(http.MethodConnect, "https://example.com:443", nil)
		req.Host = "example.com:443"
		req.Header.Set("Proxy-Authorization", auth)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	allowedCtx := func() context.Context {
		allow, ok := h.Policy().allowHostsFor("claude")
		if !ok {
			return context.Background()
		}
		return context.WithValue(context.Background(), allowHostsKey{}, allow)
	}

	if !h.Policy().hostAllowed(allowedCtx(), "example.com") {
		t.Fatal("expected unrestricted agent to be allowed example.com")
	}

	p := h.Policy()
	p.AgentPolicies = map[string][]string{"claude": {"api.anthropic.com"}}
	h.SetPolicy(p)
	if code := connect(); code != http.StatusForbidden {
		t.Fatalf("CONNECT example.com after restricting = %d, want 403", code)
	}
	if h.Policy().hostAllowed(allowedCtx(), "example.com") {
		t.Error("expected example.com to be denied after restricting")
	}
	if !h.Policy().hostAllowed(allowedCtx(), "api.anthropic.com") {
		t.Error("expected api.anthropic.com to be allowed after restricting")
	}

	p.AgentPolicies = nil
	h.SetPolicy(p)
	if !h.Policy().hostAllowed(allowedCtx(), "example.com") {
		t.Error("expected example.com to be allowed after removing allowHosts")
	}
}
