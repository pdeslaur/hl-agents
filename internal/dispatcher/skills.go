package dispatcher

import (
	"os"
	"path"
	"path/filepath"

	"github.com/pdeslaur/hl-agents/internal/runner"
	"github.com/pdeslaur/hl-agents/internal/skill"
)

// runSkills are the skills written for one run.
type runSkills struct {
	// dir holds one folder per skill. The run removes it once it's over.
	dir       string
	guestPath string
	names     []string
}

// openSkills writes p's skills to a folder of their own, so a later apply
// doesn't change a run that has started, or returns nil when p's agent has
// none. The folder is under the fleet's state directory, or the system's
// temporary one without it.
func (s *Server) openSkills(p *preparedRun) (*runSkills, error) {
	if len(p.agent.Skills) == 0 {
		return nil, nil
	}
	root := os.TempDir()
	if s.Config.StateDir != "" {
		root = s.Config.StateDir
	}
	dir, err := skill.Write(filepath.Join(root, "skills"), p.label+"-", p.agent.Skills)
	if err != nil {
		return nil, err
	}
	return &runSkills{dir: dir, guestPath: p.cli.SkillsPath(), names: skill.Names(p.agent.Skills)}, nil
}

// mounts mounts each skill's folder at its own folder in the guest, so skills
// already in the image keep working.
func (r *runSkills) mounts() []runner.Mount {
	if r == nil {
		return nil
	}
	out := make([]runner.Mount, 0, len(r.names))
	for _, name := range r.names {
		out = append(out, runner.Mount{
			Name:      "skill folder",
			HostPath:  filepath.Join(r.dir, name),
			GuestPath: path.Join(r.guestPath, name),
			ReadOnly:  true,
			Relabel:   runner.RelabelPrivate,
		})
	}
	return out
}
