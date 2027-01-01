package fleet

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"cuelang.org/go/cue"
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
				Repos:         []string{"pdeslaur/homelab"},
				TTL:           "30m",
				RateLimits:    []RateLimit{{Limit: 5, Per: "24h"}},
				DailyAttempts: 2,
				KeepOpen:      "2m",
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

	if want := []string{"podman", "crun-krun", "passt", "git-core"}; !slices.Equal(bnd.Packages, want) {
		t.Errorf("packages = %v, want %v", bnd.Packages, want)
	}
	if want := []bundle.Requirement{{Program: "podman", MinVersion: "5.5.0"}}; !slices.Equal(bnd.Requires, want) {
		t.Errorf("requires = %v, want %v", bnd.Requires, want)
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

	for _, name := range []string{"transcripts", "conversations"} {
		var found bool
		for _, d := range bnd.Dirs {
			if d.Path == "/var/lib/hl-agents/state/"+name {
				found = true
				if d.Mode != 0o700 || d.Owner != "agents:agents" {
					t.Errorf("%s dir = %+v, want agents:agents 0700", name, d)
				}
			}
		}
		if !found {
			t.Errorf("no %s dir in %+v", name, bnd.Dirs)
		}
	}

	var foundCfg, foundNet, foundRex, foundProxy bool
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
			for _, want := range []string{
				"Internal=true\n",
				"NetworkDeleteOnStop=true\n",
				"Subnet=10.87.89.0/24\n",
				"Gateway=10.87.89.1\n",
				"PodmanArgs=--route=0.0.0.0/0,10.87.89.1,1000\n",
			} {
				if !strings.Contains(file.Parts[0].Text, want) {
					t.Errorf("hl-agents.network has no %q:\n%s", want, file.Parts[0].Text)
				}
			}
		case "/var/lib/hl-agents/.config/systemd/user/rex-server.service":
			foundRex = true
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
	if !foundCfg || !foundNet || !foundRex || !foundProxy {
		t.Errorf("missing rendered files: cfg=%v net=%v rex=%v proxy=%v", foundCfg, foundNet, foundRex, foundProxy)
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

	prev := hl.AgentBins()
	if prev == nil {
		prev = fstest.MapFS{} // RegisterAgentBins panics on nil
	}
	t.Cleanup(func() { hl.RegisterAgentBins(prev) })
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
			if !strings.Contains(file.Parts[0].Text, "\nEnvironment=SPIFFE_ID_PATH=/host/mini01/agents\n") {
				t.Errorf("expected hl-agentd's own SPIFFE_ID_PATH in hl-agentd.service:\n%s", file.Parts[0].Text)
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

func TestRenderAgentIdentities(t *testing.T) {
	const setting = "Environment=AGENT_IDENTITIES=true\n"
	render := func(on bool) (modules.Needs, map[string]string) {
		var bnd bundle.Bundle
		f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", SPIFFE: true, AgentIdentities: on}
		h := modules.Host{Name: "mini01", Platform: bundle.Platform{Arch: "amd64", Init: bundle.Systemd}}
		if err := f.Render(h, modules.NewBuilder(&bnd, "fleet", map[string]string{})); err != nil {
			t.Fatalf("Render: %v", err)
		}
		files := map[string]string{}
		for _, file := range bnd.Files {
			for _, part := range file.Parts {
				files[file.Path] += part.Text
			}
		}
		return f.Needs(), files
	}

	wantNeeds := modules.Needs{SPIFFE: true}
	offNeeds, off := render(false)
	if !reflect.DeepEqual(offNeeds, wantNeeds) {
		t.Errorf("Needs() with the option off = %+v, want %+v", offNeeds, wantNeeds)
	}
	onNeeds, on := render(true)
	if !reflect.DeepEqual(onNeeds, wantNeeds) {
		t.Errorf("Needs() with the option on = %+v, want %+v", onNeeds, wantNeeds)
	}

	const unit = "/var/lib/hl-agents/.config/systemd/user/hl-agentd.service"
	if !strings.Contains(on[unit], setting) {
		t.Errorf("hl-agentd.service with the option on has no %q:\n%s", setting, on[unit])
	}
	on[unit] = strings.Replace(on[unit], setting, "", 1)
	if !reflect.DeepEqual(on, off) {
		t.Errorf("the option changed more than the setting: got %v, want %v", on, off)
	}
}

func TestAgentIdentitiesCUESchema(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#Fleet")
	const agents = `agents: {claude: clis: [{image: "ghcr.io/example/agent:latest"}], codex: clis: [{image: "ghcr.io/example/agent:latest"}]}`
	const host = `"workloads":{"agents":"user@3000.service"}`
	for name, tc := range map[string]struct {
		options string
		exports string
		wantErr string
	}{
		"default":         {options: ``, exports: ``},
		"off":             {options: `spiffe: true`, exports: `{` + host + `}`},
		"on":              {options: `spiffe: true, agentIdentities: true`, exports: `{` + host + `,"identities":{"agent":{"claude":"user@3000.service","codex":"user@3000.service"}}}`},
		"another uid":     {options: `uid: 3001, agentIdentities: true`, exports: `{"workloads":{"agents":"user@3001.service"},"identities":{"agent":{"claude":"user@3001.service","codex":"user@3001.service"}}}`},
		"turns spiffe on": {options: `agentIdentities: true`, exports: `{` + host + `,"identities":{"agent":{"claude":"user@3000.service","codex":"user@3000.service"}}}`},
		"without spiffe":  {options: `spiffe: false, agentIdentities: true`, wantErr: "spiffe: "},
	} {
		t.Run(name, func(t *testing.T) {
			v := def.Unify(def.Context().CompileString("{" + agents + "\n" + tc.options + "}"))
			err := v.Validate()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("validate: got %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("validate: got %v, want no error", err)
			}
			exports := v.LookupPath(cue.ParsePath("#exports.spiffe"))
			if tc.exports == "" {
				if exports.Exists() {
					t.Errorf("#exports.spiffe = %v, want none", exports)
				}
				return
			}
			var got, want any
			raw, err := exports.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			decodeJSON(t, string(raw), &got)
			decodeJSON(t, tc.exports, &want)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("#exports.spiffe = %v, want %v", got, want)
			}
		})
	}
}

func renderEvents(t *testing.T, events *Events, lsm bundle.LSM) (bundle.Bundle, error) {
	t.Helper()
	var bnd bundle.Bundle
	f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Events: events}
	h := modules.Host{Name: "mini01", Platform: bundle.Platform{Arch: "amd64", Init: bundle.Systemd, LSM: lsm}}
	err := f.Render(h, modules.NewBuilder(&bnd, "fleet", map[string]string{}))
	return bnd, err
}

func TestRenderEvents(t *testing.T) {
	const (
		folder = "/var/lib/hl-agents-events"
		policy = "/usr/local/share/hl-agents/hl-agents-events.cil"
		unit   = "/var/lib/hl-agents/.config/systemd/user/hl-agentd.service"
	)
	for name, tc := range map[string]struct {
		events     *Events
		lsm        bundle.LSM
		wantFolder bool
		wantPolicy bool
	}{
		"off, with SELinux":    {nil, bundle.SELinux, false, false},
		"off, without SELinux": {nil, bundle.AppArmor, false, false},
		"set, with SELinux":    {&Events{RelayHost: "mini01", RelayGID: 2012}, bundle.SELinux, true, true},
		"set, without SELinux": {&Events{RelayHost: "mini01", RelayGID: 2012}, bundle.AppArmor, true, false},
		"set, with no LSM":     {&Events{RelayHost: "mini01", RelayGID: 2012}, "none", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			bnd, err := renderEvents(t, tc.events, tc.lsm)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}

			i := slices.IndexFunc(bnd.Dirs, func(d bundle.Dir) bool { return d.Path == folder })
			if got := i >= 0; got != tc.wantFolder {
				t.Errorf("has %s = %v, want %v", folder, got, tc.wantFolder)
			} else if got && (bnd.Dirs[i].Owner != "agents:2012" || bnd.Dirs[i].Mode != 0o750) {
				t.Errorf("event folder = %+v, want agents:2012 0750", bnd.Dirs[i])
			}

			files := make(map[string]bundle.File)
			for _, file := range bnd.Files {
				files[file.Path] = file
			}
			const env = "\nEnvironment=EVENTS_SOCK=/var/lib/hl-agents-events/events.sock\n"
			if text := files[unit].Parts[0].Text; strings.Contains(text, env) != tc.wantFolder || strings.Contains(text, "EVENTS_SOCK") != tc.wantFolder {
				t.Errorf("hl-agentd.service sets EVENTS_SOCK wrong, want it set to the event socket = %v:\n%s", tc.wantFolder, text)
			}

			file, ok := files[policy]
			if ok != tc.wantPolicy {
				t.Fatalf("has %s = %v, want %v", policy, ok, tc.wantPolicy)
			}
			if !ok {
				return
			}
			for _, want := range []string{
				`(filecon "/var/lib/hl-agents-events(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))`,
				"(allow container_t unconfined_t (unix_stream_socket (connectto)))",
			} {
				if !strings.Contains(file.Parts[0].Text, want) {
					t.Errorf("policy has no %s:\n%s", want, file.Parts[0].Text)
				}
			}
			wantTrigger := []string{"sh", "-c", "semodule -i " + policy + " && restorecon -R " + folder}
			if !slices.Equal(file.Trigger, wantTrigger) {
				t.Errorf("policy trigger = %q, want %q", file.Trigger, wantTrigger)
			}
		})
	}
}

