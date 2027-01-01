package fleet

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"

	"github.com/pdeslaur/hl"
	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
)

//go:embed templates/*.tmpl
var files embed.FS

var tmpl = modules.Templates(files)

const (
	rexPath    = "/usr/local/bin/rex"
	proxyUnit  = "hl-agents-proxy.service"
	rexUnit    = "rex-server.service"
	agentdUnit = "hl-agentd.service"

	// eventsDir is outside the home, which only the fleet's user can enter.
	eventsDir = "/var/lib/hl-agents-events"
	// eventsPolicy sets the name of the SELinux module: semodule takes it from the file.
	eventsPolicy = "/usr/local/share/hl-agents/hl-agents-events.cil"
)

// Render configures crun-krun, the agents user, Rex Server, fleet.json and hl-agentd's user service.
func (f *Fleet) Render(h modules.Host, b *modules.Builder) error {
	if h.Platform.Init != bundle.Systemd {
		return fmt.Errorf("agents.fleet requires systemd, host %s uses %s", h.Name, h.Platform.Init)
	}
	for _, name := range slices.Sorted(maps.Keys(f.Agents)) {
		a := f.Agents[name]
		if err := a.Check(name); err != nil {
			return err
		}
		if err := checkIdentities(f.Sources, f.Agents, name, a); err != nil {
			return err
		}
		if err := f.Sources.checkReconciler(name, a); err != nil {
			return err
		}
	}
	if _, err := f.Sources.GitHubPollInterval(); err != nil {
		return err
	}
	if err := f.checkEvents(h.Name); err != nil {
		return err
	}

	b.Package("podman")
	// Older versions reject the microVMs' network, because they don't know NetworkDeleteOnStop.
	b.Require(bundle.Requirement{Program: "podman", MinVersion: "5.5.0"})
	b.Package("crun-krun")
	b.Package("passt")
	b.Package("git-core")

	b.User(bundle.User{
		Name:   f.User,
		UID:    f.UID,
		GID:    f.UID,
		Home:   f.Home,
		Shell:  "/bin/sh",
		Linger: true,
	})

	// hl creates folders and starts units in the order they're added.
	f.addFolders(b)
	if err := f.addPrograms(h, b); err != nil {
		return err
	}
	if err := f.addConfig(h, b); err != nil {
		return err
	}
	if err := f.addServiceFiles(h, b); err != nil {
		return err
	}
	if err := f.addEvents(h, b); err != nil {
		return err
	}
	f.addUnits(b)
	return nil
}

func (f *Fleet) owner() string       { return f.User + ":" + f.User }
func (f *Fleet) binDir() string      { return path.Join(f.Home, "bin") }
func (f *Fleet) configDir() string   { return path.Join(f.Home, "config") }
func (f *Fleet) configPath() string  { return path.Join(f.configDir(), "fleet.json") }
func (f *Fleet) stateDir() string    { return path.Join(f.Home, "state") }
func (f *Fleet) workDir() string     { return path.Join(f.Home, "worktrees") }
func (f *Fleet) unitDir() string     { return path.Join(f.Home, ".config", "systemd", "user") }
func (f *Fleet) quadletDir() string  { return path.Join(f.Home, ".config", "containers", "systemd") }
func (f *Fleet) networkUnit() string { return f.Network + "-network.service" }
func (f *Fleet) egressUnit() string  { return f.Network + "-egress-network.service" }

func (f *Fleet) manager() bundle.Manager {
	return bundle.Manager{Init: bundle.Systemd, User: f.User}
}

