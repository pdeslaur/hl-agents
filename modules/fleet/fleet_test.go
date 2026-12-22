package fleet

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
	"github.com/pdeslaur/hl/modules/moduletest"
)

func TestRender(t *testing.T) {
	var bnd bundle.Bundle
	b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
	f := &Fleet{
		User:       "agents",
		UID:        3000,
		Home:       "/var/lib/hl-agents",
		Network:    "hl-agents",
		ProxyPort:  3128,
		ProxyImage: "ghcr.io/pdeslaur/hl-agents/proxy:latest",
		Tailscale:  true,
		Rex: bundle.Artifact{
			URL:     "https://example.com/rex.tar.gz",
			SHA256:  strings.Repeat("a", 64),
			Extract: "rex",
		},
		TranscriptRetentionDays: 30,
		Agents: map[string]Agent{
			"homelab-sweeper": {
				CLIs: []CLI{{
					Image:   "ghcr.io/pdeslaur/agent-claude:latest",
					Command: []string{"claude"},
					OAuth: &OAuthMount{
						HostPath:  "/var/lib/hl-agents/oauth/claude/.credentials.json",
						GuestPath: "/root/.claude/.credentials.json",
					},
				}},
				Repos:    []string{"pdeslaur/homelab"},
				TTL:      "30m",
				DailyCap: 5,
				KeepOpen: "2m",
			},
		},
	}

	host := modules.Host{
		Name: "mini01",
		Platform: bundle.Platform{
			Arch:     "amd64",
			Init:     bundle.Systemd,
			Packages: bundle.Transactional,
			LSM:      bundle.SELinux,
		},
	}

	if err := f.Render(host, b); err != nil {
		t.Fatalf("Render: %v", err)
	}

	if len(bnd.Packages) != 3 || bnd.Packages[0] != "podman" || bnd.Packages[1] != "crun-krun" || bnd.Packages[2] != "git-core" {
		t.Errorf("packages = %v, want [podman crun-krun git-core]", bnd.Packages)
	}
	if len(bnd.Users) != 1 || bnd.Users[0].Name != "agents" || !bnd.Users[0].Linger {
		t.Errorf("users = %+v", bnd.Users)
	}
	wantUnits := []string{
		"hl-agents-network.service",
		"hl-agents-egress-network.service",
		"hl-agents-proxy.service",
		"rex-server.service",
		"hl-agentd.service",
	}
	if len(bnd.Units) != len(wantUnits) {
		t.Fatalf("units = %+v, want %v", bnd.Units, wantUnits)
	}
	for i, want := range wantUnits {
		if bnd.Units[i].Name != want {
			t.Errorf("unit[%d] = %q, want %q", i, bnd.Units[i].Name, want)
		}
	}

	var foundTranscripts bool
	for _, d := range bnd.Dirs {
		if d.Path == "/var/lib/hl-agents/state/transcripts" {
			foundTranscripts = true
			if d.Mode != 0o700 || d.Owner != "agents:agents" {
				t.Errorf("transcripts dir = %+v, want agents:agents 0700", d)
			}
		}
	}
	if !foundTranscripts {
		t.Errorf("no transcripts dir in %+v", bnd.Dirs)
	}

	var foundCfg, foundNet, foundProxy bool
	for _, file := range bnd.Files {
		switch file.Path {
		case "/var/lib/hl-agents/config/fleet.json":
			foundCfg = true
			var cfg Config
			if err := json.Unmarshal([]byte(file.Parts[0].Text), &cfg); err != nil {
				t.Fatalf("unmarshal fleet.json: %v", err)
			}
			if cfg.Host != "mini01" || cfg.ProxyPort != 3128 || cfg.StateDir != "/var/lib/hl-agents/state" {
				t.Errorf("cfg = %+v", cfg)
			}
			if cfg.TranscriptRetentionDays != 30 {
				t.Errorf("transcriptRetentionDays = %d, want 30", cfg.TranscriptRetentionDays)
			}
			if _, ok := cfg.Agents["homelab-sweeper"]; !ok {
				t.Errorf("missing homelab-sweeper in %+v", cfg.Agents)
			}
		case "/var/lib/hl-agents/.config/containers/systemd/hl-agents.network":
			foundNet = true
			if !strings.Contains(file.Parts[0].Text, "Internal=true") {
				t.Errorf("expected Internal=true in hl-agents.network: %s", file.Parts[0].Text)
			}
		case "/var/lib/hl-agents/.config/systemd/user/rex-server.service":
			if !strings.Contains(file.Parts[0].Text, "--tailscale --tailscale-hostname mini01-agents") {
				t.Errorf("expected tailscale flags in rex-server.service: %s", file.Parts[0].Text)
			}
		case "/var/lib/hl-agents/.config/containers/systemd/hl-agents-proxy.container":
			foundProxy = true
			if !strings.Contains(file.Parts[0].Text, "Image=ghcr.io/pdeslaur/hl-agents/proxy:latest") {
				t.Errorf("unexpected proxy container: %s", file.Parts[0].Text)
			}
			if !strings.Contains(file.Parts[0].Text, "Volume=/var/lib/hl-agents/config:/config:ro,Z\n") {
				t.Errorf("expected config/ mounted read-only at /config in proxy container: %s", file.Parts[0].Text)
			}
			if strings.Contains(file.Parts[0].Text, ":/config/fleet.json") {
				t.Errorf("proxy container still mounts fleet.json on its own: %s", file.Parts[0].Text)
			}
			if !strings.Contains(file.Parts[0].Text, "Environment=FLEET_CONFIG=/config/fleet.json\n") {
				t.Errorf("expected FLEET_CONFIG=/config/fleet.json in proxy container: %s", file.Parts[0].Text)
			}
		}
	}
	if !foundCfg || !foundNet || !foundProxy {
		t.Errorf("missing rendered files: cfg=%v net=%v proxy=%v", foundCfg, foundNet, foundProxy)
	}

	wantModes := map[string]uint32{
		"/var/lib/hl-agents/config":        0o755,
		"/var/lib/hl-agents/config/agents": 0o755,
	}
	for _, d := range bnd.Dirs {
		if want, ok := wantModes[d.Path]; ok {
			if uint32(d.Mode) != want {
				t.Errorf("dir %s mode = %o, want %o", d.Path, d.Mode, want)
			}
			delete(wantModes, d.Path)
		}
	}
	for p := range wantModes {
		t.Errorf("missing dir %s", p)
	}
}

