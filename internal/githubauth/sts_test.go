package githubauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
	"github.com/spiffe/spire-api-sdk/proto/spire/api/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

func TestSPIREMinterToken(t *testing.T) {
	var gotPath, gotAuth, gotScope, gotIdentity string
	client := &http.Client{
		Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotScope = r.URL.Query().Get("scope")
			gotIdentity = r.URL.Query().Get("identity")
			_, _ = io.WriteString(w, `{"token":"ghs_test_token"}`)
		})),
	}

	var gotAudience string
	minter := &SPIREMinter{
		STSURL:     "https://octo-sts.example",
		HTTPClient: client,
		FetchJWT: func(_ context.Context, audience string) (string, error) {
			gotAudience = audience
			return "eyJ.fake.svid", nil
		},
	}

	tok, err := minter.Token(context.Background(), TokenRequest{Agent: "claude", Repo: "pdeslaur/hl-agents", Identity: "hl-agents"})
	if err != nil {
		t.Fatalf("Token() error = %v", err)
	}
	if tok != "ghs_test_token" {
		t.Fatalf("Token() = %q, want ghs_test_token", tok)
	}
	if gotPath != "/sts/exchange" {
		t.Errorf("path = %q, want /sts/exchange", gotPath)
	}
	if gotAudience != DefaultAudience {
		t.Errorf("audience = %q, want %q", gotAudience, DefaultAudience)
	}
	if gotAuth != "Bearer eyJ.fake.svid" {
		t.Errorf("Authorization = %q, want Bearer eyJ.fake.svid", gotAuth)
	}
	if gotScope != "pdeslaur" {
		t.Errorf("scope = %q, want pdeslaur", gotScope)
	}
	if gotIdentity != "hl-agents" {
		t.Errorf("identity = %q, want hl-agents", gotIdentity)
	}
}

func TestSPIREMinterErrors(t *testing.T) {
	t.Run("invalid repo", func(t *testing.T) {
		m := &SPIREMinter{}
		if _, err := m.Token(context.Background(), TokenRequest{Repo: "not-a-repo", Identity: "hl-agents"}); err == nil {
			t.Fatal("expected error for invalid repo")
		}
	})

	t.Run("empty identity", func(t *testing.T) {
		m := &SPIREMinter{}
		if _, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: ""}); err == nil {
			t.Fatal("expected error for empty identity")
		}
	})

	t.Run("svid fetch error", func(t *testing.T) {
		m := &SPIREMinter{
			FetchJWT: func(context.Context, string) (string, error) {
				return "", errors.New("socket unavailable")
			},
		}
		_, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: "hl-agents"})
		if err == nil || !strings.Contains(err.Error(), "socket unavailable") {
			t.Fatalf("expected svid error, got %v", err)
		}
	})

	t.Run("non-200 exchange", func(t *testing.T) {
		m := &SPIREMinter{
			STSURL: "https://octo-sts.example",
			HTTPClient: &http.Client{
				Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, "policy rejected")
				})),
			},
			FetchJWT: func(context.Context, string) (string, error) {
				return "jwt", nil
			},
		}
		_, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: "hl-agents"})
		if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "policy rejected") {
			t.Fatalf("expected 403 error, got %v", err)
		}
	})

	t.Run("empty token in response", func(t *testing.T) {
		m := &SPIREMinter{
			STSURL: "https://octo-sts.example",
			HTTPClient: &http.Client{
				Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, `{}`)
				})),
			},
			FetchJWT: func(context.Context, string) (string, error) {
				return "jwt", nil
			},
		}
		if _, err := m.Token(context.Background(), TokenRequest{Repo: "pdeslaur/hl-agents", Identity: "hl-agents"}); err == nil {
			t.Fatal("expected error for empty token")
		}
	})
}

// stsMinter returns a minter with the host's identity, and a function that returns the JWT-SVID octo-sts got.
func stsMinter(agents *AgentSVIDs, hostJWT string) (*SPIREMinter, func() string) {
	var sent string
	return &SPIREMinter{
		STSURL: "https://octo-sts.example",
		HTTPClient: &http.Client{Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sent = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			_, _ = io.WriteString(w, `{"token":"ghs_test_token"}`)
		}))},
		AgentSVIDs: agents,
		FetchJWT:   func(context.Context, string) (string, error) { return hostJWT, nil },
	}, func() string { return sent }
}

