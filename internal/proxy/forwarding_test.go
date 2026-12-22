package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const publicIP = "93.184.215.14"

var schemes = []struct{ name, port string }{{"http", "80"}, {"https", "443"}}

// egress is a running proxy that connects to dest instead of the public address it dialed.
type egress struct {
	handler   *Handler
	dest      *httptest.Server
	proxySock string

	mu       sync.Mutex
	dialed   []string
	received []http.Header
}

// newEgress starts a proxy that applies p and resolves every name to ips.
func newEgress(t *testing.T, scheme string, p Policy, ips ...string) *egress {
	t.Helper()
	e := &egress{}

	var destSock string
	e.dest, destSock = newUnixServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.received = append(e.received, r.Header.Clone())
		e.mu.Unlock()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("destination: read body: %v", err)
		}
		w.Header().Set("X-Destination", "reached")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(body)
	}))
	if scheme == "https" {
		e.dest.StartTLS()
	} else {
		e.dest.Start()
	}

	p.LookupIP = func(context.Context, string) ([]netip.Addr, error) {
		var addrs []netip.Addr
		for _, ip := range ips {
			addrs = append(addrs, netip.MustParseAddr(ip))
		}
		return addrs, nil
	}
	h := NewHandler(p)
	e.handler = h
	h.dial = func(ctx context.Context, _, addr string) (net.Conn, error) {
		e.mu.Lock()
		e.dialed = append(e.dialed, addr)
		e.mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, "unix", destSock)
	}
	var proxy *httptest.Server
	proxy, e.proxySock = newUnixServer(t, h)
	proxy.Start()
	return e
}

// newUnixServer returns an unstarted server on a Unix socket, because agent microVMs refuse TCP connections to loopback.
func newUnixServer(t *testing.T, h http.Handler) (*httptest.Server, string) {
	t.Helper()
	// Not t.TempDir, whose path can be too long for a socket.
	dir, err := os.MkdirTemp("", "proxy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	_ = srv.Listener.Close()
	srv.Listener = ln
	t.Cleanup(srv.Close)
	return srv, sock
}

// post sends body to rawURL through the proxy, as agent. For a refused tunnel it returns the proxy's status.
func (e *egress) post(t *testing.T, agent, rawURL, body string) (int, http.Header, string) {
	t.Helper()
	errRefused := errors.New("proxy refused the tunnel")
	var connectStatus int
	tr := &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword(agent, "secret"), Host: "proxy"}),
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", e.proxySock)
		},
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
			if resp.StatusCode != http.StatusOK {
				connectStatus = resp.StatusCode
				return errRefused
			}
			return nil
		},
	}
	if cert := e.dest.Certificate(); cert != nil {
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		tr.TLSClientConfig = &tls.Config{RootCAs: roots}
	}
	defer tr.CloseIdleConnections()

	resp, err := (&http.Client{Transport: tr}).Post(rawURL, "text/plain", strings.NewReader(body))
	if errors.Is(err, errRefused) {
		return connectStatus, nil, ""
	}
	if err != nil {
		t.Fatalf("POST %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("POST %s: read body: %v", rawURL, err)
	}
	return resp.StatusCode, resp.Header, string(got)
}

func (e *egress) checkDialed(t *testing.T, want ...string) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !slices.Equal(e.dialed, want) {
		t.Errorf("proxy dialed %q, want %q", e.dialed, want)
	}
}

func TestForwardAllowedHost(t *testing.T) {
	for _, s := range schemes {
		t.Run(s.name, func(t *testing.T) {
			e := newEgress(t, s.name, Policy{AllowHosts: []string{"example.com"}}, publicIP)
			body := strings.Repeat("ping", 64<<10)
			status, header, got := e.post(t, "claude", s.name+"://example.com/", body)
			if status != http.StatusAccepted {
				t.Errorf("status = %d, want %d", status, http.StatusAccepted)
			}
			if v := header.Get("X-Destination"); v != "reached" {
				t.Errorf("X-Destination = %q, want %q", v, "reached")
			}
			if got != body {
				t.Errorf("echoed body has %d bytes, want the %d bytes sent", len(got), len(body))
			}
			e.checkDialed(t, net.JoinHostPort(publicIP, s.port))
		})
	}
}

func TestForwardAppliesAllowHosts(t *testing.T) {
	policy := Policy{
		AllowHosts:    []string{"other.example"},
		AgentPolicies: map[string][]string{"claude": {"example.com"}},
	}
	tests := []struct {
		name, agent, host string
		want              int
	}{
		{"host on the agent's own list", "claude", "example.com", http.StatusAccepted},
		{"host only on the shared list", "claude", "other.example", http.StatusForbidden},
		{"host only on another agent's list", "codex", "example.com", http.StatusForbidden},
	}
	for _, s := range schemes {
		for _, tc := range tests {
			t.Run(s.name+"/"+tc.name, func(t *testing.T) {
				e := newEgress(t, s.name, policy, publicIP)
				if status, _, _ := e.post(t, tc.agent, s.name+"://"+tc.host+"/", ""); status != tc.want {
					t.Errorf("status = %d, want %d", status, tc.want)
				}
				if tc.want == http.StatusForbidden {
					e.checkDialed(t)
				}
			})
		}
	}
}

