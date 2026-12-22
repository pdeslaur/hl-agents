package dispatcher

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/pdeslaur/hl-agents/internal/harness"
	"github.com/pdeslaur/hl-agents/internal/runner"
)

// runFiles are the read-only guest files written for one run.
type runFiles struct {
	// dir holds the files written for the run. The run removes it once it's over.
	dir    string
	mounts []runner.Mount
}

// openGuestFiles writes the files p's CLI asks for to a folder of their own,
// or returns nil when it asks for none. The folder is under the fleet's state
// directory, or the system's temporary one without it.
func (s *Server) openGuestFiles(p *preparedRun, opts harness.Options) (*runFiles, error) {
	files, err := p.cli.GuestFiles(opts)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, nil
	}
	root := os.TempDir()
	if s.Config.StateDir != "" {
		root = s.Config.StateDir
	}
	filesRoot := filepath.Join(root, "files")
	if err := os.MkdirAll(filesRoot, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(filesRoot, p.label+"-")
	if err != nil {
		return nil, err
	}
	guestPaths := slices.Sorted(maps.Keys(files))
	mounts := make([]runner.Mount, 0, len(guestPaths))
	for i, guestPath := range guestPaths {
		hostPath := filepath.Join(dir, fmt.Sprintf("%d", i))
		// Readable by any user in the guest; dir itself stays private.
		if err := os.WriteFile(hostPath, files[guestPath], 0o644); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		mounts = append(mounts, runner.Mount{
			Name:      "file",
			HostPath:  hostPath,
			GuestPath: guestPath,
			ReadOnly:  true,
			Relabel:   runner.RelabelPrivate,
		})
	}
	return &runFiles{dir: dir, mounts: mounts}, nil
}

func (r *runFiles) fileMounts() []runner.Mount {
	if r == nil {
		return nil
	}
	return r.mounts
}