// addFolders adds the home folder and everything under it, parents first.
func (f *Fleet) addFolders(b *modules.Builder) {
	add := func(mode bundle.Mode, dirs ...string) {
		for _, dir := range dirs {
			b.Dir(bundle.Dir{Path: dir, Owner: f.owner(), Mode: mode})
		}
	}
	add(0o700, f.Home)
	add(0o750, f.binDir(), f.stateDir(), f.workDir())
	// Transcripts and conversations can hold private code and any secret an agent printed.
	add(0o700, path.Join(f.stateDir(), "transcripts"), path.Join(f.stateDir(), "conversations"))
	// hl-agents-proxy mounts config/ read-only and reads the per-agent allowHosts from it.
	add(0o755,
		f.configDir(),
		path.Join(f.configDir(), "agents"),
		path.Join(f.Home, ".config"),
		path.Join(f.Home, ".config", "systemd"),
		f.unitDir(),
		path.Join(f.Home, ".config", "containers"),
		f.quadletDir(),
	)
}

// addEvents adds the folder of the event socket, and lets containers use it on a host with SELinux.
func (f *Fleet) addEvents(h modules.Host, b *modules.Builder) error {
	if f.Events == nil {
		return nil
	}
	// By number, because hl may create the relay's group later.
	b.Dir(bundle.Dir{Path: eventsDir, Owner: fmt.Sprintf("%s:%d", f.User, f.Events.RelayGID), Mode: 0o750})
	if h.Platform.LSM != bundle.SELinux {
		return nil
	}
	b.Dir(bundle.Dir{Path: path.Dir(eventsPolicy), Owner: modules.RootOwner, Mode: 0o755})
	return b.Template(bundle.File{
		Path:    eventsPolicy,
		Owner:   modules.RootOwner,
		Mode:    0o644,
		Trigger: []string{"sh", "-c", fmt.Sprintf("semodule -i %s && restorecon -R %s", eventsPolicy, eventsDir)},
	}, tmpl, "hl-agents-events.cil.tmpl", struct{ EventsDir string }{eventsDir})
}

// addPrograms adds rex, and hl-agentd and hl-agentctl when they're embedded in hl.
func (f *Fleet) addPrograms(h modules.Host, b *modules.Builder) error {
	rex := f.Rex
	b.File(bundle.File{
		Path:     rexPath,
		Owner:    modules.RootOwner,
		Mode:     0o755,
		Unit:     rexUnit,
		Artifact: &rex,
	})
	for _, p := range []struct{ name, unit string }{
		{"hl-agentd", agentdUnit},
		{"hl-agentctl", ""},
	} {
		bin, ok, err := embeddedBin(p.name, h.Platform.Arch)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		b.File(bundle.File{
			Path:  path.Join(f.binDir(), p.name),
			Owner: f.owner(),
			Mode:  0o755,
			Unit:  p.unit,
			Parts: []bundle.Part{bundle.Bytes(bin)},
		})
	}
	return nil
}

