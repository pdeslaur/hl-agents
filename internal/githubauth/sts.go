// Package githubauth mints short-lived GitHub tokens on the host by exchanging
// a SPIRE JWT-SVID at octo-sts.dev.
package githubauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

const (
	// DefaultSTSURL is the public octo-sts token exchange endpoint.
	DefaultSTSURL = "https://octo-sts.dev"
	// DefaultAudience is the JWT-SVID audience expected by octo-sts.dev.
	DefaultAudience = "octo-sts.dev"
	// DefaultSPIFFESocket is the host SPIRE agent Workload API socket path.
	DefaultSPIFFESocket = "unix:///run/spire/agent/public/api.sock"
)

// TokenRequest says which GitHub token to mint, and whose it is.
type TokenRequest struct {
	// Agent is the agent that the token is for. It's empty for a host-only identity, which hl-agentd uses in its own name.
	Agent string
	// Repo is "owner/name".
	Repo string
	// Identity is the octo-sts identity.
	Identity string
}

// Minter issues short-lived GitHub tokens.
type Minter interface {
	Token(ctx context.Context, req TokenRequest) (string, error)
}

// SPIREMinter exchanges a JWT-SVID from the host's SPIRE agent for a GitHub token at octo-sts.
type SPIREMinter struct {
	Socket     string
	STSURL     string
	Audience   string
	HTTPClient *http.Client
	// AgentSVIDs gets the identity of the agent that a request names. When it's nil, every request uses the host's.
	AgentSVIDs *AgentSVIDs
	// FetchJWT overrides the SPIRE Workload API call when set (used in tests).
	FetchJWT func(ctx context.Context, audience string) (string, error)
}

// Token mints a GitHub token scoped to the owner of req's repository. With AgentSVIDs, a request that names an agent
// uses that agent's JWT-SVID, and never falls back to the host's.
func (m *SPIREMinter) Token(ctx context.Context, req TokenRequest) (string, error) {
	owner, err := repoOwner(req.Repo)
	if err != nil {
		return "", err
	}
	if req.Identity == "" {
		return "", errors.New("octo-sts identity is required")
	}

	aud := m.Audience
	if aud == "" {
		aud = DefaultAudience
	}
	jwtToken, err := m.jwtFor(ctx, req.Agent, aud)
	if err != nil {
		return "", fmt.Errorf("fetch SPIRE JWT-SVID: %w", err)
	}

	return m.exchange(ctx, jwtToken, owner, req.Identity)
}

func repoOwner(repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("invalid repo %q (expected owner/name)", repo)
	}
	return owner, nil
}

func (m *SPIREMinter) jwtFor(ctx context.Context, agent, audience string) (string, error) {
	hostJWT, err := m.fetchJWT(ctx, audience)
	if err != nil || agent == "" || m.AgentSVIDs == nil {
		return hostJWT, err
	}
	// hl-agentd isn't told the trust domain, so take it from its own SVID.
	host, err := jwtsvid.ParseInsecure(hostJWT, []string{audience})
	if err != nil {
		return "", fmt.Errorf("read the trust domain from the host's JWT-SVID: %w", err)
	}
	return m.AgentSVIDs.FetchJWT(ctx, host.ID.TrustDomain(), agent, audience)
}

func (m *SPIREMinter) fetchJWT(ctx context.Context, audience string) (string, error) {
	if m.FetchJWT != nil {
		return m.FetchJWT(ctx, audience)
	}
	sock := m.Socket
	if sock == "" {
		sock = DefaultSPIFFESocket
	}
	if !strings.HasPrefix(sock, "unix://") {
		sock = "unix://" + sock
	}
	svid, err := workloadapi.FetchJWTSVID(ctx, jwtsvid.Params{
		Audience: audience,
	}, workloadapi.WithAddr(sock))
	if err != nil {
		return "", err
	}
	return svid.Marshal(), nil
}

func (m *SPIREMinter) exchange(ctx context.Context, idToken, owner, identity string) (string, error) {
	base := strings.TrimRight(m.STSURL, "/")
	if base == "" {
		base = DefaultSTSURL
	}
	u := base + "/sts/exchange?" + url.Values{
		"scope":    {owner},
		"identity": {identity},
	}.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+idToken)

	client := m.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("octo-sts exchange: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", fmt.Errorf("octo-sts exchange (%s as %s): %s: %s", owner, identity, resp.Status, strings.TrimSpace(string(body)))
	}

	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode octo-sts response: %w", err)
	}
	if out.Token == "" {
		return "", errors.New("octo-sts response contained no token")
	}
	return out.Token, nil
}
