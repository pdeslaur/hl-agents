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

func validAgent() *Agent {
	return &Agent{Name: "worker", User: "agents", Home: "/var/lib/hl-agents", Agent: fleet.Agent{
		CLIs:          []fleet.CLI{{Image: "ghcr.io/example/agent:latest"}},
		RateLimits:    []fleet.RateLimit{{Limit: 6, Per: "24h"}},
		DailyAttempts: 2,
	}}
}

func TestRenderChecksAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		init   bundle.Init
		change func(*Agent)
		want   string // part of the error, or "" for a valid agent
	}{
		"valid":           {bundle.Systemd, func(*Agent) {}, ""},
		"no systemd":      {bundle.InitD, func(*Agent) {}, "requires systemd"},
		"no name":         {bundle.Systemd, func(a *Agent) { a.Name = "" }, "name must not be empty"},
		"invalid setting": {bundle.Systemd, func(a *Agent) { a.KeepOpen = "soon" }, `agent "worker": keepOpen`},
	} {
		t.Run(name, func(t *testing.T) {
			a := validAgent()
			tc.change(a)
			b := &bundle.Bundle{Host: "mini01", Scope: "worker"}
			err := a.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: tc.init}}, modules.NewBuilder(b, "worker", map[string]string{}))
			if tc.want == "" {
				if err != nil {
					t.Errorf("Render() err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Render() err = %v, want one with %q", err, tc.want)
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
	if got, want := string(raw), `{"identities":{"agent":{"worker":"user@3000.service"}}}`; got != want {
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
