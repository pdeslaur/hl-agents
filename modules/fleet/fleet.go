// Package fleet is an hl host module that deploys crun-krun, a lingering Rex
// Server, and the hl-agentd dispatcher on a host. Its options are #Fleet in
// fleet.cue.
package fleet

import (
	"embed"
	"encoding/json"
	"fmt"
	"path"

	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
)

func init() {
	modules.Register("agents.fleet", func() any { return new(Fleet) })
}

//go:embed templates/*.tmpl
var files embed.FS

var tmpl = modules.Templates(files)

// OAuthMount mirrors #OAuthMount in fleet.cue.
type OAuthMount struct {
	HostPath  string `json:"hostPath"`
	GuestPath string `json:"guestPath"`
}

// Agent mirrors #Agent in fleet.cue.
type Agent struct {
	Image      string      `json:"image"`
	Command    []string    `json:"command"`
	Repos      []string    `json:"repos"`
	TTL        string      `json:"ttl"`
	DailyCap   int         `json:"dailyCap"`
	KeepOpen   bool        `json:"keepOpen"`
	OAuth      *OAuthMount `json:"oauth,omitempty"`
	AllowHosts []string    `json:"allowHosts,omitempty"`
	Schedule   string      `json:"schedule,omitempty"`
}

// Fleet mirrors #Fleet in fleet.cue.
type Fleet struct {
	User       string           `json:"user"`
	UID        int              `json:"uid"`
	Home       string           `json:"home"`
	Network    string           `json:"network"`
	ProxyPort         int              `json:"proxyPort"`
	ProxyImage        string           `json:"proxyImage"`
	Tailscale         bool             `json:"tailscale"`
	TailscaleHostname string           `json:"tailscaleHostname,omitempty"`
	Rex               bundle.Artifact  `json:"rex"`
	Dispatcher *bundle.Artifact `json:"dispatcher,omitempty"`
	Agents     map[string]Agent `json:"agents"`
}

// Config is the compiled policy written to <home>/config/fleet.json for
// hl-agentd and hl-agents-proxy.
type Config struct {
	Host      string           `json:"host"`
	Network   string           `json:"network"`
	ProxyPort int              `json:"proxyPort"`
	WorkDir   string           `json:"workDir"`
	StateDir  string           `json:"stateDir"`
	Agents    map[string]Agent `json:"agents"`
}

