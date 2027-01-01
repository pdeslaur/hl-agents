package githubauth

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	delegatedidentityv1 "github.com/spiffe/spire-api-sdk/proto/spire/api/agent/delegatedidentity/v1"
	"github.com/spiffe/spire-api-sdk/proto/spire/api/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var testTrustDomain = spiffeid.RequireTrustDomainFromString("lab.example.com")

// fakeSPIRE answers every request with svids or err, and keeps the last request.
type fakeSPIRE struct {
	delegatedidentityv1.UnimplementedDelegatedIdentityServer
	svids []*types.JWTSVID
	err   error
	got   *delegatedidentityv1.FetchJWTSVIDsRequest
}

func (f *fakeSPIRE) FetchJWTSVIDs(_ context.Context, req *delegatedidentityv1.FetchJWTSVIDsRequest) (*delegatedidentityv1.FetchJWTSVIDsResponse, error) {
	f.got = req
	if f.err != nil {
		return nil, f.err
	}
	return &delegatedidentityv1.FetchJWTSVIDsResponse{Svids: f.svids}, nil
}

// serve returns a client of f on a Unix socket.
func (f *fakeSPIRE) serve(t *testing.T) *AgentSVIDs {
	t.Helper()
	return &AgentSVIDs{Socket: serveSocket(t, func(srv *grpc.Server) {
		delegatedidentityv1.RegisterDelegatedIdentityServer(srv, f)
	})}
}

// serveSocket serves what register adds on a Unix socket, and returns its address.
func serveSocket(t *testing.T, register func(*grpc.Server)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "api.sock")
	lis, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return "unix://" + path
}

func testSVID(id, audience string) *types.JWTSVID {
	parsed := spiffeid.RequireFromString(id)
	expires := time.Now().Add(5 * time.Minute).Unix()
	enc := base64.RawURLEncoding.EncodeToString
	token := enc([]byte(`{"alg":"ES256","kid":"test","typ":"JWT"}`)) + "." +
		enc(fmt.Appendf(nil, `{"sub":%q,"aud":[%q],"exp":%d}`, id, audience, expires)) + "." +
		enc([]byte("not a real signature"))
	return &types.JWTSVID{
		Token:     token,
		Id:        &types.SPIFFEID{TrustDomain: parsed.TrustDomain().Name(), Path: parsed.Path()},
		ExpiresAt: expires,
	}
}

func TestAgentSVIDsFetchJWT(t *testing.T) {
	svid := testSVID("spiffe://lab.example.com/agent/claude", DefaultAudience)
	spire := &fakeSPIRE{svids: []*types.JWTSVID{svid}}

	got, err := spire.serve(t).FetchJWT(t.Context(), testTrustDomain, "claude", DefaultAudience)
	if err != nil {
		t.Fatalf("FetchJWT() error = %v", err)
	}
	if got != svid.Token {
		t.Errorf("FetchJWT() = %q, want %q", got, svid.Token)
	}
	want := &delegatedidentityv1.FetchJWTSVIDsRequest{
		Audience:  []string{DefaultAudience},
		Selectors: []*types.Selector{{Type: "hl-agents", Value: "agent:claude"}},
	}
	if !proto.Equal(spire.got, want) {
		t.Errorf("request = %v, want %v", spire.got, want)
	}
}

func TestAgentSVIDsRefusesOtherAnswers(t *testing.T) {
	claude := testSVID("spiffe://lab.example.com/agent/claude", DefaultAudience)
	codex := testSVID("spiffe://lab.example.com/agent/codex", DefaultAudience)
	mislabeled := testSVID("spiffe://lab.example.com/agent/codex", DefaultAudience)
	mislabeled.Id = claude.Id

	const selector = "hl-agents:agent:claude"
	for _, tc := range []struct {
		name  string
		svids []*types.JWTSVID
		err   error
		want  []string
	}{
		{name: "another agent", svids: []*types.JWTSVID{codex}, want: []string{"/agent/codex", selector}},
		{name: "the host", svids: []*types.JWTSVID{testSVID("spiffe://lab.example.com/host/srv01/agents", DefaultAudience)}, want: []string{"/host/srv01/agents", selector}},
		{name: "another trust domain", svids: []*types.JWTSVID{testSVID("spiffe://other.example.com/agent/claude", DefaultAudience)}, want: []string{"spiffe://other.example.com/agent/claude", selector}},
		{name: "token of another agent under the right ID", svids: []*types.JWTSVID{mislabeled}, want: []string{"/agent/codex", selector}},
		{name: "another audience", svids: []*types.JWTSVID{testSVID("spiffe://lab.example.com/agent/claude", "other")}, want: []string{"invalid JWT-SVID", "audience"}},
		{name: "no token", svids: []*types.JWTSVID{{Id: claude.Id}}, want: []string{"invalid JWT-SVID"}},
		{name: "two", svids: []*types.JWTSVID{claude, codex}, want: []string{"2 JWT-SVIDs", selector}},
		{name: "none", want: []string{"0 JWT-SVIDs", selector}},
		{name: "permission denied", err: status.Error(codes.PermissionDenied, "no identity issued"), want: []string{selector, "authorized_delegates", "no identity issued"}},
		{name: "unavailable", err: status.Error(codes.Unavailable, "attestation failed"), want: []string{"SPIRE agent runs", "attestation failed"}},
		{name: "another error", err: status.Error(codes.Internal, "broken"), want: []string{"SPIRE agent's log", "broken"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spire := &fakeSPIRE{svids: tc.svids, err: tc.err}
			got, err := spire.serve(t).FetchJWT(t.Context(), testTrustDomain, "claude", DefaultAudience)
			checkRefused(t, got, err, tc.want...)
		})
	}
}

func TestAgentSVIDsMissingSocket(t *testing.T) {
	sock := "unix://" + filepath.Join(t.TempDir(), "api.sock")
	got, err := (&AgentSVIDs{Socket: sock}).FetchJWT(t.Context(), testTrustDomain, "claude", DefaultAudience)
	checkRefused(t, got, err, "SPIRE agent runs", sock)
}

func TestAgentSVIDsBadID(t *testing.T) {
	for _, tc := range []struct {
		name        string
		trustDomain spiffeid.TrustDomain
		agent       string
	}{
		{name: "no name", trustDomain: testTrustDomain},
		{name: "parent folder", trustDomain: testTrustDomain, agent: ".."},
		{name: "slash", trustDomain: testTrustDomain, agent: "claude/other"},
		{name: "space", trustDomain: testTrustDomain, agent: "my agent"},
		{name: "no trust domain", agent: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spire := &fakeSPIRE{}
			got, err := spire.serve(t).FetchJWT(t.Context(), tc.trustDomain, tc.agent, DefaultAudience)
			checkRefused(t, got, err, fmt.Sprintf("agent %q", tc.agent))
			if spire.got != nil {
				t.Errorf("SPIRE got the request %v, want none", spire.got)
			}
		})
	}
}

func checkRefused(t *testing.T, got string, err error, want ...string) {
	t.Helper()
	if got != "" {
		t.Errorf("FetchJWT() = %q, want no JWT-SVID", got)
	}
	if err == nil {
		t.Fatal("FetchJWT() error = nil, want an error")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("FetchJWT() error = %q, want it to contain %q", err, w)
		}
	}
}
