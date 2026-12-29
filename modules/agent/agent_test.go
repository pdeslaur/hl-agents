package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"github.com/pdeslaur/hl"
	agents "github.com/pdeslaur/hl-agents"
	"github.com/pdeslaur/hl-agents/modules/fleet"
	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
	"github.com/pdeslaur/hl/modules/moduletest"
)

func TestRender(t *testing.T) {
	a := &Agent{
		Name: "issue-worker",
		Host: "mini01",
		User: "agents",
		Home: "/var/lib/hl-agents",
		Agent: fleet.Agent{
			CLIs: []fleet.CLI{{
				Image:   "ghcr.io/pdeslaur/agent-claude:latest",
				Command: []string{"--permission-mode", "auto"},
			}},
			Repos:         []string{"pdeslaur/hl-agents"},
			TTL:           "30m",
			RateLimits:    []fleet.RateLimit{{Limit: 6, Per: "24h"}},
			DailyAttempts: 2,
			KeepOpen:      "10m",
			STSIdentity:   "hl-agents-issue-worker",
			Reconciler:    &fleet.Reconciler{GitHubIssues: &fleet.GitHubIssuesReconciler{Label: "agent"}},
			Prompt:        "Work on #{{.Issue.Number}} in {{.Repo}}",
		},
	}

	b := &bundle.Bundle{Host: "mini01", Scope: "issue-worker"}
	bld := modules.NewBuilder(b, "issue-worker", map[string]string{})
	h := modules.Host{Name: "mini01", Platform: bundle.Platform{Arch: "amd64", Init: bundle.Systemd}}
	if err := a.Render(h, bld); err != nil {
		t.Fatal(err)
	}
	if err := bld.Err(); err != nil {
		t.Fatal(err)
	}
	if len(b.Units) != 0 || len(b.Users) != 0 || len(b.Dirs) != 0 {
		t.Errorf("unexpected host-level resources: units=%d users=%d dirs=%d", len(b.Units), len(b.Users), len(b.Dirs))
	}
	if len(b.Files) != 1 {
		t.Fatalf("files = %d, want 1", len(b.Files))
	}
	f := b.Files[0]
	if f.Path != "/var/lib/hl-agents/config/agents/issue-worker.json" {
		t.Errorf("path = %q", f.Path)
	}
	if f.Owner != "agents:agents" || f.Mode != 0o644 {
		t.Errorf("owner/mode = %s/%o", f.Owner, f.Mode)
	}
	wantTrigger := []string{"systemctl", "--user", "-M", "agents@", "reload", "hl-agentd.service"}
	if !slices.Equal(f.Trigger, wantTrigger) {
		t.Errorf("trigger = %v, want %v", f.Trigger, wantTrigger)
	}
	var got fleet.Agent
	if err := json.Unmarshal([]byte(f.Parts[0].Text), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.CLIs) != 1 || got.CLIs[0].Image != a.CLIs[0].Image || !slices.Equal(got.RateLimits, a.RateLimits) || got.Reconciler == nil || got.KeepOpen != "10m" {
		t.Errorf("unmarshaled = %+v", got)
	}
}

func TestRenderRejectsInvalidPromptAndInit(t *testing.T) {
	a := &Agent{
		Name:  "bad",
		User:  "agents",
		Home:  "/var/lib/hl-agents",
		Agent: fleet.Agent{Prompt: "{{.Unclosed"},
	}
	b := &bundle.Bundle{Host: "mini01", Scope: "bad"}
	err := a.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, modules.NewBuilder(b, "bad", map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "invalid prompt template") {
		t.Errorf("err = %v, want invalid prompt template", err)
	}

	a.Prompt = ""
	err = a.Render(modules.Host{Name: "kvm01", Platform: bundle.Platform{Init: bundle.InitD}}, modules.NewBuilder(b, "bad", map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "requires systemd") {
		t.Errorf("err = %v, want requires systemd", err)
	}
}

func TestRenderChecksKeepOpen(t *testing.T) {
	a := &Agent{Name: "worker", User: "agents", Home: "/var/lib/hl-agents", Agent: fleet.Agent{
		CLIs:     []fleet.CLI{{Image: "ghcr.io/example/agent:latest"}},
		KeepOpen: "soon",
	}}
	b := &bundle.Bundle{Host: "mini01", Scope: "worker"}
	err := a.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, modules.NewBuilder(b, "worker", map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "keepOpen") {
		t.Errorf("Render() err = %v, want one about keepOpen", err)
	}
}

func TestRenderChecksSettings(t *testing.T) {
	clis := []fleet.CLI{{Image: "ghcr.io/example/agent:latest"}}
	for name, tc := range map[string]struct {
		agent fleet.Agent
		want  string
	}{
		"prompt":           {fleet.Agent{CLIs: clis, Prompt: "{{.Unclosed"}, `agent "worker" invalid prompt template: template: prompt:1: unclosed action`},
		"questionIdentity": {fleet.Agent{CLIs: clis, QuestionIdentity: "questions"}, `agent "worker": questionIdentity needs a githubIssues reconciler`},
		"issuesIdentity":   {fleet.Agent{CLIs: clis, IssuesIdentity: "audit-issues"}, `agent "worker": issuesIdentity needs a githubPaths reconciler`},
		"checksIdentity":   {fleet.Agent{CLIs: clis, ChecksIdentity: "checks"}, `agent "worker": checksIdentity needs a githubReviews reconciler`},
		"reconciler":       {fleet.Agent{CLIs: clis, Reconciler: &fleet.Reconciler{}}, `agent "worker": reconciler must set one of githubIssues, githubPaths, githubPRs, or githubReviews`},
		"clis":             {fleet.Agent{}, `agent "worker": clis must have at least one entry`},
		"skills":           {fleet.Agent{CLIs: clis, Skills: map[string]map[string]string{"issue": {}}}, `agent "worker": skill "issue" has no SKILL.md`},
		"memory":           {fleet.Agent{CLIs: clis, Memory: "128m"}, `agent "worker": memory "128m" is less than 256m`},
	} {
		t.Run(name, func(t *testing.T) {
			a := &Agent{Name: "worker", User: "agents", Home: "/var/lib/hl-agents", Agent: tc.agent}
			b := &bundle.Bundle{Host: "mini01", Scope: "worker"}
			err := a.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, modules.NewBuilder(b, "worker", map[string]string{}))
			if err == nil || err.Error() != tc.want {
				t.Errorf("Render() err = %v, want %s", err, tc.want)
			}
		})
	}
}