func TestForwardBlocksHostAnotherAgentUsed(t *testing.T) {
	for _, s := range schemes {
		t.Run(s.name, func(t *testing.T) {
			e := newEgress(t, s.name, Policy{
				AgentPolicies: map[string][]string{"claude": {"other.example"}},
			}, publicIP)
			target := s.name + "://example.com/"
			if status, _, _ := e.post(t, "codex", target, ""); status != http.StatusAccepted {
				t.Fatalf("unrestricted agent: status = %d, want %d", status, http.StatusAccepted)
			}
			if status, _, _ := e.post(t, "claude", target, ""); status != http.StatusForbidden {
				t.Errorf("restricted agent: status = %d, want %d", status, http.StatusForbidden)
			}
		})
	}
}

func TestForwardBlocksHostRemovedFromAllowHosts(t *testing.T) {
	for _, s := range schemes {
		t.Run(s.name, func(t *testing.T) {
			e := newEgress(t, s.name, Policy{AllowHosts: []string{"example.com"}}, publicIP)
			target := s.name + "://example.com/"
			if status, _, _ := e.post(t, "claude", target, ""); status != http.StatusAccepted {
				t.Fatalf("listed host: status = %d, want %d", status, http.StatusAccepted)
			}
			p := e.handler.Policy()
			p.AllowHosts = []string{"other.example"}
			e.handler.SetPolicy(p)
			if status, _, _ := e.post(t, "claude", target, ""); status != http.StatusForbidden {
				t.Errorf("removed host: status = %d, want %d", status, http.StatusForbidden)
			}
		})
	}
}

func TestForwardBlocksPrivateAddresses(t *testing.T) {
	tests := []struct {
		name, host string
		ips        []string
	}{
		{"private address", "10.0.0.5", nil},
		{"loopback address", "127.0.0.1", nil},
		{"CGNAT address", "100.64.0.1", nil},
		{"IPv6 loopback address", "[::1]", nil},
		{"private IPv4 address as IPv6", "[::ffff:10.0.0.5]", nil},
		{"CGNAT address as IPv6", "[::ffff:100.64.0.1]", nil},
		{"name with a private address", "example.com", []string{"10.0.0.5"}},
		{"name with a CGNAT address", "example.com", []string{"100.64.0.1"}},
		{"name with a CGNAT address as IPv6", "example.com", []string{"::ffff:100.64.0.1"}},
		{"name with a public and a private address", "example.com", []string{publicIP, "10.0.0.5"}},
	}
	for _, s := range schemes {
		for _, tc := range tests {
			t.Run(s.name+"/"+tc.name, func(t *testing.T) {
				allow := []string{strings.Trim(tc.host, "[]")}
				e := newEgress(t, s.name, Policy{AllowHosts: allow}, tc.ips...)
				if status, _, _ := e.post(t, "claude", s.name+"://"+tc.host+"/", ""); status != http.StatusForbidden {
					t.Errorf("status = %d, want %d", status, http.StatusForbidden)
				}
				e.checkDialed(t)
			})
		}
	}
}

func TestForwardHidesProxyCredentials(t *testing.T) {
	for _, s := range schemes {
		t.Run(s.name, func(t *testing.T) {
			// Only claude may reach the host, so a request that arrives did carry its credentials to the proxy.
			e := newEgress(t, s.name, Policy{
				AllowHosts:    []string{"other.example"},
				AgentPolicies: map[string][]string{"claude": {"example.com"}},
			}, publicIP)
			e.post(t, "claude", s.name+"://example.com/", "")

			e.mu.Lock()
			defer e.mu.Unlock()
			if len(e.received) != 1 {
				t.Fatalf("destination got %d requests, want 1", len(e.received))
			}
			if got, ok := e.received[0]["Proxy-Authorization"]; ok {
				t.Errorf("destination got Proxy-Authorization %q, want none", got)
			}
		})
	}
}

func TestForwardToRefusingDestination(t *testing.T) {
	for _, s := range schemes {
		t.Run(s.name, func(t *testing.T) {
			e := newEgress(t, s.name, Policy{}, publicIP)
			e.dest.Close()
			if status, _, _ := e.post(t, "claude", s.name+"://example.com/", ""); status != http.StatusForbidden {
				t.Errorf("status = %d, want %d", status, http.StatusForbidden)
			}
			e.checkDialed(t, net.JoinHostPort(publicIP, s.port))
		})
	}
}

func TestForwardRejectsRelativeURL(t *testing.T) {
	rec := httptest.NewRecorder()
	NewHandler(Policy{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/path", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("GET /path = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}
