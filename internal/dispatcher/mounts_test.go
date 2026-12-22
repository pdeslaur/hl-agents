package dispatcher

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/findings"
	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/question"
	"github.com/pdeslaur/hl-agents/internal/reconcile"
	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/skill"
	"github.com/pdeslaur/hl-agents/internal/usage"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestOAuthMount(t *testing.T) {
	if got := oauthMount(fleet.CLI{}); got != nil {
		t.Errorf("nil OAuth = %+v, want nil", got)
	}
	for _, oa := range []*fleet.OAuthMount{
		{HostPath: "", GuestPath: "/root/.cred"},
		{HostPath: "/host/.cred", GuestPath: ""},
		{HostPath: "", GuestPath: ""},
	} {
		if got := oauthMount(fleet.CLI{OAuth: oa}); got != nil {
			t.Errorf("oauthMount(%+v) = %+v, want nil", oa, got)
		}
	}
	got := oauthMount(fleet.CLI{OAuth: &fleet.OAuthMount{
		HostPath:  "/var/lib//hl-agents/oauth/cred.json/",
		GuestPath: "/root/.claude//.credentials.json/",
	}})
	want := runner.Mount{
		Name:      "sign-in file",
		HostPath:  "/var/lib/hl-agents/oauth/cred.json",
		GuestPath: "/root/.claude/.credentials.json",
		ReadOnly:  true,
		Relabel:   runner.RelabelShared,
	}
	if got == nil || *got != want {
		t.Errorf("oauthMount = %+v, want %+v", got, want)
	}
}