// schemaModule returns a CUE module with an agent of a fleet and one applied on its own.
func schemaModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pkg := filepath.Join(dir, "cue.mod", "pkg", "github.com", "pdeslaur")
	if err := os.CopyFS(filepath.Join(pkg, "hl"), hl.CUE); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(pkg, "hl-agents"), agents.CUE); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"cue.mod/module.cue": `module: "example.com/test"
language: version: "v0.17.0"
`,
		"test.cue": `package test

import (
	"github.com/pdeslaur/hl-agents/modules/agent"
	"github.com/pdeslaur/hl-agents/modules/fleet"
)

#Fleet: fleet.#Agent
#Alone: agent.#Agent & {name: "worker", host: "srv01"}
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSchemaExportsIdentity(t *testing.T) {
	def := moduletest.Definition(t, schemaModule(t), "#Alone")
	raw, err := def.LookupPath(cue.ParsePath("#exports.spiffe")).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"delegated":{"agent":{"worker":{}}}}`; got != want {
		t.Errorf("#exports.spiffe = %s, want %s", got, want)
	}
}

// TestSchemaChecksCLIs validates and decodes agents like hl check does.
func TestSchemaChecksCLIs(t *testing.T) {
	dir := schemaModule(t)

	const entry = `{image: "ghcr.io/example/agent:latest"}`
	for _, kind := range []struct {
		def    string
		decode func(raw []byte) error
	}{
		{"#Fleet", func(raw []byte) error { return modules.Strict(raw, new(fleet.Agent)) }},
		{"#Alone", func(raw []byte) error { return modules.Strict(raw, new(Agent)) }},
	} {
		def := moduletest.Definition(t, dir, kind.def)
		for name, tc := range map[string]struct {
			config string
			valid  bool
		}{
			"one entry":               {`{clis: [` + entry + `]}`, true},
			"no clis":                 {`{}`, false},
			"empty clis":              {`{clis: []}`, false},
			"two entries":             {`{clis: [` + entry + `, ` + entry + `]}`, true},
			"agent field in an entry": {`{clis: [{image: "ghcr.io/example/agent:latest", ttl: "1h"}]}`, false},
			"cli on agent":            {`{cli: "claude", clis: [` + entry + `]}`, false},
			"model on agent":          {`{model: "opus", clis: [` + entry + `]}`, false},
			"image on agent":          {`{image: "ghcr.io/example/agent:latest", clis: [` + entry + `]}`, false},
			"command on agent":        {`{command: ["claude"], clis: [` + entry + `]}`, false},
			"oauth on agent":          {`{oauth: {hostPath: "/a", guestPath: "/b"}, clis: [` + entry + `]}`, false},
			"usageLimit on agent":     {`{usageLimit: {plan: "claude", maxPercent: 60}, clis: [` + entry + `]}`, false},
			"transcriptPath on agent": {`{transcriptPath: "/a", clis: [` + entry + `]}`, false},
			"keepOpen as a time":      {`{keepOpen: "10m", clis: [` + entry + `]}`, true},
			"keepOpen true":           {`{keepOpen: true, clis: [` + entry + `]}`, false},
			"keepOpen false":          {`{keepOpen: false, clis: [` + entry + `]}`, false},
			"closeAfter":              {`{closeAfter: "10m", clis: [` + entry + `]}`, false},
		} {
			t.Run(kind.def+"/"+name, func(t *testing.T) {
				var fields map[string]any
				err := def.Unify(def.Context().CompileString(tc.config)).Decode(&fields)
				if err == nil {
					delete(fields, "module") // hl reads it itself
					var raw []byte
					if raw, err = json.Marshal(fields); err == nil {
						err = kind.decode(raw)
					}
				}
				if (err == nil) != tc.valid {
					t.Errorf("%s: err = %v, want valid = %t", tc.config, err, tc.valid)
				}
			})
		}
	}
}
