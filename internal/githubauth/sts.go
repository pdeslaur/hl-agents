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
	"os"
	"strings"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
	Socket string
	// IDPath is the path of the host's own SPIFFE ID, /host/<host>/<user>.
	IDPath     string
	STSURL     string
	Audience   string
	HTTPClient *http.Client
	// AgentIdentities makes a request that names an agent use that agent's identity, /agent/<agent>.
	AgentIdentities bool
	// FetchJWT overrides the SPIRE Workload API call for the host's own JWT-SVID when set (used in tests).
	FetchJWT func(ctx context.Context, audience string) (string, error)
}

// Token mints a GitHub token scoped to the owner of req's repository. With AgentIdentities, a request that names an agent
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
	if err != nil || agent == "" || !m.AgentIdentities {
		return hostJWT, err
	}
	// hl-agentd isn't told the trust domain, so take it from its own SVID.
	host, err := jwtsvid.ParseInsecure(hostJWT, []string{audience})
	if err != nil {
		return "", fmt.Errorf("read the trust domain from the host's JWT-SVID: %w", err)
	}
	return m.fetchAgentJWT(ctx, host.ID.TrustDomain(), agent, audience)
}

func (m *SPIREMinter) fetchJWT(ctx context.Context, audience string) (string, error) {
	if m.FetchJWT != nil {
		return m.FetchJWT(ctx, audience)
	}
	if m.IDPath == "" {
		return "", errors.New("hl-agentd's own SPIFFE ID path is required")
	}
	svids, err := workloadapi.FetchJWTSVIDs(ctx, jwtsvid.Params{
		Audience: audience,
	}, workloadapi.WithAddr(m.socketAddr()))
	if err != nil {
		return "", fmt.Errorf("get the JWT-SVID of spiffe://<trust domain>%s: %w", m.IDPath, err)
	}
	// All identities from one SPIRE agent are in its own trust domain.
	want, err := spiffeid.FromPath(svids[0].ID.TrustDomain(), m.IDPath)
	if err != nil {
		return "", fmt.Errorf("hl-agentd's own SPIFFE ID path %q: %w", m.IDPath, err)
	}
	for _, svid := range svids {
		if svid.ID == want {
			return svid.Marshal(), nil
		}
	}
	return "", fmt.Errorf("SPIRE returned no JWT-SVID of %s: check that this host has an entry for it", want)
}

// fetchAgentJWT returns the JWT-SVID of spiffe://<trust domain>/agent/<agent>. Any other answer from SPIRE is an error.
func (m *SPIREMinter) fetchAgentJWT(ctx context.Context, trustDomain spiffeid.TrustDomain, agent, audience string) (string, error) {
	want, err := spiffeid.FromSegments(trustDomain, "agent", agent)
	if err != nil {
		return "", fmt.Errorf("SPIFFE ID of agent %q: %w", agent, err)
	}
	svid, err := workloadapi.FetchJWTSVID(ctx, jwtsvid.Params{
		Audience: audience,
		Subject:  want,
	}, workloadapi.WithAddr(m.socketAddr()))
	if status.Code(err) == codes.PermissionDenied {
		return "", fmt.Errorf("SPIRE refused the JWT-SVID of %s: check that the SPIRE server has an entry for it on this host, with the selector systemd:id:user@%d.service: %w", want, os.Getuid(), err)
	}
	if err != nil {
		return "", fmt.Errorf("get the JWT-SVID of %s: check the SPIRE agent's log: %w", want, err)
	}
	if svid.ID != want {
		return "", fmt.Errorf("SPIRE returned the JWT-SVID of %s, want %s", svid.ID, want)
	}
	return svid.Marshal(), nil
}

func (m *SPIREMinter) socketAddr() string {
	sock := m.Socket
	if sock == "" {
		sock = DefaultSPIFFESocket
	}
	if !strings.HasPrefix(sock, "unix://") {
		sock = "unix://" + sock
	}
	return sock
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
