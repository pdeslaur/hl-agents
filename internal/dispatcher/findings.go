package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/reconcile/githubpaths"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

// defaultMaxOpenIssues is the cap on open managed issues per audited path when
// an agent omits issues.maxOpenIssues.
const defaultMaxOpenIssues = 5

// findingsTimeout bounds the GitHub calls that reconcile findings once a run
// has exited, which can be after the run's context is done.
const findingsTimeout = time.Minute

func (s *Server) findingsReconciler() *githubpaths.FindingsReconciler {
	return &githubpaths.FindingsReconciler{API: s.FindingsAPI}
}

func (s *Server) checkIssuesReady(agentName string, agent fleet.Agent) error {
	if err := agent.CheckIssuesIdentity(); err != nil {
		return fmt.Errorf("agent %q: %w", agentName, err)
	}
	if s.GitHubAuth == nil {
		return fmt.Errorf("agent %q sets issuesIdentity %q but SPIRE GitHub auth is not configured", agentName, agent.IssuesIdentity)
	}
	if s.Config.StateDir == "" {
		return fmt.Errorf("agent %q sets issuesIdentity %q but the fleet has no state directory", agentName, agent.IssuesIdentity)
	}
	return nil
}

func (s *Server) issuesToken(ctx context.Context, agent fleet.Agent, repo string) (string, error) {
	tok, err := s.GitHubAuth.Token(ctx, repo, agent.IssuesIdentity)
	if err != nil {
		return "", fmt.Errorf("mint issuesIdentity token: %w", err)
	}
	return tok, nil
}

// listPriorFindings lists the currently open managed issues for repo and
// auditPath using the agent's host-only issuesIdentity.
func (s *Server) listPriorFindings(ctx context.Context, agentName string, agent fleet.Agent, repo, auditPath string) ([]githubpaths.Finding, error) {
	if err := s.checkIssuesReady(agentName, agent); err != nil {
		return nil, err
	}
	tok, err := s.issuesToken(ctx, agent, repo)
	if err != nil {
		return nil, err
	}
	open, err := s.findingsReconciler().ListOpen(ctx, tok, repo, agentName, auditPath)
	if err != nil {
		return nil, err
	}
	prior := make([]githubpaths.Finding, 0, len(open))
	for _, of := range open {
		prior = append(prior, of.Finding)
	}
	return prior, nil
}

// openFindings creates p's findings folder and writes prior.json into it, or
// returns "" when findings reconciliation is off for p.
func (s *Server) openFindings(p *preparedRun) (string, error) {
	if p.pathWork == nil || p.agent.IssuesIdentity == "" {
		return "", nil
	}
	if err := s.checkIssuesReady(p.record.Agent, p.agent); err != nil {
		return "", err
	}
	root := filepath.Join(s.Config.StateDir, "findings")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(root, p.label+"-")
	if err != nil {
		return "", err
	}
	if err := githubpaths.WritePriorFindings(dir, p.pathWork.Prior); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// finishPathAudit reconciles audit findings (when enabled) and records the
// audited path's tree SHA only after reconciliation succeeds.
func (s *Server) finishPathAudit(ctx context.Context, p *preparedRun, findingsDir, guestToken string) {
	if p.pathWork == nil {
		return
	}
	if findingsDir != "" {
		if err := s.reconcileFindings(ctx, p, findingsDir, guestToken); err != nil {
			clog.FromContext(ctx).Warn("reconcile audit findings failed; not recording tree SHA",
				"agent", p.record.Agent, "repo", p.repo, "path", p.pathWork.Path, "err", err)
			return
		}
	}
	s.recordPathAudit(ctx, p)
}

func (s *Server) reconcileFindings(ctx context.Context, p *preparedRun, dir, guestToken string) error {
	latest, err := githubpaths.ReadFindings(dir)
	if err != nil {
		return err
	}
	if latest == nil {
		return fmt.Errorf("%s was not written", githubpaths.FindingsFileName)
	}
	if findingsContainSecret(latest, guestToken) {
		return errors.New("findings contain the run's GitHub token")
	}

	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), findingsTimeout)
	defer cancel()

	tok, err := s.issuesToken(rctx, p.agent, p.repo)
	if err != nil {
		return err
	}

	maxOpen := defaultMaxOpenIssues
	var labels []string
	if p.agent.Issues != nil {
		if p.agent.Issues.MaxOpenIssues > 0 {
			maxOpen = p.agent.Issues.MaxOpenIssues
		}
		labels = p.agent.Issues.Labels
	}

	res, err := s.findingsReconciler().Reconcile(rctx, githubpaths.ReconcileOptions{
		Token:         tok,
		Repo:          p.repo,
		Identity:      p.record.Agent,
		Path:          p.pathWork.Path,
		Labels:        labels,
		MaxOpenIssues: maxOpen,
	}, latest)
	if err != nil {
		return err
	}
	clog.FromContext(ctx).Info("reconciled audit findings",
		"agent", p.record.Agent, "repo", p.repo, "path", p.pathWork.Path,
		"created", res.Created, "updated", res.Updated, "closed", res.Closed,
		"skipped", res.Skipped, "capped", res.Capped)
	return nil
}

// installationToken matches the GitHub tokens that runs get.
var installationToken = regexp.MustCompile(`ghs_\w{16,}`)

// hasGuestToken reports whether text has a run's GitHub token, or any token
// like it when token is empty: it isn't saved, so it's unknown once hl-agentd
// has restarted.
func hasGuestToken(text, token string) bool {
	if token == "" {
		return installationToken.MatchString(text)
	}
	return strings.Contains(text, token)
}

func findingsContainSecret(list []githubpaths.Finding, secret string) bool {
	for _, f := range list {
		if hasGuestToken(f.Title, secret) || hasGuestToken(f.Body, secret) || hasGuestToken(f.Path, secret) {
			return true
		}
	}
	return false
}