func TestRenderRejectsFleetUserAsRelay(t *testing.T) {
	_, err := renderEvents(t, &Events{RelayHost: "mini01", RelayGID: 3000}, bundle.SELinux)
	if want := "events.relayGID 3000 is the fleet's own uid"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Render() err = %v, want %q", err, want)
	}
}

func TestRenderRejectsRelayOnAnotherHost(t *testing.T) {
	_, err := renderEvents(t, &Events{RelayHost: "mini02", RelayGID: 2012}, bundle.SELinux)
	if want := `events.relayHost is "mini02", but the fleet is on "mini01"`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Render() err = %v, want %q", err, want)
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
				CLIs:          []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}},
				RateLimits:    []RateLimit{{Limit: 10, Per: "24h"}},
				DailyAttempts: 2,
				Prompt:        "Hello {{.Issue.Title",
			},
		},
	}
	err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
	if err == nil || !strings.Contains(err.Error(), `agent "broken" invalid prompt template`) {
		t.Fatalf("Render() err = %v, want agent \"broken\" invalid prompt template", err)
	}
}

func TestRenderChecksQuestionIdentity(t *testing.T) {
	reconciler := &Reconciler{GitHubIssues: &GitHubIssuesReconciler{Label: "agent"}}
	for name, tc := range map[string]struct {
		agent Agent
		want  string
	}{
		"same as stsIdentity":  {Agent{STSIdentity: "agents", QuestionIdentity: "agents", Reconciler: reconciler}, "must differ from stsIdentity"},
		"without a reconciler": {Agent{STSIdentity: "agents", QuestionIdentity: "questions"}, "needs a githubIssues reconciler"},
		"valid":                {Agent{STSIdentity: "agents", QuestionIdentity: "questions", Reconciler: reconciler}, ""},
		"agy valid":            {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "-p"}}}, STSIdentity: "agents", QuestionIdentity: "questions", Reconciler: reconciler}, ""},
		"agy with --settings":  {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "--settings", "{}", "-p"}}}, STSIdentity: "agents", QuestionIdentity: "questions", Reconciler: reconciler}, "must not pass --settings"},
		"off":                  {Agent{STSIdentity: "agents"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.agent.CLIs == nil {
				tc.agent.CLIs = []CLI{{}}
			}
			tc.agent.CLIs[0].Image = "ghcr.io/pdeslaur/agent-claude:latest"
			tc.agent.Prompt = "Fix it"
			tc.agent.RateLimits, tc.agent.DailyAttempts = []RateLimit{{Limit: 10, Per: "24h"}}, 2
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: &Sources{GitHub: &GitHubSource{ObserverIdentity: "reader"}}, Agents: map[string]Agent{"a": tc.agent}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderChecksIssuesIdentity(t *testing.T) {
	pathsReconciler := &Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: []string{"internal/*"}}}
	issuesReconciler := &Reconciler{GitHubIssues: &GitHubIssuesReconciler{Label: "agent"}}
	for name, tc := range map[string]struct {
		agent Agent
		want  string
	}{
		"same as stsIdentity":    {Agent{STSIdentity: "agents", IssuesIdentity: "agents", Reconciler: pathsReconciler}, "must differ from stsIdentity"},
		"without a reconciler":   {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues"}, "needs a githubPaths reconciler"},
		"with issues reconciler": {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues", Reconciler: issuesReconciler}, "needs a githubPaths reconciler"},
		"issues without id":      {Agent{STSIdentity: "agents", Issues: &Issues{MaxOpenIssues: 5}, Reconciler: pathsReconciler}, "issues needs issuesIdentity"},
		"negative maxOpen":       {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues", Issues: &Issues{MaxOpenIssues: -1}, Reconciler: pathsReconciler}, "maxOpenIssues must be positive"},
		"valid with sts":         {Agent{STSIdentity: "agents", IssuesIdentity: "audit-issues", Issues: &Issues{MaxOpenIssues: 3, Labels: []string{"needs-human"}}, Reconciler: pathsReconciler}, ""},
		"valid without sts":      {Agent{IssuesIdentity: "audit-issues", Reconciler: pathsReconciler}, ""},
		"agy valid":              {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "-p"}}}, IssuesIdentity: "audit-issues", Reconciler: pathsReconciler}, ""},
		"agy with --settings":    {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "--settings", "{}", "-p"}}}, IssuesIdentity: "audit-issues", Reconciler: pathsReconciler}, "must not pass --settings"},
		"off":                    {Agent{STSIdentity: "agents", Reconciler: pathsReconciler}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.agent.CLIs == nil {
				tc.agent.CLIs = []CLI{{}}
			}
			tc.agent.CLIs[0].Image = "ghcr.io/pdeslaur/agent-claude:latest"
			tc.agent.Prompt = "Audit {{.Data.Path}}"
			tc.agent.RateLimits, tc.agent.DailyAttempts = []RateLimit{{Limit: 10, Per: "24h"}}, 2
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: &Sources{GitHub: &GitHubSource{ObserverIdentity: "reader"}}, Agents: map[string]Agent{"a": tc.agent}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderChecksChecksIdentity(t *testing.T) {
	reviews := &Reconciler{GitHubReviews: &GitHubReviewsReconciler{}}
	for name, tc := range map[string]struct {
		agent Agent
		want  string
	}{
		"missing":                {Agent{STSIdentity: "reviewer", Reconciler: reviews}, "githubReviews reconciler needs checksIdentity"},
		"same as stsIdentity":    {Agent{STSIdentity: "reviewer", ChecksIdentity: "reviewer", Reconciler: reviews}, "must differ from stsIdentity"},
		"without a reconciler":   {Agent{STSIdentity: "reviewer", ChecksIdentity: "checks"}, "checksIdentity needs a githubReviews reconciler"},
		"with issues reconciler": {Agent{ChecksIdentity: "checks", Reconciler: &Reconciler{GitHubIssues: &GitHubIssuesReconciler{}}}, "checksIdentity needs a githubReviews reconciler"},
		"with PRs reconciler":    {Agent{ChecksIdentity: "checks", Reconciler: &Reconciler{GitHubPRs: &GitHubPRsReconciler{}}}, "checksIdentity needs a githubReviews reconciler"},
		"with paths reconciler":  {Agent{ChecksIdentity: "checks", Reconciler: &Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: []string{"."}}}}, "checksIdentity needs a githubReviews reconciler"},
		"with two reconcilers":   {Agent{ChecksIdentity: "checks", Reconciler: &Reconciler{GitHubReviews: &GitHubReviewsReconciler{}, GitHubPRs: &GitHubPRsReconciler{}}}, "must set only one of"},
		"valid with sts":         {Agent{STSIdentity: "reviewer", ChecksIdentity: "checks", Reconciler: reviews}, ""},
		"valid without sts":      {Agent{ChecksIdentity: "checks", Reconciler: reviews}, ""},
		"agy valid":              {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "-p"}}}, ChecksIdentity: "checks", Reconciler: reviews}, ""},
		"agy with --settings":    {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "--settings", "{}", "-p"}}}, ChecksIdentity: "checks", Reconciler: reviews}, "must not pass --settings"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.agent.CLIs == nil {
				tc.agent.CLIs = []CLI{{}}
			}
			tc.agent.CLIs[0].Image = "ghcr.io/pdeslaur/agent-claude:latest"
			tc.agent.Prompt = "Review it"
			tc.agent.RateLimits, tc.agent.DailyAttempts = []RateLimit{{Limit: 10, Per: "24h"}}, 2
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: &Sources{GitHub: &GitHubSource{ObserverIdentity: "reader"}}, Agents: map[string]Agent{"a": tc.agent}}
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
		"second invalid":      {Agent{CLIs: []CLI{{UsageLimit: &UsageLimit{Plan: "claude", MaxPercent: 50}}, {CLI: "agy", Command: []string{"agy", "-i"}}}}, "clis[1]: "},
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
		"agy interactive":     {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy"}}}}, ""},
		"agy empty command":   {Agent{CLIs: []CLI{{CLI: "agy"}}}, ""},
		"agy -p not last":     {Agent{CLIs: []CLI{{CLI: "agy", Command: []string{"agy", "-p", "--mode", "auto"}}}}, "-p at the end"},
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
			tc.agent.RateLimits, tc.agent.DailyAttempts = []RateLimit{{Limit: 10, Per: "24h"}}, 2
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
			a := Agent{CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, Skills: tc.skills}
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
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": {CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, Memory: memory}}}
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
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Agents: map[string]Agent{"a": {CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, KeepOpen: keepOpen}}}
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