// TestRexNewCommandEquivalence checks the exact Podman -v flags (order, access
// and SELinux labels) and env file for a run with every mount and for a Google
// usage check.
func TestRexNewCommandEquivalence(t *testing.T) {
	stateDir := t.TempDir()
	workDir := filepath.Join(t.TempDir(), "work")

	var newArgs []string
	var envContent string
	recRunner := &runner.RexKrunRunner{
		Exec: func(_ context.Context, _ string, args ...string) ([]byte, int, error) {
			if args[0] == "new" {
				newArgs = slices.Clone(args)
				if i := slices.Index(args, "--env-file"); i >= 0 {
					b, err := os.ReadFile(args[i+1])
					if err != nil {
						t.Fatalf("read env file: %v", err)
					}
					envContent = string(b)
				}
				return []byte(`{"session_id":"session:1","initial_windows":[{"window_id":"w:1","block_ids":["block:1"]}]}`), 0, nil
			}
			return nil, 0, nil
		},
	}

	store, err := question.Open(QuestionsFile(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{
		Config: fleet.Config{
			Network:   "hl-agents",
			ProxyPort: 3128,
			WorkDir:   workDir,
			StateDir:  stateDir,
			Agents: map[string]fleet.Agent{
				"full": {
					CLIs: []fleet.CLI{{
						Image:      "ghcr.io/example/agent-claude:latest",
						Command:    []string{"claude", "-p"},
						OAuth:      &fleet.OAuthMount{HostPath: "/var/lib/hl-agents/oauth/claude.json", GuestPath: "/root/.claude/.credentials.json"},
						UsageLimit: &fleet.UsageLimit{Plan: usage.PlanClaude, MaxPercent: 80},
					}},
					Repos:            []string{"example/app"},
					DailyCap:         10,
					QuestionIdentity: "asker",
					IssuesIdentity:   "auditor",
					Trigger: &fleet.Trigger{
						GitHubIssues: &fleet.GitHubIssuesTrigger{Label: "agent"},
						GitHubPaths:  &fleet.GitHubPathsTrigger{Paths: []string{"internal/*"}},
					},
					Skills: skill.Skills{"issue": {"SKILL.md": "Read the issue."}},
				},
				"google": {
					CLIs: []fleet.CLI{{
						Image:      "ghcr.io/example/agent-agy:latest",
						CLI:        harness.Agy,
						Model:      "gemini-3-pro",
						Command:    []string{"agy", "-p"},
						OAuth:      &fleet.OAuthMount{HostPath: "/var/lib/hl-agents/oauth/agy.json", GuestPath: "/root/.gemini/token"},
						UsageLimit: &fleet.UsageLimit{Plan: usage.PlanGoogle, MaxPercent: 60},
					}},
				},
			},
		},
		Runner:      recRunner,
		GitHubAuth:  identMinter{},
		Questions:   store,
		IssueAPI:    newFakeIssues(),
		FindingsAPI: newFakeFindingsAPI(),
		ToolBinary:  "/opt/hl-agents/bin/hl-agentd",
	}

	ctx := context.Background()
	p, err := srv.prepare(ctx, DispatchRequest{
		Agent:    "full",
		Repo:     "example/app",
		Label:    "issue-1",
		prompt:   "Do the work.",
		issue:    1,
		pathWork: &reconcile.PathWork{Path: "internal/a", TreeSHA: "sha-a"},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	p.cli = fakeFilesCLI{
		CLI: p.cli,
		files: func(harness.Options) (map[string][]byte, error) {
			return map[string][]byte{"/etc/agent/extra.txt": []byte("hi")}, nil
		},
	}
	srv.execute(ctx, p)
	if p.record.Status != "succeeded" {
		t.Fatalf("status = %q, err = %q, want succeeded", p.record.Status, p.record.Error)
	}

	volumes := volumeFlags(newArgs)
	wantSuffixes := []string{
		":/work:Z",
		"/var/lib/hl-agents/oauth/claude.json:/root/.claude/.credentials.json:ro,z",
		":" + usage.GuestDir + ":z",
		":" + question.GuestDir + ":Z",
		":" + findings.GuestDir + ":Z",
		"/opt/hl-agents/bin/hl-agentd:" + question.ToolBinary + ":ro",
		":" + runner.FinishGuestDir + ":Z",
		":/root/.claude/projects:Z",
		":/root/.claude/skills/issue:ro,Z",
		":/etc/agent/extra.txt:ro,Z",
	}
	if len(volumes) != len(wantSuffixes) {
		t.Fatalf("got %d mounts %v, want %d matching %v", len(volumes), volumes, len(wantSuffixes), wantSuffixes)
	}
	for i, want := range wantSuffixes {
		if !strings.HasSuffix(volumes[i], want) {
			t.Errorf("mount[%d] = %q, want suffix %q", i, volumes[i], want)
		}
	}
	for _, envVar := range []string{
		question.EnvVar + "=" + question.GuestFile,
		findings.EnvVar + "=" + findings.GuestFile,
	} {
		if slices.Contains(newArgs, envVar) {
			t.Errorf("expected %q in --env-file rather than argv: %v", envVar, newArgs)
		}
		if !strings.Contains(envContent, envVar+"\n") {
			t.Errorf("env file missing %q: %q", envVar, envContent)
		}
	}

	// Usage check: OAuth and usage mounts only, no env file, --entrypoint "".
	newArgs = nil
	envContent = ""
	_, _ = srv.checkGoogle(ctx, "google", srv.Config.Agents["google"].CLIs[0], []string{"agy", "-p"}, false, true)
	if len(newArgs) == 0 {
		t.Fatal("checkGoogle did not invoke rex new")
	}
	checkVolumes := volumeFlags(newArgs)
	wantCheck := []string{
		"/var/lib/hl-agents/oauth/agy.json:/root/.gemini/token:ro,z",
		":" + usage.GuestDir + ":z",
	}
	if len(checkVolumes) != len(wantCheck) {
		t.Fatalf("usage check got %d mounts %v, want %d", len(checkVolumes), checkVolumes, len(wantCheck))
	}
	for i, want := range wantCheck {
		if !strings.HasSuffix(checkVolumes[i], want) {
			t.Errorf("usage check mount[%d] = %q, want suffix %q", i, checkVolumes[i], want)
		}
	}
	if slices.Contains(newArgs, "--env-file") {
		t.Errorf("usage check unexpectedly set --env-file: %v", newArgs)
	}
	if i := slices.Index(newArgs, "--entrypoint"); i < 0 || newArgs[i+1] != "" {
		t.Errorf("usage check missing --entrypoint \"\": %v", newArgs)
	}
}

func volumeFlags(args []string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-v" {
			out = append(out, args[i+1])
			i++
		}
	}
	return out
}