// Render configures crun-krun, the lingering agents user, Rex Server, the
// compiled fleet.json policy, and the hl-agentd user systemd service.
func (f *Fleet) Render(h modules.Host, b *modules.Builder) error {
	if h.Platform.Init != bundle.Systemd {
		return fmt.Errorf("agents.fleet requires systemd, host %s uses %s", h.Name, h.Platform.Init)
	}

	b.Package("podman")
	b.Package("crun-krun")
	b.Package("git-core")

	owner := fmt.Sprintf("%s:%s", f.User, f.User)
	b.User(bundle.User{
		Name:   f.User,
		UID:    f.UID,
		GID:    f.UID,
		Home:   f.Home,
		Shell:  "/bin/sh",
		Linger: true,
	})

	binDir := path.Join(f.Home, "bin")
	cfgDir := path.Join(f.Home, "config")
	stateDir := path.Join(f.Home, "state")
	workDir := path.Join(f.Home, "worktrees")
	unitDir := path.Join(f.Home, ".config", "systemd", "user")
	quadletDir := path.Join(f.Home, ".config", "containers", "systemd")

	b.Dir(bundle.Dir{Path: f.Home, Owner: owner, Mode: 0o700})
	for _, dir := range []string{binDir, cfgDir, stateDir, workDir} {
		b.Dir(bundle.Dir{Path: dir, Owner: owner, Mode: 0o750})
	}
	for _, dir := range []string{
		path.Join(f.Home, ".config"),
		path.Join(f.Home, ".config", "systemd"),
		unitDir,
		path.Join(f.Home, ".config", "containers"),
		quadletDir,
	} {
		b.Dir(bundle.Dir{Path: dir, Owner: owner, Mode: 0o755})
	}

	rexPath := "/usr/local/bin/rex"
	rexArt := f.Rex
	b.File(bundle.File{
		Path:     rexPath,
		Owner:    modules.RootOwner,
		Mode:     0o755,
		Unit:     "rex-server.service",
		Artifact: &rexArt,
	})

	agentdPath := path.Join(binDir, "hl-agentd")
	if f.Dispatcher != nil {
		art := *f.Dispatcher
		b.File(bundle.File{
			Path:     agentdPath,
			Owner:    owner,
			Mode:     0o755,
			Unit:     "hl-agentd.service",
			Artifact: &art,
		})
		ctlArt := *f.Dispatcher
		ctlArt.Extract = "hl-agentctl"
		b.File(bundle.File{
			Path:     path.Join(binDir, "hl-agentctl"),
			Owner:    owner,
			Mode:     0o755,
			Artifact: &ctlArt,
		})
	}

	cfg := Config{
		Host:      h.Name,
		Network:   f.Network,
		ProxyPort: f.ProxyPort,
		WorkDir:   workDir,
		StateDir:  stateDir,
		Agents:    f.Agents,
	}
	rawCfg, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal fleet config: %w", err)
	}
	rawCfg = append(rawCfg, '\n')

	cfgPath := path.Join(cfgDir, "fleet.json")
	b.File(bundle.File{
		Path:  cfgPath,
		Owner: owner,
		Mode:  0o644,
		Unit:  "hl-agentd.service",
		Parts: []bundle.Part{bundle.Text(string(rawCfg))},
	})

	userMgr := &bundle.Manager{Init: bundle.Systemd, User: f.User}
	netUnit := f.Network + "-network.service"
	egressNetUnit := f.Network + "-egress-network.service"
	proxyUnit := "hl-agents-proxy.service"

	tsHost := f.TailscaleHostname
	if tsHost == "" {
		tsHost = h.Name + "-agents"
	}

	tmplData := struct {
		RexPath           string
		AgentdPath        string
		ConfigPath        string
		Network           string
		ProxyImage        string
		ProxyPort         int
		SockPath          string
		Tailscale         bool
		TailscaleHostname string
	}{
		RexPath:           rexPath,
		AgentdPath:        agentdPath,
		ConfigPath:        cfgPath,
		Network:           f.Network,
		ProxyImage:        f.ProxyImage,
		ProxyPort:         f.ProxyPort,
		SockPath:          path.Join(f.Home, "hl-agentd.sock"),
		Tailscale:         f.Tailscale,
		TailscaleHostname: tsHost,
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(quadletDir, f.Network+".network"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    netUnit,
		Reloads: userMgr,
	}, tmpl, "hl-agents.network.tmpl", tmplData); err != nil {
		return fmt.Errorf("render %s.network: %w", f.Network, err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(quadletDir, f.Network+"-egress.network"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    egressNetUnit,
		Reloads: userMgr,
	}, tmpl, "hl-agents-egress.network.tmpl", tmplData); err != nil {
		return fmt.Errorf("render %s-egress.network: %w", f.Network, err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(quadletDir, "hl-agents-proxy.container"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    proxyUnit,
		Reloads: userMgr,
	}, tmpl, "hl-agents-proxy.container.tmpl", tmplData); err != nil {
		return fmt.Errorf("render hl-agents-proxy.container: %w", err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(unitDir, "rex-server.service"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    "rex-server.service",
		Reloads: userMgr,
	}, tmpl, "rex-server.service.tmpl", tmplData); err != nil {
		return fmt.Errorf("render rex-server.service: %w", err)
	}

	if err := b.Template(bundle.File{
		Path:    path.Join(unitDir, "hl-agentd.service"),
		Owner:   owner,
		Mode:    0o644,
		Unit:    "hl-agentd.service",
		Reloads: userMgr,
	}, tmpl, "hl-agentd.service.tmpl", tmplData); err != nil {
		return fmt.Errorf("render hl-agentd.service: %w", err)
	}

	// Quadlet generates the network and proxy units; their [Install] sections
	// enable them during daemon-reload.
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     netUnit,
		OnChange: bundle.Restart,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     egressNetUnit,
		OnChange: bundle.Restart,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     proxyUnit,
		OnChange: bundle.Restart,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     "rex-server.service",
		OnChange: bundle.Restart,
		Enable:   true,
	})
	b.Unit(bundle.Unit{
		Manager:  *userMgr,
		Name:     "hl-agentd.service",
		OnChange: bundle.Restart,
		Enable:   true,
	})

	return nil
}
