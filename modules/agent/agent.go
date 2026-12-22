// Package agent is an hl workload module that writes one agent's JSON configuration and reloads hl-agentd
// without restarting running microVMs.
package agent

import (
	"encoding/json"
	"fmt"
	"path"
	"text/template"

	"github.com/pdeslaur/hl-agents/modules/fleet"
	"github.com/pdeslaur/hl/bundle"
	"github.com/pdeslaur/hl/modules"
)

func init() {
	modules.Register("agents.agent", func() any { return new(Agent) })
	modules.RegisterWorkload(modules.WorkloadKind{
		Command:  "agent",
		Module:   "agents.agent",
		Short:    "Manage agentic workloads",
		Commands: commands,
	})
}

// Agent mirrors #Agent in agent.cue.
type Agent struct {
	fleet.Agent
	Name string `json:"name"`
	Host string `json:"host"`
	User string `json:"user"`
	Home string `json:"home"`
}

// Render writes <home>/config/agents/<name>.json and reloads hl-agentd with SIGHUP.
func (a *Agent) Render(h modules.Host, b *modules.Builder) error {
	if h.Platform.Init != bundle.Systemd {
		return fmt.Errorf("agents.agent requires systemd, host %s uses %s", h.Name, h.Platform.Init)
	}
	if a.Name == "" {
		return fmt.Errorf("agent name must not be empty")
	}
	if a.Prompt != "" {
		if _, err := template.New("prompt").Parse(a.Prompt); err != nil {
			return fmt.Errorf("agent %q invalid prompt template: %w", a.Name, err)
		}
	}

	if err := a.CheckQuestionIdentity(); err != nil {
		return fmt.Errorf("agent %q: %w", a.Name, err)
	}
	if err := a.CheckIssuesIdentity(); err != nil {
		return fmt.Errorf("agent %q: %w", a.Name, err)
	}
	if err := a.CheckTrigger(); err != nil {
		return fmt.Errorf("agent %q: %w", a.Name, err)
	}
	if err := a.CheckCLIs(); err != nil {
		return fmt.Errorf("agent %q: %w", a.Name, err)
	}
	if err := a.CheckSkills(); err != nil {
		return fmt.Errorf("agent %q: %w", a.Name, err)
	}
	if _, err := a.MemoryMiB(); err != nil {
		return fmt.Errorf("agent %q: %w", a.Name, err)
	}
	if _, err := a.KeepOpenTime(); err != nil {
		return fmt.Errorf("agent %q: %w", a.Name, err)
	}

	raw, err := json.MarshalIndent(a.Agent, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal agent %q config: %w", a.Name, err)
	}
	raw = append(raw, '\n')

	owner := fmt.Sprintf("%s:%s", a.User, a.User)
	b.File(bundle.File{
		Path:    path.Join(a.Home, "config", "agents", a.Name+".json"),
		Owner:   owner,
		Mode:    0o644,
		Trigger: []string{"systemctl", "--user", "-M", a.User + "@", "reload", "hl-agentd.service"},
		Parts:   []bundle.Part{bundle.Text(string(raw))},
	})
	return nil
}