func TestRenderChecksReconciler(t *testing.T) {
	for name, tc := range map[string]struct {
		reconciler *Reconciler
		want       string
	}{
		"nil":            {nil, ""},
		"issues":         {&Reconciler{GitHubIssues: &GitHubIssuesReconciler{Label: "agent"}}, ""},
		"paths":          {&Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: []string{"internal/*", "cmd/*"}}}, ""},
		"prs":            {&Reconciler{GitHubPRs: &GitHubPRsReconciler{BranchPrefix: "agent/", MaxCommits: 5}}, ""},
		"issues+paths":   {&Reconciler{GitHubIssues: &GitHubIssuesReconciler{}, GitHubPaths: &GitHubPathsReconciler{Paths: []string{"cmd/*"}}}, "only one of githubIssues, githubPaths, githubPRs, githubReviews, or githubBranch"},
		"issues+prs":     {&Reconciler{GitHubIssues: &GitHubIssuesReconciler{}, GitHubPRs: &GitHubPRsReconciler{}}, "only one of githubIssues, githubPaths, githubPRs, githubReviews, or githubBranch"},
		"paths+prs":      {&Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: []string{"cmd/*"}}, GitHubPRs: &GitHubPRsReconciler{}}, "only one of githubIssues, githubPaths, githubPRs, githubReviews, or githubBranch"},
		"empty":          {&Reconciler{}, "must set one of githubIssues, githubPaths, githubPRs, githubReviews, or githubBranch"},
		"no paths":       {&Reconciler{GitHubPaths: &GitHubPathsReconciler{}}, "at least one path pattern"},
		"empty path":     {&Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: []string{""}}}, "empty path pattern"},
		"bad glob":       {&Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: []string{"internal/["}}}, "invalid pattern"},
		"branch":         {&Reconciler{GitHubBranch: &GitHubBranchReconciler{}}, ""},
		"branch+prs":     {&Reconciler{GitHubBranch: &GitHubBranchReconciler{}, GitHubPRs: &GitHubPRsReconciler{}}, "only one of"},
		"bad maxCommits": {&Reconciler{GitHubPRs: &GitHubPRsReconciler{MaxCommits: -1}}, "maxCommits must be positive"},
	} {
		t.Run(name, func(t *testing.T) {
			a := Agent{CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, Reconciler: tc.reconciler, Prompt: "Audit {{.Data.Path}}"}
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: &Sources{GitHub: &GitHubSource{ObserverIdentity: "reader"}}, Agents: map[string]Agent{"a": a}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCheckComparesRepoPathsWithRepos(t *testing.T) {
	for name, tc := range map[string]struct {
		paths     []string
		repoPaths map[string][]string
		want      string
	}{
		"entry for every repo":     {nil, map[string][]string{"example/app": {"."}, "example/plugin": {"cmd/*"}}, ""},
		"paths for the other repo": {[]string{"internal/*"}, map[string][]string{"example/plugin": {"."}}, ""},
		"repo without patterns":    {nil, map[string][]string{"example/plugin": {"."}}, `has no path pattern for "example/app"`},
		"entry not in repos":       {[]string{"internal/*"}, map[string][]string{"example/other": {"."}}, `"example/other" isn't in the agent's repos`},
		"entry in another case":    {[]string{"internal/*"}, map[string][]string{"Example/App": {"."}}, `"Example/App" isn't in the agent's repos`},
		"invalid pattern":          {[]string{"internal/*"}, map[string][]string{"example/app": {"internal/["}}, `repoPaths "example/app": githubPaths reconciler invalid pattern`},
	} {
		t.Run(name, func(t *testing.T) {
			a := Agent{
				CLIs: []CLI{{Image: "ghcr.io/example/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, Prompt: "Audit",
				Repos:      []string{"example/app", "example/plugin"},
				Reconciler: &Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: tc.paths, RepoPaths: tc.repoPaths}},
			}
			err := a.Check("a")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Check() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCheckRefusesInvalidReviewPath(t *testing.T) {
	a := Agent{
		CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, Prompt: "Review",
		ChecksIdentity: "checks", Reconciler: &Reconciler{GitHubReviews: &GitHubReviewsReconciler{Paths: []string{"internal/["}}},
	}
	if err := a.Check("a"); err == nil || !strings.Contains(err.Error(), "githubReviews reconciler invalid pattern") {
		t.Errorf("Check() err = %v, want one about the invalid pattern", err)
	}
}

func TestRenderChecksSources(t *testing.T) {
	for name, tc := range map[string]struct {
		sources *Sources
		want    string
	}{
		"none":                    {nil, ""},
		"no GitHub":               {&Sources{}, ""},
		"no settings":             {&Sources{GitHub: &GitHubSource{}}, ""},
		"valid":                   {&Sources{GitHub: &GitHubSource{ObserverIdentity: "reader", PollInterval: "2m"}}, ""},
		"identity of an agent":    {&Sources{GitHub: &GitHubSource{ObserverIdentity: "agents"}}, `agent "pusher": stsIdentity, whose token the microVM gets, must differ`},
		"pollInterval not a time": {&Sources{GitHub: &GitHubSource{PollInterval: "soon"}}, `pollInterval "soon" isn't a duration`},
		"pollInterval zero":       {&Sources{GitHub: &GitHubSource{PollInterval: "0s"}}, `pollInterval "0s" must be above zero`},
		"pollInterval negative":   {&Sources{GitHub: &GitHubSource{PollInterval: "-1m"}}, `pollInterval "-1m" must be above zero`},
	} {
		t.Run(name, func(t *testing.T) {
			a := Agent{CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2}
			pusher := a
			pusher.STSIdentity = "agents"
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: tc.sources, Agents: map[string]Agent{"plain": a, "pusher": pusher}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderChecksIdentitiesAcrossAgents(t *testing.T) {
	base := Agent{CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, Prompt: "Work"}
	pusher := func(identity string) Agent {
		a := base
		a.STSIdentity = identity
		return a
	}
	asker := func(sts, question string) Agent {
		a := pusher(sts)
		a.QuestionIdentity = question
		a.Reconciler = &Reconciler{GitHubIssues: &GitHubIssuesReconciler{}}
		return a
	}
	auditor := func(sts, issues string) Agent {
		a := pusher(sts)
		a.IssuesIdentity = issues
		a.Reconciler = &Reconciler{GitHubPaths: &GitHubPathsReconciler{Paths: []string{"internal/*"}}}
		return a
	}
	reviewer := func(sts, checks string) Agent {
		a := pusher(sts)
		a.ChecksIdentity = checks
		a.Reconciler = &Reconciler{GitHubReviews: &GitHubReviewsReconciler{}}
		return a
	}
	for name, tc := range map[string]struct {
		// a is checked before b.
		a, b Agent
		want string
	}{
		"questionIdentity":            {pusher("agents"), asker("", "agents"), `agent "a": stsIdentity, whose token the microVM gets, must differ from the questionIdentity of agent "b"`},
		"issuesIdentity":              {pusher("agents"), auditor("", "agents"), `agent "a": stsIdentity, whose token the microVM gets, must differ from the issuesIdentity of agent "b"`},
		"checksIdentity":              {pusher("agents"), reviewer("", "agents"), `agent "a": stsIdentity, whose token the microVM gets, must differ from the checksIdentity of agent "b"`},
		"questionIdentity of checked": {asker("", "agents"), pusher("agents"), `agent "a": questionIdentity must differ from the stsIdentity of agent "b"`},
		"issuesIdentity of checked":   {auditor("", "agents"), pusher("agents"), `agent "a": issuesIdentity must differ from the stsIdentity of agent "b"`},
		"checksIdentity of checked":   {reviewer("", "agents"), pusher("agents"), `agent "a": checksIdentity must differ from the stsIdentity of agent "b"`},
		"unset":                       {pusher(""), auditor("", ""), ""},
		"unset stsIdentity":           {pusher(""), reviewer("", "checks"), ""},
		"shared stsIdentity":          {asker("agents", "questions"), reviewer("agents", "checks"), ""},
		"shared host-only identity":   {asker("agents", "host"), reviewer("", "host"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: &Sources{GitHub: &GitHubSource{ObserverIdentity: "reader"}}, Agents: map[string]Agent{"a": tc.a, "b": tc.b}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRenderRequiresObserverIdentityForReconcilers(t *testing.T) {
	const missing = `agent "fixer": reconciler needs the fleet's sources.github.observerIdentity`
	reconciler := &Reconciler{GitHubIssues: &GitHubIssuesReconciler{Label: "agent"}}
	for name, tc := range map[string]struct {
		reconciler *Reconciler
		sources    *Sources
		want       string
	}{
		"no sources":                 {reconciler, nil, missing},
		"no GitHub":                  {reconciler, &Sources{}, missing},
		"no identity":                {reconciler, &Sources{GitHub: &GitHubSource{PollInterval: "2m"}}, missing},
		"identity":                   {reconciler, &Sources{GitHub: &GitHubSource{ObserverIdentity: "reader"}}, ""},
		"no reconciler, no sources":  {nil, nil, ""},
		"no reconciler, no identity": {nil, &Sources{GitHub: &GitHubSource{}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fixer := Agent{CLIs: []CLI{{Image: "ghcr.io/pdeslaur/agent-claude:latest"}}, RateLimits: []RateLimit{{Limit: 10, Per: "24h"}}, DailyAttempts: 2, Reconciler: tc.reconciler, Prompt: "Fix it"}
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: tc.sources, Agents: map[string]Agent{"fixer": fixer}}
			err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Render() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestGitHubPollInterval(t *testing.T) {
	for name, tc := range map[string]struct {
		sources *Sources
		want    time.Duration
	}{
		"no sources": {nil, 2 * time.Minute},
		"no GitHub":  {&Sources{}, 2 * time.Minute},
		"unset":      {&Sources{GitHub: &GitHubSource{ObserverIdentity: "reader"}}, 2 * time.Minute},
		"set":        {&Sources{GitHub: &GitHubSource{PollInterval: "5m"}}, 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := tc.sources.GitHubPollInterval(); err != nil || got != tc.want {
				t.Errorf("GitHubPollInterval() = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestSourcesReachConfig(t *testing.T) {
	for name, want := range map[string]*Sources{
		"set":   {GitHub: &GitHubSource{ObserverIdentity: "reader", PollInterval: "2m"}},
		"unset": nil,
	} {
		t.Run(name, func(t *testing.T) {
			var bnd bundle.Bundle
			b := modules.NewBuilder(&bnd, "fleet", map[string]string{})
			f := &Fleet{User: "agents", UID: 3000, Home: "/var/lib/hl-agents", Sources: want}
			if err := f.Render(modules.Host{Name: "mini01", Platform: bundle.Platform{Init: bundle.Systemd}}, b); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(bnd.Files, func(f bundle.File) bool { return filepath.Base(f.Path) == "fleet.json" })
			if i < 0 {
				t.Fatal("no fleet.json rendered")
			}
			raw := bnd.Files[i].Parts[0].Text
			if got := strings.Contains(raw, `"sources"`); got != (want != nil) {
				t.Errorf("fleet.json has sources = %t, want %t:\n%s", got, want != nil, raw)
			}
			cfg, err := LoadConfig(writeConfig(t, raw, nil))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(cfg.Sources, want) {
				t.Errorf("LoadConfig() sources = %+v, want %+v", cfg.Sources, want)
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

func TestSourcesCUESchema(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#Fleet")
	for name, tc := range map[string]struct {
		sources string
		want    string
	}{
		"both options":       {`{github: {observerIdentity: "reader", pollInterval: "2m"}}`, ""},
		"no options":         {`{github: {}}`, ""},
		"no source":          {`{}`, ""},
		"unknown source":     {`{gitlab: {}}`, "sources.gitlab: field not allowed"},
		"unknown option":     {`{github: {identity: "reader"}}`, "sources.github.identity: field not allowed"},
		"empty identity":     {`{github: {observerIdentity: ""}}`, "sources.github.observerIdentity: "},
		"empty pollInterval": {`{github: {pollInterval: ""}}`, "sources.github.pollInterval: "},
	} {
		t.Run(name, func(t *testing.T) {
			err := def.Unify(def.Context().CompileString(`{sources: ` + tc.sources + `}`)).Validate()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("validate sources: got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestEventsCUESchema(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#Fleet")
	for name, tc := range map[string]struct {
		events string
		want   string
	}{
		"relay's group":  {`{relayHost: "mini01", relayGID: 2012}`, ""},
		"no group":       {`{relayHost: "mini01"}`, "events.relayGID: "},
		"no host":        {`{relayGID: 2012}`, "events.relayHost: "},
		"system group":   {`{relayHost: "mini01", relayGID: 999}`, "events.relayGID: "},
		"above any uid":  {`{relayHost: "mini01", relayGID: 10000}`, "events.relayGID: "},
		"unknown option": {`{relayHost: "mini01", relayGID: 2012, relay: "events"}`, "events.relay: field not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			err := def.Unify(def.Context().CompileString(`{events: ` + tc.events + `}`)).LookupPath(cue.ParsePath("events")).Validate(cue.Concrete(true))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("validate events: got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPollIntervalCUEDefault(t *testing.T) {
	var source GitHubSource
	if err := moduletest.Definition(t, cueModule(t), "#GitHubSource").Decode(&source); err != nil {
		t.Fatal(err)
	}
	if source.PollInterval != "2m" {
		t.Errorf("default pollInterval = %q, want 2m", source.PollInterval)
	}
}

func TestGitHubPRsReconcilerCUESchema(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#GitHubPRsReconciler")

	var defCfg GitHubPRsReconciler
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
	var cfg GitHubPRsReconciler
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

// TestCheckMatchesCUESchema keeps the limits in Agent.Check the same as those in fleet.cue.
func TestCheckMatchesCUESchema(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#Agent")
	for name, tc := range map[string]struct {
		// path is the setting that value replaces in a valid agent.
		path  string
		value string
		// want is in the error of Agent.Check, empty when value is valid.
		want string
	}{
		"one rate limit":               {"rateLimits", `[{limit: 1, per: "1h"}]`, ""},
		"several rate limits":          {"rateLimits", `[{limit: 3, per: "1h"}, {limit: 10, per: "24h"}]`, ""},
		"no rate limit":                {"rateLimits", `[]`, ""},
		"rate limit 0":                 {"rateLimits.0.limit", `0`, "rateLimits[0]: limit 0 "},
		"rate limit negative":          {"rateLimits.0.limit", `-1`, "rateLimits[0]: limit -1 "},
		"dailyAttempts 1":              {"dailyAttempts", `1`, ""},
		"dailyAttempts 0":              {"dailyAttempts", `0`, "dailyAttempts 0 "},
		"dailyAttempts negative":       {"dailyAttempts", `-1`, "dailyAttempts -1 "},
		"concurrency 1":                {"concurrency", `1`, ""},
		"concurrency 3":                {"concurrency", `3`, ""},
		"concurrency negative":         {"concurrency", `-1`, "concurrency -1 "},
		"no repos":                     {"repos", `[]`, ""},
		"repo":                         {"repos", `["my-org/my_app.go"]`, ""},
		"repo without owner":           {"repos", `["example/app", "app"]`, `repos: "app" `},
		"repo URL":                     {"repos", `["https://github.com/example/app"]`, "repos: "},
		"memory":                       {"memory", `"512m"`, ""},
		"memory with a sign":           {"memory", `"+512m"`, `memory "+512m" `},
		"memory with a zero":           {"memory", `"0512m"`, `memory "0512m" `},
		"image without registry":       {"clis.0.image", `"agent-claude:latest"`, "clis[0]: image "},
		"image with owner only":        {"clis.0.image", `"example/agent-claude"`, "clis[0]: image "},
		"empty image":                  {"clis.0.image", `""`, "clis[0]: image "},
		"second image":                 {"clis.1.image", `"img"`, "clis[1]: image "},
		"maxPercent 1":                 {"clis.0.usageLimit.maxPercent", `1`, ""},
		"maxPercent 100":               {"clis.0.usageLimit.maxPercent", `100`, ""},
		"maxPercent 0":                 {"clis.0.usageLimit.maxPercent", `0`, "clis[0]: usageLimit.maxPercent 0 "},
		"maxPercent 101":               {"clis.0.usageLimit.maxPercent", `101`, "clis[0]: usageLimit.maxPercent 101 "},
		"empty plan":                   {"clis.0.usageLimit.plan", `""`, "clis[0]: usageLimit needs a plan"},
		"relative hostPath":            {"clis.0.oauth.hostPath", `"token"`, "clis[0]: oauth.hostPath "},
		"empty hostPath":               {"clis.0.oauth.hostPath", `""`, "clis[0]: oauth.hostPath "},
		"relative guestPath":           {"clis.0.oauth.guestPath", `"token"`, "clis[0]: oauth.guestPath "},
		"transcriptPath":               {"clis.0.transcriptPath", `"/transcripts"`, ""},
		"relative transcriptPath":      {"clis.0.transcriptPath", `"rel"`, "clis[0]: transcriptPath "},
		"transcriptPath with :":        {"clis.0.transcriptPath", `"/a:b"`, "clis[0]: transcriptPath "},
		"transcriptPath with ,":        {"clis.0.transcriptPath", `"/a,b"`, "clis[0]: transcriptPath "},
		"reconciler with schedule":     {"schedule", `"1h"`, "schedule and reconciler can't both be set"},
		"reconciler with empty prompt": {"prompt", `""`, "reconciler needs a prompt"},
		"issues filters":               {"reconciler", `{githubIssues: {excludeLabels: ["a"], authors: ["b"], any: [{label: "c"}, {authors: ["d"]}]}}`, ""},
		"issues excludeLabels":         {"reconciler", `{githubIssues: {excludeLabels: ["a", ""]}}`, "githubIssues reconciler excludeLabels "},
		"issues authors":               {"reconciler", `{githubIssues: {authors: [""]}}`, "githubIssues reconciler authors "},
		"issues any authors":           {"reconciler", `{githubIssues: {any: [{label: "a"}, {authors: [""]}]}}`, "githubIssues reconciler any[1].authors "},
		"PRs excludeLabels":            {"reconciler", `{githubPRs: {excludeLabels: [""]}}`, "githubPRs reconciler excludeLabels "},
		"PRs authors":                  {"reconciler", `{githubPRs: {authors: [""]}}`, "githubPRs reconciler authors "},
		"PRs reviewers":                {"reconciler", `{githubPRs: {reviewers: [""]}}`, "githubPRs reconciler reviewers "},
		"reviews filters":              {"reconciler", `{githubReviews: {excludeLabels: ["a"], authors: ["b"], paths: ["internal/*"], checkName: "review"}}`, ""},
		"reviews excludeLabels":        {"reconciler", `{githubReviews: {excludeLabels: [""]}}`, "githubReviews reconciler excludeLabels "},
		"reviews authors":              {"reconciler", `{githubReviews: {authors: [""]}}`, "githubReviews reconciler authors "},
		"reviews paths":                {"reconciler", `{githubReviews: {paths: [""]}}`, "githubReviews reconciler contains an empty path pattern"},
		"paths empty pattern":          {"reconciler", `{githubPaths: {paths: [""]}}`, "githubPaths reconciler contains an empty path pattern"},
		"repoPaths":                    {"reconciler", `{githubPaths: {repoPaths: "example/app": [".", "internal/*"]}}`, ""},
		"repoPaths with paths":         {"reconciler", `{githubPaths: {paths: ["cmd/*"], repoPaths: "example/app": ["."]}}`, ""},
		"repoPaths empty list":         {"reconciler", `{githubPaths: {paths: ["cmd/*"], repoPaths: "example/app": []}}`, `githubPaths reconciler has no path pattern for "example/app"`},
		"repoPaths empty pattern":      {"reconciler", `{githubPaths: {repoPaths: "example/app": [".", ""]}}`, `repoPaths "example/app": githubPaths reconciler contains an empty path pattern`},
		"branch default":               {"reconciler", `{githubBranch: {}}`, ""},
		"branch prefix":                {"reconciler", `{githubBranch: {branchPrefix: "agent/fix_v1.2-main"}}`, ""},
		"branch prefix outside agent/": {"reconciler", `{githubBranch: {branchPrefix: "fix/main"}}`, "githubBranch reconciler branchPrefix "},
		"branch prefix without a name": {"reconciler", `{githubBranch: {branchPrefix: "agent/"}}`, "githubBranch reconciler branchPrefix "},
		"branch prefix second slash":   {"reconciler", `{githubBranch: {branchPrefix: "agent/fix/main"}}`, "githubBranch reconciler branchPrefix "},
		"branch prefix space":          {"reconciler", `{githubBranch: {branchPrefix: "agent/fix main"}}`, "githubBranch reconciler branchPrefix "},
		"branch prefix two dots":       {"reconciler", `{githubBranch: {branchPrefix: "agent/fix..main"}}`, "githubBranch reconciler branchPrefix "},
		"branch prefix leading dash":   {"reconciler", `{githubBranch: {branchPrefix: "agent/-fix"}}`, "githubBranch reconciler branchPrefix "},
		"issues.labels":                {"issues.labels", `["a"]`, ""},
		"empty issues.labels":          {"issues.labels", `["a", ""]`, "issues.labels "},
	} {
		t.Run(name, func(t *testing.T) {
			settings := map[string]any{}
			decodeJSON(t, `{
				"clis": [
					{
						"image": "ghcr.io/example/agent-claude:latest",
						"command": ["claude"],
						"usageLimit": {"plan": "claude", "maxPercent": 60},
						"oauth": {"hostPath": "/host/token", "guestPath": "/guest/token"}
					},
					{"image": "ghcr.io/example/agent-claude:latest", "command": ["claude"]}
				],
				"repos": ["example/app"],
				"ttl": "30m",
				"rateLimits": [{"limit": 10, "per": "24h"}],
				"dailyAttempts": 2,
				"issuesIdentity": "audit-issues",
				"issues": {},
				"reconciler": {"githubPaths": {"paths": ["internal/*"]}},
				"prompt": "Audit it"
			}`, &settings)
			var value any
			if err := def.Context().CompileString(tc.value).Decode(&value); err != nil {
				t.Fatalf("decode %s: %v", tc.value, err)
			}
			if tc.path == "reconciler" {
				// They need the githubPaths reconciler.
				delete(settings, "issuesIdentity")
				delete(settings, "issues")
			}
			if strings.HasPrefix(name, "reviews ") {
				settings["checksIdentity"] = "checks"
			}
			setPath(settings, strings.Split(tc.path, "."), value)
			raw, err := json.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}

			schemaErr := def.Unify(def.Context().CompileBytes(raw)).Validate(cue.Concrete(true))
			if (schemaErr == nil) != (tc.want == "") {
				t.Errorf("schema err = %v, want valid = %t", schemaErr, tc.want == "")
			}
			var a Agent
			decodeJSON(t, string(raw), &a)
			err = a.Check("a")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), `agent "a": `+tc.want)) {
				t.Errorf("Check() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestConcurrencyInCUESchema(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#Agent")
	for name, tc := range map[string]struct {
		setting string
		want    int64 // 0 for an error
	}{
		"default":      {"", 1},
		"set":          {"concurrency: 3", 3},
		"zero":         {"concurrency: 0", 0},
		"not whole":    {"concurrency: 1.5", 0},
		"not a number": {`concurrency: "3"`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			agent := def.Unify(def.Context().CompileString(`{clis: [{image: "ghcr.io/example/agent:latest"}], ` + tc.setting + `}`))
			err := agent.Validate(cue.Concrete(true))
			if (err == nil) != (tc.want > 0) {
				t.Fatalf("schema err = %v, want valid = %t", err, tc.want > 0)
			}
			if err != nil {
				return
			}
			if got, err := agent.LookupPath(cue.ParsePath("concurrency")).Int64(); err != nil || got != tc.want {
				t.Errorf("concurrency = %d, %v, want %d", got, err, tc.want)
			}
		})
	}
}

func TestCUESchemaSaysToReplaceScheduleWithRateLimits(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#Agent")
	agent := def.Unify(def.Context().CompileString(`{clis: [{image: "ghcr.io/example/agent:latest"}], schedule: "6h", prompt: "Work"}`))
	if err := agent.Validate(cue.Concrete(true)); err != nil {
		t.Errorf("schema err with only a schedule = %v, want nil", err)
	}
	both := agent.Unify(def.Context().CompileString(`{reconciler: githubIssues: {}}`))
	if err := both.Validate(cue.Concrete(true)); err == nil || !strings.Contains(err.Error(), "limit how often the agent runs with rateLimits") {
		t.Errorf("schema err with a schedule and a reconciler = %v, want one that says to use rateLimits", err)
	}
}

func TestCheckRateLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		limits []RateLimit
		want   string
	}{
		"missing":       {nil, "rateLimits is missing"},
		"not a time":    {[]RateLimit{{Limit: 3, Per: "1h"}, {Limit: 10, Per: "1d"}}, `rateLimits[1]: per "1d" isn't a duration`},
		"empty":         {[]RateLimit{{Limit: 10}}, `rateLimits[0]: per "" isn't a duration`},
		"zero":          {[]RateLimit{{Limit: 10, Per: "0s"}}, `rateLimits[0]: per "0s" must be more than zero`},
		"negative time": {[]RateLimit{{Limit: 10, Per: "-1h"}}, `rateLimits[0]: per "-1h" must be more than zero`},
	} {
		t.Run(name, func(t *testing.T) {
			a := Agent{CLIs: []CLI{{Image: "ghcr.io/example/agent:latest"}}, RateLimits: tc.limits, DailyAttempts: 2}
			if err := a.Check("a"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Check() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRateLimitsDefault(t *testing.T) {
	def := moduletest.Definition(t, cueModule(t), "#Agent")
	var a Agent
	if err := def.Unify(def.Context().CompileString(`{clis: [{image: "ghcr.io/example/agent:latest"}]}`)).Decode(&a); err != nil {
		t.Fatal(err)
	}
	if want := []RateLimit{{Limit: 10, Per: "24h"}}; !slices.Equal(a.RateLimits, want) {
		t.Errorf("rateLimits = %v, want %v", a.RateLimits, want)
	}
}

func decodeJSON(t *testing.T, raw string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
}

// setPath sets the value at path, whose numbers are list indexes.
func setPath(v any, path []string, value any) {
	switch v := v.(type) {
	case map[string]any:
		if len(path) == 1 {
			v[path[0]] = value
			return
		}
		setPath(v[path[0]], path[1:], value)
	case []any:
		i, _ := strconv.Atoi(path[0])
		setPath(v[i], path[1:], value)
	}
}