func TestSPIREMinterAgentIdentities(t *testing.T) {
	host := testSVID("spiffe://lab.example.com/host/srv01/agents", DefaultAudience).Token
	claude := testSVID("spiffe://lab.example.com/agent/claude", DefaultAudience)
	for _, tc := range []struct {
		name, agent, want string
	}{
		{name: "agent", agent: "claude", want: claude.Token},
		{name: "host-only identity", want: host},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spire := &fakeSPIRE{svids: []*types.JWTSVID{claude}}
			minter, sent := stsMinter(spire.serve(t), host)
			if _, err := minter.Token(t.Context(), TokenRequest{Agent: tc.agent, Repo: "example/app", Identity: "agents"}); err != nil {
				t.Fatalf("Token() error = %v", err)
			}
			if got := sent(); got != tc.want {
				t.Errorf("octo-sts got the JWT-SVID %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSPIREMinterNeverFallsBack(t *testing.T) {
	host := testSVID("spiffe://lab.example.com/host/srv01/agents", DefaultAudience)
	for _, tc := range []struct {
		name    string
		spire   *fakeSPIRE
		hostJWT string
		want    string
	}{
		{name: "refused", spire: &fakeSPIRE{err: status.Error(codes.PermissionDenied, "no identity issued")}, hostJWT: host.Token, want: "no identity issued"},
		{name: "host's SVID", spire: &fakeSPIRE{svids: []*types.JWTSVID{host}}, hostJWT: host.Token, want: "/host/srv01/agents"},
		{name: "no trust domain", spire: &fakeSPIRE{}, hostJWT: "not a JWT", want: "trust domain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minter, sent := stsMinter(tc.spire.serve(t), tc.hostJWT)
			token, err := minter.Token(t.Context(), TokenRequest{Agent: "claude", Repo: "example/app", Identity: "agents"})
			if token != "" || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Token() = %q, %v, want no token and an error with %q", token, err, tc.want)
			}
			if got := sent(); got != "" {
				t.Errorf("octo-sts got the JWT-SVID %q, want no request", got)
			}
		})
	}
}

// fakeWorkloadAPI answers every request with the JWT-SVIDs of ids, in order, or refuses it when there are none, as SPIRE does.
type fakeWorkloadAPI struct {
	workload.UnimplementedSpiffeWorkloadAPIServer
	ids []string
}

func (f *fakeWorkloadAPI) FetchJWTSVID(_ context.Context, req *workload.JWTSVIDRequest) (*workload.JWTSVIDResponse, error) {
	if len(f.ids) == 0 {
		return nil, status.Error(codes.PermissionDenied, "no identity issued")
	}
	resp := &workload.JWTSVIDResponse{}
	for _, id := range f.ids {
		resp.Svids = append(resp.Svids, &workload.JWTSVID{SpiffeId: id, Svid: testSVID(id, req.GetAudience()[0]).Token})
	}
	return resp, nil
}

func TestSPIREMinterOwnIdentity(t *testing.T) {
	const (
		path   = "/host/srv01/agents"
		own    = "spiffe://lab.example.com" + path
		claude = "spiffe://lab.example.com/agent/claude"
		codex  = "spiffe://lab.example.com/agent/codex"
	)
	for _, tc := range []struct {
		name    string
		path    string
		ids     []string
		wantErr string
	}{
		{name: "only", path: path, ids: []string{own}},
		{name: "first", path: path, ids: []string{own, claude, codex}},
		{name: "last", path: path, ids: []string{claude, codex, own}},
		{name: "missing", path: path, ids: []string{claude, "spiffe://lab.example.com/host/srv02/agents"}, wantErr: own},
		{name: "no identities", path: path, wantErr: "spiffe://<trust domain>" + path},
		{name: "path not set", ids: []string{own}, wantErr: "SPIFFE ID path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minter, sent := stsMinter(nil, "")
			minter.FetchJWT = nil
			minter.IDPath = tc.path
			minter.Socket = serveSocket(t, func(srv *grpc.Server) {
				workload.RegisterSpiffeWorkloadAPIServer(srv, &fakeWorkloadAPI{ids: tc.ids})
			})

			_, err := minter.Token(t.Context(), TokenRequest{Repo: "example/app", Identity: "agents"})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("Token() error = %v, want it to contain %q", err, tc.wantErr)
				}
				if got := sent(); got != "" {
					t.Errorf("octo-sts got the JWT-SVID %q, want no request", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Token() error = %v", err)
			}
			svid, err := jwtsvid.ParseInsecure(sent(), []string{DefaultAudience})
			if err != nil {
				t.Fatalf("octo-sts got an invalid JWT-SVID: %v", err)
			}
			if got := svid.ID.String(); got != own {
				t.Errorf("octo-sts got the JWT-SVID of %s, want %s", got, own)
			}
		})
	}
}
