package githubauth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/proto/spiffe/workload"
	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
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

const (
	hostPath = "/host/srv01/agents"
	hostID   = "spiffe://lab.example.com" + hostPath
	claudeID = "spiffe://lab.example.com/agent/claude"
	codexID  = "spiffe://lab.example.com/agent/codex"
)

func testJWT(id, audience string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"ES256","kid":"test","typ":"JWT"}`)) + "." +
		enc(fmt.Appendf(nil, `{"sub":%q,"aud":[%q],"exp":%d}`, id, audience, time.Now().Add(5*time.Minute).Unix())) + "." +
		enc([]byte("not a real signature"))
}

// fakeWorkloadAPI has an entry for each of ids. As SPIRE does, it returns the JWT-SVID that a request names, or all of
// them in order, and refuses a request that matches none.
type fakeWorkloadAPI struct {
	workload.UnimplementedSpiffeWorkloadAPIServer
	ids []string
	// answer replaces the answer to requests that name an ID.
	answer func() (*workload.JWTSVIDResponse, error)
}

func (f *fakeWorkloadAPI) FetchJWTSVID(_ context.Context, req *workload.JWTSVIDRequest) (*workload.JWTSVIDResponse, error) {
	if req.GetSpiffeId() != "" && f.answer != nil {
		return f.answer()
	}
	resp := &workload.JWTSVIDResponse{}
	for _, id := range f.ids {
		if req.GetSpiffeId() == "" || req.GetSpiffeId() == id {
			resp.Svids = append(resp.Svids, &workload.JWTSVID{SpiffeId: id, Svid: testJWT(id, req.GetAudience()[0])})
		}
	}
	if len(resp.Svids) == 0 {
		return nil, status.Error(codes.PermissionDenied, "no identity issued")
	}
	return resp, nil
}

// serve returns the address of f on a Unix socket.
func (f *fakeWorkloadAPI) serve(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "api.sock")
	lis, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	workload.RegisterSpiffeWorkloadAPIServer(srv, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return "unix://" + path
}

// stsMinter returns a minter that uses spire, and a function that returns the JWT-SVID octo-sts got.
func stsMinter(t *testing.T, spire *fakeWorkloadAPI) (*SPIREMinter, func() string) {
	t.Helper()
	var sent string
	return &SPIREMinter{
		Socket: spire.serve(t),
		IDPath: hostPath,
		STSURL: "https://octo-sts.example",
		HTTPClient: &http.Client{Transport: githubtest.Transport(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sent = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			_, _ = io.WriteString(w, `{"token":"ghs_test_token"}`)
		}))},
	}, func() string { return sent }
}

func checkSent(t *testing.T, sent, want string) {
	t.Helper()
	svid, err := jwtsvid.ParseInsecure(sent, []string{DefaultAudience})
	if err != nil {
		t.Fatalf("octo-sts got an invalid JWT-SVID: %v", err)
	}
	if got := svid.ID.String(); got != want {
		t.Errorf("octo-sts got the JWT-SVID of %s, want %s", got, want)
	}
}

func checkRefused(t *testing.T, token string, err error, sent string, want ...string) {
	t.Helper()
	if token != "" || err == nil {
		t.Fatalf("Token() = %q, %v, want no token and an error", token, err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("Token() error = %q, want it to contain %q", err, w)
		}
	}
	if sent != "" {
		t.Errorf("octo-sts got the JWT-SVID %q, want no request", sent)
	}
}

func TestSPIREMinterAgentIdentities(t *testing.T) {
	for _, tc := range []struct {
		name, agent string
		off         bool
		want        string
	}{
		{name: "agent", agent: "claude", want: claudeID},
		{name: "another agent", agent: "codex", want: codexID},
		{name: "host-only identity", want: hostID},
		{name: "option off", agent: "claude", off: true, want: hostID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minter, sent := stsMinter(t, &fakeWorkloadAPI{ids: []string{codexID, claudeID, hostID}})
			minter.AgentIdentities = !tc.off
			if _, err := minter.Token(t.Context(), TokenRequest{Agent: tc.agent, Repo: "example/app", Identity: "agents"}); err != nil {
				t.Fatalf("Token() error = %v", err)
			}
			checkSent(t, sent(), tc.want)
		})
	}
}

func TestSPIREMinterNeverFallsBack(t *testing.T) {
	answer := func(tokens ...string) func() (*workload.JWTSVIDResponse, error) {
		resp := &workload.JWTSVIDResponse{}
		for _, token := range tokens {
			// SPIRE's label is right: only the token's own subject counts.
			resp.Svids = append(resp.Svids, &workload.JWTSVID{SpiffeId: claudeID, Svid: token})
		}
		return func() (*workload.JWTSVIDResponse, error) { return resp, nil }
	}
	fail := func(code codes.Code, msg string) func() (*workload.JWTSVIDResponse, error) {
		return func() (*workload.JWTSVIDResponse, error) { return nil, status.Error(code, msg) }
	}
	for _, tc := range []struct {
		name   string
		answer func() (*workload.JWTSVIDResponse, error)
		want   []string
	}{
		{name: "no entry", want: []string{claudeID, fmt.Sprintf("systemd:id:user@%d.service", os.Getuid()), "no identity issued"}},
		{name: "host's SVID", answer: answer(testJWT(hostID, DefaultAudience)), want: []string{hostID, claudeID}},
		{name: "another agent's SVID", answer: answer(testJWT(codexID, DefaultAudience)), want: []string{codexID, claudeID}},
		{name: "another trust domain", answer: answer(testJWT("spiffe://other.example.com/agent/claude", DefaultAudience)), want: []string{"spiffe://other.example.com/agent/claude", claudeID}},
		{name: "another audience", answer: answer(testJWT(claudeID, "other")), want: []string{claudeID, "audience"}},
		{name: "invalid token", answer: answer("not a JWT"), want: []string{claudeID}},
		{name: "no SVIDs", answer: answer(), want: []string{claudeID}},
		{name: "SPIRE agent down", answer: fail(codes.Unavailable, "attestation failed"), want: []string{claudeID, "SPIRE agent's log", "attestation failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minter, sent := stsMinter(t, &fakeWorkloadAPI{ids: []string{hostID, codexID}, answer: tc.answer})
			minter.AgentIdentities = true
			token, err := minter.Token(t.Context(), TokenRequest{Agent: "claude", Repo: "example/app", Identity: "agents"})
			checkRefused(t, token, err, sent(), tc.want...)
		})
	}
}

func TestSPIREMinterUnknownTrustDomain(t *testing.T) {
	minter, sent := stsMinter(t, &fakeWorkloadAPI{ids: []string{claudeID}})
	minter.AgentIdentities = true
	minter.FetchJWT = func(context.Context, string) (string, error) { return "not a JWT", nil }
	token, err := minter.Token(t.Context(), TokenRequest{Agent: "claude", Repo: "example/app", Identity: "agents"})
	checkRefused(t, token, err, sent(), "trust domain")
}

func TestSPIREMinterBadAgentName(t *testing.T) {
	for _, agent := range []string{"..", "claude/other", "my agent"} {
		t.Run(agent, func(t *testing.T) {
			minter, sent := stsMinter(t, &fakeWorkloadAPI{ids: []string{hostID}})
			minter.AgentIdentities = true
			token, err := minter.Token(t.Context(), TokenRequest{Agent: agent, Repo: "example/app", Identity: "agents"})
			checkRefused(t, token, err, sent(), fmt.Sprintf("agent %q", agent))
		})
	}
}

func TestSPIREMinterOwnIdentity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		path    string
		ids     []string
		wantErr string
	}{
		{name: "only", path: hostPath, ids: []string{hostID}},
		{name: "first", path: hostPath, ids: []string{hostID, claudeID, codexID}},
		{name: "last", path: hostPath, ids: []string{claudeID, codexID, hostID}},
		{name: "missing", path: hostPath, ids: []string{claudeID, "spiffe://lab.example.com/host/srv02/agents"}, wantErr: hostID},
		{name: "no identities", path: hostPath, wantErr: "spiffe://<trust domain>" + hostPath},
		{name: "path not set", ids: []string{hostID}, wantErr: "SPIFFE ID path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			minter, sent := stsMinter(t, &fakeWorkloadAPI{ids: tc.ids})
			minter.IDPath = tc.path

			token, err := minter.Token(t.Context(), TokenRequest{Repo: "example/app", Identity: "agents"})
			if tc.wantErr != "" {
				checkRefused(t, token, err, sent(), tc.wantErr)
				return
			}
			if err != nil {
				t.Fatalf("Token() error = %v", err)
			}
			checkSent(t, sent(), hostID)
		})
	}
}