func TestRenderRejectsNonSystemd(t *testing.T) {
	var bnd bundle.Bundle
	b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
	f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents"}
	err := f.Render(modules.Host{Name: "kvm01", Platform: bundle.Platform{Init: bundle.InitD}}, b)
	if err == nil {
		t.Fatal("expected error for non-systemd host")
	}
}

func TestRenderEmbeddedBins(t *testing.T) {
	gzipBytes := func(s string) []byte {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		_, _ = gw.Write([]byte(s))
		_ = gw.Close()
		return buf.Bytes()
	}

	hl.RegisterAgentBins(fstest.MapFS{
		"bin/hl-agentd-linux-amd64.gz":   {Data: gzipBytes("agentd-bin")},
		"bin/hl-agentctl-linux-amd64.gz": {Data: gzipBytes("agentctl-bin")},
	})

	var bnd bundle.Bundle
	b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
	f := &Fleet{
		User:       "agents",
		UID:        3000,
		Home:       "/var/lib/hl-agents",
		Network:    "hl-agents",
		ProxyPort:  3128,
		ProxyImage: "ghcr.io/pdeslaur/hl-agents/proxy:latest",
		Rex:        bundle.Artifact{URL: "https://example.com/rex.tar.gz", SHA256: strings.Repeat("a", 64), Extract: "rex"},
	}
	host := modules.Host{
		Name:     "mini01",
		Platform: bundle.Platform{Arch: "amd64", Init: bundle.Systemd},
	}
	if err := f.Render(host, b); err != nil {
		t.Fatalf("Render: %v", err)
	}

	var gotAgentd, gotCtl string
	for _, file := range bnd.Files {
		switch file.Path {
		case "/var/lib/hl-agents/bin/hl-agentd":
			gotAgentd = string(file.Parts[0].Data)
		case "/var/lib/hl-agents/bin/hl-agentctl":
			gotCtl = string(file.Parts[0].Data)
		}
	}
	if gotAgentd != "agentd-bin" || gotCtl != "agentctl-bin" {
		t.Fatalf("embedded bins = (%q, %q), want (agentd-bin, agentctl-bin)", gotAgentd, gotCtl)
	}
}

