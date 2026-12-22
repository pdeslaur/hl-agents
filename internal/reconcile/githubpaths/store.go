package githubpaths

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/pdeslaur/hl-agents/internal/statefile"
)

// Audit records the last completed audit of one repository path.
type Audit struct {
	Repo      string    `json:"repo"`
	Path      string    `json:"path"`
	TreeSHA   string    `json:"treeSha"`
	Commit    string    `json:"commit,omitempty"`
	AuditedAt time.Time `json:"auditedAt"`
}

// LookupFunc returns the last completed audit for repo and path, if any.
type LookupFunc func(repo, path string) (Audit, bool)

// Store persists the last completed audit of each repository path in a JSON file.
type Store struct {
	mu      sync.Mutex
	path    string
	records map[string]Audit
}

func auditKey(repo, p string) string {
	return repo + "\x00" + p
}

// OpenStore loads or initializes a Store at filePath.
func OpenStore(filePath string) (*Store, error) {
	s := &Store{
		path:    filePath,
		records: map[string]Audit{},
	}
	raw, err := os.ReadFile(filePath)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read path audit state %s: %w", filePath, err)
	}
	var list []Audit
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse path audit state %s: %w", filePath, err)
	}
	for _, rec := range list {
		s.records[auditKey(rec.Repo, rec.Path)] = rec
	}
	return s, nil
}

// Get returns the last completed audit for repo and p.
func (s *Store) Get(repo, p string) (Audit, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[auditKey(repo, p)]
	return rec, ok
}

// Record persists a completed audit for repo and p with treeSHA, read from commit, at time at.
func (s *Store) Record(repo, p, treeSHA, commit string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := auditKey(repo, p)
	old, had := s.records[k]
	s.records[k] = Audit{
		Repo:      repo,
		Path:      p,
		TreeSHA:   treeSHA,
		Commit:    commit,
		AuditedAt: at.UTC(),
	}
	if err := s.saveLocked(); err != nil {
		if had {
			s.records[k] = old
		} else {
			delete(s.records, k)
		}
		return err
	}
	return nil
}

func (s *Store) saveLocked() error {
	list := make([]Audit, 0, len(s.records))
	for _, rec := range s.records {
		list = append(list, rec)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Repo != list[j].Repo {
			return list[i].Repo < list[j].Repo
		}
		return list[i].Path < list[j].Path
	})
	if err := statefile.WriteJSON(s.path, list, 0o700, 0o600); err != nil {
		return fmt.Errorf("save path audit state file: %w", err)
	}
	return nil
}
