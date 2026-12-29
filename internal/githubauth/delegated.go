package githubauth

import (
	"context"
	"fmt"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
	delegatedidentityv1 "github.com/spiffe/spire-api-sdk/proto/spire/api/agent/delegatedidentity/v1"
	"github.com/spiffe/spire-api-sdk/proto/spire/api/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// DefaultSPIREAdminSocket is the address of the host SPIRE agent's admin socket.
const DefaultSPIREAdminSocket = "unix:///run/spire/admin/api.sock"

// AgentSVIDs gets the identities of single agents from SPIRE's
// DelegatedIdentity API. It never falls back to the host's own identity.
type AgentSVIDs struct {
	// Socket is a "unix://" address, by default DefaultSPIREAdminSocket.
	Socket string
}

// FetchJWT returns the JWT-SVID of spiffe://<trust domain>/agent/<agent> for
// audience. Any other answer from SPIRE is an error.
func (s *AgentSVIDs) FetchJWT(ctx context.Context, trustDomain spiffeid.TrustDomain, agent, audience string) (string, error) {
	want, err := spiffeid.FromSegments(trustDomain, "agent", agent)
	if err != nil {
		return "", fmt.Errorf("SPIFFE ID of agent %q in trust domain %q: %w", agent, trustDomain.Name(), err)
	}

	sock := s.Socket
	if sock == "" {
		sock = DefaultSPIREAdminSocket
	}
	// One connection per call: a long-lived one can wait out its backoff after
	// the SPIRE agent restarts.
	conn, err := grpc.NewClient(sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return "", fmt.Errorf("SPIRE admin socket %s: %w", sock, err)
	}
	defer conn.Close()

	// SPIRE returns every entry whose selectors are all in the request, so
	// another selector or a PID could match other identities.
	selector := &types.Selector{Type: "hl-agents", Value: "agent:" + agent}
	entry := selector.Type + ":" + selector.Value
	resp, err := delegatedidentityv1.NewDelegatedIdentityClient(conn).FetchJWTSVIDs(ctx, &delegatedidentityv1.FetchJWTSVIDsRequest{
		Audience:  []string{audience},
		Selectors: []*types.Selector{selector},
	})
	switch status.Code(err) {
	case codes.OK:
	case codes.PermissionDenied:
		return "", fmt.Errorf("SPIRE refused the JWT-SVID of %s: check that this host has an entry for it with the selector %s, and that hl-agentd's own SPIFFE ID is in the SPIRE agent's authorized_delegates: %w", want, entry, err)
	case codes.Unavailable:
		return "", fmt.Errorf("get the JWT-SVID of %s: check that the SPIRE agent runs, and that hl-agentd can connect to %s: %w", want, sock, err)
	default:
		return "", fmt.Errorf("get the JWT-SVID of %s from %s: check the SPIRE agent's log: %w", want, sock, err)
	}

	if n := len(resp.GetSvids()); n != 1 {
		return "", fmt.Errorf("SPIRE returned %d JWT-SVIDs for %s, want 1: check that this host has exactly one entry with the selector %s", n, want, entry)
	}
	// Check the token's own subject, because that's what octo-sts trusts, not
	// the ID that SPIRE puts next to it.
	svid, err := jwtsvid.ParseInsecure(resp.GetSvids()[0].GetToken(), []string{audience})
	if err != nil {
		return "", fmt.Errorf("SPIRE returned an invalid JWT-SVID for %s: check the SPIRE agent's log and the host's clock: %w", want, err)
	}
	if svid.ID != want {
		return "", fmt.Errorf("SPIRE returned the JWT-SVID of %s, want %s: check the SPIFFE ID of the entry with the selector %s", svid.ID, want, entry)
	}
	return svid.Marshal(), nil
}