func TestRenderSPIFFE(t *testing.T) {
	f := &Fleet{
		User:       "agents",
		UID:        3000,
		Home:       "/var/lib/hl-agents",
		Network:    "hl-agents",
		ProxyPort:  3128,
		ProxyImage: "ghcr.io/pdeslaur/hl-agents/proxy:latest",
		SPIFFE:     true,
		Rex:        bundle.Artifact{URL: "https://example.com/rex.tar.gz", SHA256: strings.Repeat("a", 64), Extract: "rex"},
	}
	if !f.Needs().SPIFFE {
		t.Fatal("Needs().SPIFFE = false, want true")
	}

	var bnd bundle.Bundle
	b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
	host := modules.Host{
		Name:     "mini01",
		Platform: bundle.Platform{Arch: "amd64", Init: bundle.Systemd},
	}
	if err := f.Render(host, b); err != nil {
		t.Fatalf("Render: %v", err)
	}

	var found bool
	for _, file := range bnd.Files {
		if file.Path == "/var/lib/hl-agents/.config/systemd/user/hl-agentd.service" {
			found = true
			if !strings.Contains(file.Parts[0].Text, "Environment=SPIFFE_ENDPOINT_SOCKET=unix:///run/spire/agent/public/api.sock") {
				t.Errorf("expected SPIFFE_ENDPOINT_SOCKET in hl-agentd.service:\n%s", file.Parts[0].Text)
			}
			if !strings.Contains(file.Parts[0].Text, "\nKillMode=mixed\n") {
				t.Errorf("hl-agentd.service doesn't let hl-agentd stop its own commands:\n%s", file.Parts[0].Text)
			}
		}
	}
	if !found {
		t.Fatal("hl-agentd.service not rendered")
	}
}

func TestRenderRejectsInvalidPromptTemplate(t *testing.T) {
	var bnd bundle.Bundle
	b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
	f := &Fleet{
		User: "agents",
		UID:  3000,
		Home: "/var/lib/hl-agents",
		Agents: map[string]Agent{
			"broken": {
				CLIs:   []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}},
				Prompt: "Hello {{.Issue.Title",
			},
		},
	}
	err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
	if err == nil || !strings.Contains(err.Error(), "invalid prompt template") {
		t.Fatalf("expected invalid prompt template error, got %v", err)
	}
}

