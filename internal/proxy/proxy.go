// Package proxy implements an HTTP/CONNECT egress proxy that lets agent microVMs reach only public addresses.
package proxy

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/chainguard-dev/clog"
)

type allowHostsKey struct{}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// Policy controls which destinations the egress proxy will dial.
type Policy struct {
	// AllowHosts restricts traffic to exact hostnames or "*.suffix". When empty, all public hosts are allowed.
	// Private, LAN and Tailscale addresses are always blocked.
	AllowHosts []string
	// AgentPolicies overrides AllowHosts by agent name, the username in HTTP Basic Proxy-Authorization.
	AgentPolicies map[string][]string
	// LookupIP overrides DNS resolution in tests.
	LookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
}

// Handler serves the HTTP proxy requests and HTTPS CONNECT tunnels that its Policy allows.
type Handler struct {
	Transport http.RoundTripper

	dial   func(ctx context.Context, network, addr string) (net.Conn, error)
	policy atomic.Pointer[Policy]
}

// NewHandler returns an egress proxy Handler with sensible timeouts.
func NewHandler(p Policy) *Handler {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	h := &Handler{dial: d.DialContext}
	h.SetPolicy(p)
	h.Transport = &http.Transport{
		DialContext:         h.dialSafe,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return h
}

// Policy returns the policy currently applied to new requests.
func (h *Handler) Policy() Policy {
	return *h.policy.Load()
}

// SetPolicy replaces the policy for new requests. Established requests and tunnels keep running.
func (h *Handler) SetPolicy(p Policy) {
	h.policy.Store(&p)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && !r.URL.IsAbs() && r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	ctx := r.Context()
	agent := proxyAuthUser(r.Header.Get("Proxy-Authorization"))
	if allow, ok := h.Policy().allowHostsFor(agent); ok {
		ctx = context.WithValue(ctx, allowHostsKey{}, allow)
	}
	r = r.WithContext(ctx)
	if r.Method == http.MethodConnect {
		h.handleConnect(w, r)
		return
	}
	h.handleHTTP(w, r)
}

func (h *Handler) handleConnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := clog.FromContext(ctx)

	host, port, err := splitHostPort(r.Host, "443")
	if err != nil {
		http.Error(w, "invalid target host", http.StatusBadRequest)
		return
	}
	conn, err := h.dialSafe(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		log.Warn("egress connect denied", "host", host, "port", port, "err", err)
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	defer conn.Close()

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, _, err := hj.Hijack()
	if err != nil {
		return
	}
	defer clientConn.Close()

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	log.Info("egress connect allowed", "host", host, "port", port)

	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(conn, clientConn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(clientConn, conn); done <- struct{}{} }()
	<-done
}

func (h *Handler) handleHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := clog.FromContext(ctx)

	if !r.URL.IsAbs() {
		http.Error(w, "absolute URL required", http.StatusBadRequest)
		return
	}
	// dialSafe checks this too, but it doesn't run when Transport reuses a connection.
	if host := r.URL.Hostname(); !h.Policy().hostAllowed(ctx, host) {
		err := notAllowedError(host)
		log.Warn("egress http denied", "host", r.URL.Host, "err", err)
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	outReq := r.Clone(ctx)
	outReq.RequestURI = ""
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authorization")

	resp, err := h.Transport.RoundTrip(outReq)
	if err != nil {
		log.Warn("egress http denied", "host", r.URL.Host, "err", err)
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	defer resp.Body.Close()

	log.Info("egress http allowed", "host", r.URL.Host, "status", resp.StatusCode)
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (h *Handler) dialSafe(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid address %q: %w", addr, err)
	}
	pol := h.Policy()
	if !pol.hostAllowed(ctx, host) {
		return nil, notAllowedError(host)
	}

	ips, err := pol.resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses for %q", host)
	}

	var allowed []netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if IsBlockedIP(ip) {
			return nil, fmt.Errorf("blocked destination IP %s for %q", ip, host)
		}
		allowed = append(allowed, ip)
	}

	var lastErr error
	for _, ip := range allowed {
		conn, err := h.dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func notAllowedError(host string) error {
	return fmt.Errorf("host %q not in allowlist", host)
}

// IsBlockedIP reports whether ip isn't public, which includes CGNAT addresses because Tailscale uses them.
func IsBlockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsValid() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		cgnatPrefix.Contains(ip)
}

func (p Policy) allowHostsFor(agent string) ([]string, bool) {
	if agent == "" || len(p.AgentPolicies) == 0 {
		return nil, false
	}
	allow, ok := p.AgentPolicies[agent]
	if !ok || len(allow) == 0 {
		return nil, false
	}
	return allow, true
}

func (p Policy) hostAllowed(ctx context.Context, host string) bool {
	allow := p.AllowHosts
	if ctxAllow, ok := ctx.Value(allowHostsKey{}).([]string); ok {
		allow = ctxAllow
	}
	if len(allow) == 0 {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, pat := range allow {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat == host {
			return true
		}
		if strings.HasPrefix(pat, "*.") && strings.HasSuffix(host, pat[1:]) {
			return true
		}
	}
	return false
}

func proxyAuthUser(hdr string) string {
	const prefix = "Basic "
	if !strings.HasPrefix(hdr, prefix) {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(hdr[len(prefix):]))
	if err != nil {
		return ""
	}
	user, _, _ := strings.Cut(string(decoded), ":")
	return user
}

func (p Policy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	if p.LookupIP != nil {
		return p.LookupIP(ctx, host)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		if ip, ok := netip.AddrFromSlice(a.IP); ok {
			out = append(out, ip.Unmap())
		}
	}
	return out, nil
}

func splitHostPort(hostport, defaultPort string) (string, string, error) {
	if strings.Contains(hostport, ":") {
		return net.SplitHostPort(hostport)
	}
	return hostport, defaultPort, nil
}
