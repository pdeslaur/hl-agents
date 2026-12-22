package dispatcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/skill"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

func TestDispatchSkills(t *testing.T) {
	stateDir := t.TempDir()
	agent := func(skills skill.Skills) fleet.Agent {
		return fleet.Agent{CLIs: []fleet.CLI{{Image: "img", Command: []string{"claude"}}}, DailyCap: 10, Skills: skills}
	}
	srv := &Server{
		Config: fleet.Config{
			WorkDir:  t.TempDir(),
			StateDir: stateDir,
			Agents: map[string]fleet.Agent{
				"triage": agent(skill.Skills{
					"issue": {"SKILL.md": "v1", "example.md": "An example"},
					"pr":    {"SKILL.md": "Open PRs like this."},
				}),
				"other": agent(skill.Skills{"secret-sauce": {"SKILL.md": "Not for triage."}}),
				"plain": agent(nil),
			},
		},
	}
	// seen maps each mounted guest path to its files as the run saw them.
	var seen map[string]map[string]string
	fr := &fakeRunner{run: func(req runner.RunRequest) {
		seen = map[string]map[string]string{}
		for _, m := range mountsNamed(req, "skill folder") {
			if !m.ReadOnly || m.Relabel != runner.RelabelPrivate {
				t.Errorf("skill mount %+v, want read-only private", m)
			}
			entries, err := os.ReadDir(m.HostPath)
			if err != nil {
				t.Errorf("read skill folder %s: %v", m.HostPath, err)
				continue
			}
			files := map[string]string{}
			for _, e := range entries {
				raw, _ := os.ReadFile(filepath.Join(m.HostPath, e.Name()))
				files[e.Name()] = string(raw)
			}
			seen[m.GuestPath] = files
		}
	}}
	srv.Runner = fr
	ctx := context.Background()

	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "triage"}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen["/root/.claude/skills/issue"]["SKILL.md"] != "v1" ||
		seen["/root/.claude/skills/issue"]["example.md"] != "An example" ||
		seen["/root/.claude/skills/pr"]["SKILL.md"] != "Open PRs like this." {
		t.Errorf("skills seen by the run = %v, want only triage's issue and pr", seen)
	}
	// The run's copy is removed once it's over.
	for _, m := range mountsNamed(fr.lastReq, "skill folder") {
		if _, err := os.Stat(m.HostPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("skill folder %s left after the run: %v", m.HostPath, err)
		}
	}

	// An apply that changes one skill and removes the other reaches the next run.
	srv.UpdateAgents(ctx, map[string]fleet.Agent{"triage": agent(skill.Skills{"issue": {"SKILL.md": "v2"}})})
	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "triage"}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || len(seen["/root/.claude/skills/issue"]) != 1 || seen["/root/.claude/skills/issue"]["SKILL.md"] != "v2" {
		t.Errorf("skills after apply = %v, want only issue v2", seen)
	}

	// Without skills, nothing is mounted.
	srv.UpdateAgents(ctx, map[string]fleet.Agent{"plain": agent(nil), "bad": agent(skill.Skills{"issue": {"notes.md": "x"}})})
	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "plain"}); err != nil {
		t.Fatal(err)
	}
	if skills := mountsNamed(fr.lastReq, "skill folder"); len(skills) != 0 {
		t.Errorf("skills of an agent without any = %v, want none", skills)
	}

	// A skill without SKILL.md is refused before the run.
	if _, err := srv.Dispatch(ctx, DispatchRequest{Agent: "bad"}); !errors.Is(err, errInvalidRequest) {
		t.Errorf("Dispatch() with a skill without SKILL.md = %v, want errInvalidRequest", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(stateDir, "skills")); len(entries) != 0 {
		t.Errorf("skills folder holds %d entries after the runs, want none", len(entries))
	}
}