func TestRenderReportsFirstInvalidSetting(t *testing.T) {
	a := Agent{
		Prompt:           "{{.Unclosed",
		STSIdentity:      "agents",
		QuestionIdentity: "agents",
		IssuesIdentity:   "agents",
		Trigger:          &Trigger{},
		Skills:           map[string]map[string]string{"issue": {}},
		Memory:           "128m",
		KeepOpen:         "soon",
	}
	// Each step expects the error of the first invalid setting, then fixes that setting.
	for _, step := range []struct {
		want string
		fix  func()
	}{
		{`agent "a" invalid prompt template: template: prompt:1: unclosed action`, func() { a.Prompt = "" }},
		{`agent "a": questionIdentity must differ from stsIdentity, whose token the microVM gets`, func() { a.QuestionIdentity = "" }},
		{`agent "a": issuesIdentity must differ from stsIdentity, whose token the microVM gets`, func() { a.IssuesIdentity = "" }},
		{`agent "a": trigger must set one of githubIssues, githubPaths, or githubPRs`, func() { a.Trigger = nil }},
		{`agent "a": clis must have at least one entry`, func() { a.CLIs = []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}} }},
		{`agent "a": skill "issue" has no SKILL.md`, func() { a.Skills = nil }},
		{`agent "a": memory "128m" is less than 256m`, func() { a.Memory = "" }},
		{`agent "a": keepOpen "soon" isn't a duration such as 10m`, func() { a.KeepOpen = "" }},
	} {
		var bnd bundle.Bundle
		b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
		f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": a}}
		err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
		if err == nil || err.Error() != step.want {
			t.Errorf("Render() err = %v, want %s", err, step.want)
		}
		step.fix()
	}
}