// addConfig adds fleet.json.
func (f *Fleet) addConfig(h modules.Host, b *modules.Builder) error {
	raw, err := json.MarshalIndent(Config{
		Host:      h.Name,
		Network:   f.Network,
		ProxyPort: f.ProxyPort,
		WorkDir:   f.workDir(),
		StateDir:  f.stateDir(),
		Sources:   f.Sources,
		Agents:    f.Agents,

		TranscriptRetentionDays: f.TranscriptRetentionDays,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal fleet config: %w", err)
	}
	b.File(bundle.File{
		Path:  f.configPath(),
		Owner: f.owner(),
		Mode:  0o644,
		Unit:  agentdUnit,
		Parts: []bundle.Part{bundle.Text(string(raw) + "\n")},
	})
	return nil
}

// addServiceFiles adds the files that define the networks, the proxy, Rex Server and hl-agentd.
func (f *Fleet) addServiceFiles(h modules.Host, b *modules.Builder) error {
	tsHost := f.TailscaleHostname
	if tsHost == "" {
		tsHost = h.Name + "-agents"
	}
	var eventsSock string
	if f.Events != nil {
		eventsSock = path.Join(eventsDir, "events.sock")
	}
	data := struct {
		RexPath           string
		AgentdPath        string
		ConfigPath        string
		ConfigDir         string
		Network           string
		ProxyImage        string
		ProxyPort         int
		SockPath          string
		EventsSock        string
		Tailscale         bool
		TailscaleHostname string
		SPIFFE            bool
		SPIFFEIDPath      string
		AgentIdentities   bool
	}{
		RexPath:           rexPath,
		AgentdPath:        path.Join(f.binDir(), "hl-agentd"),
		ConfigPath:        f.configPath(),
		ConfigDir:         f.configDir(),
		Network:           f.Network,
		ProxyImage:        f.ProxyImage,
		ProxyPort:         f.ProxyPort,
		SockPath:          path.Join(f.Home, "hl-agentd.sock"),
		EventsSock:        eventsSock,
		Tailscale:         f.Tailscale,
		TailscaleHostname: tsHost,
		SPIFFE:            f.SPIFFE,
		SPIFFEIDPath:      path.Join("/host", h.Name, f.User),
		AgentIdentities:   f.AgentIdentities,
	}

	manager := f.manager()
	for _, s := range []struct{ dir, name, unit, template string }{
		{f.quadletDir(), f.Network + ".network", f.networkUnit(), "hl-agents.network.tmpl"},
		{f.quadletDir(), f.Network + "-egress.network", f.egressUnit(), "hl-agents-egress.network.tmpl"},
		{f.quadletDir(), "hl-agents-proxy.container", proxyUnit, "hl-agents-proxy.container.tmpl"},
		{f.unitDir(), rexUnit, rexUnit, "rex-server.service.tmpl"},
		{f.unitDir(), agentdUnit, agentdUnit, "hl-agentd.service.tmpl"},
	} {
		if err := b.Template(bundle.File{
			Path:    path.Join(s.dir, s.name),
			Owner:   f.owner(),
			Mode:    0o644,
			Unit:    s.unit,
			Reloads: &manager,
		}, tmpl, s.template, data); err != nil {
			return fmt.Errorf("render %s: %w", s.name, err)
		}
	}
	return nil
}

// addUnits adds what hl starts: the networks and the proxy before Rex Server and hl-agentd.
func (f *Fleet) addUnits(b *modules.Builder) {
	add := func(name string, enable bool) {
		b.Unit(bundle.Unit{
			Manager:  f.manager(),
			Name:     name,
			OnChange: bundle.Restart,
			Enable:   enable,
		})
	}
	// Quadlet generates these units, and their [Install] sections enable them during daemon-reload.
	add(f.networkUnit(), false)
	add(f.egressUnit(), false)
	add(proxyUnit, false)

	add(rexUnit, true)
	add(agentdUnit, true)
}

// embeddedBin finds a binary in hl.AgentBins(), laid out like hl's own: [bin/]<name>-linux-<arch>[.gz].
func embeddedBin(name, arch string) ([]byte, bool, error) {
	fsys := hl.AgentBins()
	if fsys == nil || arch == "" {
		return nil, false, nil
	}
	base := name + "-linux-" + arch
	candidates := []struct {
		path string
		gz   bool
	}{
		{"bin/" + base + ".gz", true},
		{base + ".gz", true},
		{"bin/" + base, false},
		{base, false},
	}
	for _, c := range candidates {
		raw, err := fs.ReadFile(fsys, c.path)
		if err != nil {
			continue
		}
		if !c.gz {
			return raw, true, nil
		}
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false, fmt.Errorf("gunzip %s: %w", c.path, err)
		}
		out, readErr := io.ReadAll(gr)
		closeErr := gr.Close()
		if readErr != nil {
			return nil, false, fmt.Errorf("read gunzipped %s: %w", c.path, readErr)
		}
		if closeErr != nil {
			return nil, false, fmt.Errorf("close gunzip %s: %w", c.path, closeErr)
		}
		return out, true, nil
	}
	return nil, false, nil
}