func TestRenderChecksQuestionIdentity(t *testing.T) {
	trigger := &Trigger{GitHubIssues: &GitHubIssuesTrigger{Label: "agent"}}
	for name, tc := range map[string]struct {
		agent Agent
		want  string
	}{
		"same as stsIdentity": {Agent{STSIdentity: "agents", QuestionIdentity: "agents", Trigger: trigger}, "must differ from stsIdentity"},
		"without a trigger":   {Agent{STSIdentity: "agents", QuestionIdentity: "questions"}, "needs a githubIssues trigger"},
		"valid":               {Agent{STSIdentity: "agents", QuestionIdentity: "questions", Trigger: trigger}, ""},
		"agy valid":           {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "-p"}}}, STSIdentity: "agents", QuestionIdentity: "questions", Trigger: trigger}, ""},
		"agy with --settings": {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "--settings", "{}", "-p"}}}, STSIdentity: "agents", QuestionIdentity: "questions", Trigger: trigger}, "must not pass --settings"},
		"off":                 {Agent{STSIdentity: "agents"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.agent.CLIs == nil {
				tc.agent.CLIs = []CLI{{}}
			}
			tc.agent.CLIs[0].Image = "ghcr.io/pdeslaur/agent-claude:latest"
			tc.agent.Prompt = "Fix it"
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": tc.agent}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderChecksIssuesIdentity(t *testing.T) {
	pathsTrigger := &Trigger{GitHubPaths: &GitHubPathsTrigger{Paths: []string{"internal/*"}}}
	issuesTrigger := &Trigger{GitHubIssues: &GitHubIssuesTrigger{Label: "agent"}}
	for name, tc := range map[string]struct {
		agent Agent
		want  string
	}{
		"same as stsIdentity": {Agent{STSIdentity: "agents", IssuesIdentity: "agents", Trigger: pathsTrigger}, "must differ from stsIdentity"},
		"without a trigger":   {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues"}, "needs a githubPaths trigger"},
		"with issues trigger": {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues", Trigger: issuesTrigger}, "needs a githubPaths trigger"},
		"issues without id":   {Agent{STSIdentity: "agents", Issues: &Issues{MaxOpenIssues: 5}, Trigger: pathsTrigger}, "issues needs issuesIdentity"},
		"negative maxOpen":    {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues", Issues: &Issues{MaxOpenIssues: -1}, Trigger: pathsTrigger}, "maxOpenIssues must be positive"},
		"valid with sts":      {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues", Issues: &Issues{MaxOpenIssues: 3, Labels: []string{"needs-human"}}, Trigger: pathsTrigger}, ""},
		"valid without sts":   {Agent{IssuesIdentity: "audit-issues", Trigger: pathsTrigger}, ""},
		"off":                 {Agent{STSIdentity: "agents", Trigger: pathsTrigger}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tc.agent.CLIs = []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}
			tc.agent.Prompt = "Audit {{.Data.Path}}"
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": tc.agent}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderChecksCLI(t *testing.T) {
	for name, tc := range map[string]struct {
		agent Agent
		want  string
	}{
		"no clis":             {Agent{}, "at least one entry"},
		"two clis":            {Agent{CLIs: []CLI{{UsageLimit: &UsageLimit{Plan: "claude", MaxPercent: 50}}, {CLI: "agy", Command: []string{"agy", "-p"}}}}, ""},
		"first without limit": {Agent{CLIs: []CLI{{}, {}}}, "clis[0] needs a usageLimit"},
		"second invalid":      {Agent{CLIs: []CLI{{UsageLimit: &UsageLimit{Plan: "claude", MaxPercent: 50}}, {CLI: "agy"}}}, "clis[1]: "},
		"no model":            {Agent{CLIs: []CLI{{Command: []string{"claude", "--model", "opus"}}}}, ""},
		"model":               {Agent{CLIs: []CLI{{Model: "opus", Command: []string{"claude"}}}}, ""},
		"claude family":       {Agent{CLIs: []CLI{{Model: "claude-opus", Command: []string{"claude"}}}}, ""},
		"unknown family":      {Agent{CLIs: []CLI{{Model: "claude-opsu", Command: []string{"claude"}}}}, "unknown Claude model"},
		"claude cli":          {Agent{CLIs: []CLI{{CLI: "claude", Model: "claude-opus-5-5"}}}, ""},
		"model and --model":   {Agent{CLIs: []CLI{{Model: "opus", Command: []string{"claude", "--model", "sonnet"}}}}, "must not choose one with --model"},
		"model and --model=":  {Agent{CLIs: []CLI{{Model: "opus", Command: []string{"claude", "--model=sonnet"}}}}, "must not choose one with --model"},
		"unknown cli":         {Agent{CLIs: []CLI{{CLI: "gemini", Model: "gemini"}}}, `unknown cli "gemini"`},
		"unknown cli alone":   {Agent{CLIs: []CLI{{CLI: "gemini"}}}, `unknown cli "gemini"`},
		"agy cli":             {Agent{CLIs: []CLI{{CLI: "agy", Model: "gemini-3-pro", Command: []string{"agy", "-p"}}}}, ""},
		"agy without -p":      {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy"}}}}, "ends with -p"},
		"agy usage plan":      {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "-p"}, UsageLimit: &UsageLimit{Plan: "claude", MaxPercent: 50}}}}, `can't report usage`},
		"agy google plan":     {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "-p"}, UsageLimit: &UsageLimit{Plan: "google", MaxPercent: 50}}}}, ""},
		"claude google plan":  {Agent{CLIs: []CLI{{CLI: "claude", UsageLimit: &UsageLimit{Plan: "google", MaxPercent: 50}}}}, `plan "google" needs cli "agy"`},
		"default google plan": {Agent{CLIs: []CLI{{UsageLimit: &UsageLimit{Plan: "google", MaxPercent: 50}}}}, `plan "google" needs cli "agy"`},
		"flag as model":       {Agent{CLIs: []CLI{{Model: "--dangerously-skip-permissions"}}}, "must not start with -"},
		"other usage plan":    {Agent{CLIs: []CLI{{UsageLimit: &UsageLimit{Plan: "gemini", MaxPercent: 50}}}}, `can't report usage for plan "gemini"`},
	} {
		t.Run(name, func(t *testing.T) {
			for i := range tc.agent.CLIs {
				tc.agent.CLIs[i].Image = "ghcr.io/pdeslaur/agent-claude:latest"
			}
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": tc.agent}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderChecksSkills(t *testing.T) {
	for name, tc := range map[string]struct {
		skills map[string]map[string]string
		want   string
	}{
		"none":        {nil, ""},
		"valid":       {map[string]map[string]string{"issue": {"SKILL.md": "Write issues like this."}}, ""},
		"no SKILL.md": {map[string]map[string]string{"issue": {"notes.md": "x"}}, `skill "issue" has no SKILL.md`},
		"path name":   {map[string]map[string]string{"../issue": {"SKILL.md": "x"}}, `"../issue" is not a plain name`},
	} {
		t.Run(name, func(t *testing.T) {
			a := Agent{CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, Skills: tc.skills}
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": a}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderChecksMemory(t *testing.T) {
	for memory, want := range map[string]string{
		"":     "",
		"256m": "",
		"4g":   "",
		"128m": "less than 256m",
		"4096": "followed by m or g",
		"1.5g": "followed by m or g",
		"g":    "followed by m or g",
	} {
		t.Run(memory, func(t *testing.T) {
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": {CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, Memory: memory}}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("Render() err = %v, want %q", err, want)
			}
		})
	}
}

func TestMemoryMiB(t *testing.T) {
	for memory, want := range map[string]int{"": 0, "512m": 512, "4g": 4096} {
		if got, err := (Agent{Memory: memory}).MemoryMiB(); err != nil || got != want {
			t.Errorf("MemoryMiB() of %q = %d, %v, want %d", memory, got, err, want)
		}
	}
}

func TestRenderChecksKeepOpen(t *testing.T) {
	for keepOpen, want := range map[string]string{
		"":     "",
		"0s":   "",
		"1h5m": "",
		"-1m":  "negative",
		"10":   "isn't a duration",
		"off":  "isn't a duration",
	} {
		t.Run(keepOpen, func(t *testing.T) {
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": {CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, KeepOpen: keepOpen}}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("Render() err = %v, want %q", err, want)
			}
		})
	}
}

func TestKeepOpenTime(t *testing.T) {
	for keepOpen, want := range map[string]time.Duration{"": 2 * time.Minute, "0s": 0, "1h5m": 65 * time.Minute} {
		if got, err := (Agent{KeepOpen: keepOpen}).KeepOpenTime(); err != nil || got != want {
			t.Errorf("KeepOpenTime() of %q = %v, %v, want %v", keepOpen, got, err, want)
		}
	}
}

func TestRenderChecksTrigger(t *testing.T) {
	for name, tc := range map[string]struct {
		trigger *Trigger
		want    string
	}{
		"nil":            {nil, ""},
		"issues":         {&Trigger{GitHubIssues: &GitHubIssuesTrigger{Label: "agent"}}, ""},
		"paths":          {&Trigger{GitHubPaths: &GitHubPathsTrigger{Paths: []string{"internal/*", "cmd/*"}}}, ""},
		"prs":            {&Trigger{GitHubPRs: &GitHubPRsTrigger{BranchPrefix: "agent/", MaxCommits: 5}}, ""},
		"issues+paths":   {&Trigger{GitHubIssues: &GitHubIssuesTrigger{}, GitHubPaths: &GitHubPathsTrigger{Paths: []string{"cmd/*"}}}, "only one of githubIssues, githubPaths, or githubPRs"},
		"issues+prs":     {&Trigger{GitHubIssues: &GitHubIssuesTrigger{}, GitHubPRs: &GitHubPRsTrigger{}}, "only one of githubIssues, githubPaths, or githubPRs"},
		"paths+prs":      {&Trigger{GitHubPaths: &GitHubPathsTrigger{Paths: []string{"cmd/*"}}, GitHubPRs: &GitHubPRsTrigger{}}, "only one of githubIssues, githubPaths, or githubPRs"},
		"empty":          {&Trigger{}, "must set one of githubIssues, githubPaths, or githubPRs"},
		"no paths":       {&Trigger{GitHubPaths: &GitHubPathsTrigger{}}, "at least one path pattern"},
		"empty path":     {&Trigger{GitHubPaths: &GitHubPathsTrigger{Paths: []string{""}}}, "empty path pattern"},
		"bad glob":       {&Trigger{GitHubPaths: &GitHubPathsTrigger{Paths: []string{"internal/["}}}, "invalid pattern"},
		"bad maxCommits": {&Trigger{GitHubPRs: &GitHubPRsTrigger{MaxCommits: -1}}, "maxCommits must be positive"},
	} {
		t.Run(name, func(t *testing.T) {
			a := Agent{CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, Trigger: tc.trigger, Prompt: "Audit {{.Data.Path}}"}
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": a}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func cueModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "cue.mod", "pkg", "github.com", "pdeslaur", "hl"), hl.CUE); err != nil {
		t.Fatalf("copy hl CUE: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cue.mod", "module.cue"), []byte("module: \"example.com/test\"\nlanguage: version: \"v0.17.0\"\n"), 0o644); err != nil {
		t.Fatalf("write module.cue: %v", err)
	}
	src, err := os.ReadFile("fleet.cue")
	if err != nil {
		t.Fatalf("read fleet.cue: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fleet.cue"), src, 0o644); err != nil {
		t.Fatalf("write fleet.cue: %v", err)
	}
	return dir
}

func TestFleetCUESchemaArtifacts(t *testing.T) {
	artifact := `{url: "https://example.com/a.tar.gz", sha256: "` + strings.Repeat("a", 64) + `", extract: "a"}`
	def := moduletest.Definition(t, cueModule(t), "#Fleet")

	rex := def.Unify(def.Context().CompileString(`{rex: ` + artifact + `}`))
	if err := rex.Validate(); err != nil {
		t.Errorf("validate rex: got %v, want no error", err)
	}

	dispatcher := def.Unify(def.Context().CompileString(`{dispatcher: ` + artifact + `}`))
	if err := dispatcher.Validate(); err == nil || !strings.Contains(err.Error(), "dispatcher: field not allowed") {
		t.Errorf("validate dispatcher: got %v, want \"dispatcher: field not allowed\"", err)
	}
}

func TestGitHubPRsTriggerCUESchema(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#GitHubPRsTrigger")

	var defCfg GitHubPRsTrigger
	if err := def.Decode(&defCfg); err != nil {
		t.Fatalf("decode defaults: %v", err)
	}
	if defCfg.IncludeReviews == nil || !*defCfg.IncludeReviews {
		t.Fatalf("default IncludeReviews = %v, want true", defCfg.IncludeReviews)
	}
	if defCfg.IncludeComments == nil || *defCfg.IncludeComments {
		t.Fatalf("default IncludeComments = %v, want false", defCfg.IncludeComments)
	}
	if len(defCfg.Reviewers) != 0 {
		t.Fatalf("default Reviewers = %v, want empty", defCfg.Reviewers)
	}

	v := def.Unify(def.Context().CompileString(`{
		includeReviews: false
		includeComments: true
		reviewers: ["alice", "bob"]
	}`))
	if err := v.Validate(); err != nil {
		t.Fatalf("validate explicit config: %v", err)
	}
	var cfg GitHubPRsTrigger
	if err := v.Decode(&cfg); err != nil {
		t.Fatalf("decode explicit config: %v", err)
	}
	if cfg.IncludeReviews == nil || *cfg.IncludeReviews {
		t.Fatalf("IncludeReviews = %v, want false", cfg.IncludeReviews)
	}
	if cfg.IncludeComments == nil || !*cfg.IncludeComments {
		t.Fatalf("IncludeComments = %v, want true", cfg.IncludeComments)
	}
	if len(cfg.Reviewers) != 2 || cfg.Reviewers[0] != "alice" || cfg.Reviewers[1] != "bob" {
		t.Fatalf("Reviewers = %v, want [alice bob]", cfg.Reviewers)
	}

	bad := def.Unify(def.Context().CompileString(`{reviewers: [""]}`))
	if err := bad.Validate(); err == nil {
		t.Fatal("expected CUE validation error for empty reviewer login")
	}
}
