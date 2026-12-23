package githubreviews

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/pdeslaur/hl-agents/internal/statefile"
)

// unpublishedResult is the result of a review that has ended, for a check that GitHub still shows in progress.
type unpublishedResult struct {
	Repo   string      `json:"repo"`
	Review savedReview `json:"review"`
	Check  Check       `json:"check"`
}

// unpublishedStore keeps the unpublished results of all agents in a JSON file, oldest first. A check name has one
// result per commit at most.
type unpublishedStore struct {
	mu      sync.Mutex
	path    string
	results []unpublishedResult
}

// unpublishedFile isn't in ReviewsRoot, because the dispatcher deletes what no run uses there.
func unpublishedFile(stateDir string) string {
	return filepath.Join(stateDir, "checks", "unpublished.json")
}

func openUnpublished(path string) (*unpublishedStore, error) {
	s := &unpublishedStore{path: path}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read unpublished reviews %s: %w", path, err)
	}
	if err := json.Unmarshal(raw, &s.results); err != nil {
		return nil, fmt.Errorf("parse unpublished reviews %s: %w", path, err)
	}
	return s, nil
}

func (s *unpublishedStore) has(repo, commit, checkName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.indexLocked(repo, commit, checkName) >= 0
}

func (s *unpublishedStore) list() []unpublishedResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.results)
}

// add saves res, unless its commit already has a result.
func (s *unpublishedStore) add(res unpublishedResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexLocked(res.Repo, res.Review.Commit, res.Review.CheckName) >= 0 {
		return nil
	}
	return s.saveLocked(append(slices.Clone(s.results), res))
}

func (s *unpublishedStore) remove(res unpublishedResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(res.Repo, res.Review.Commit, res.Review.CheckName)
	if i < 0 {
		return nil
	}
	return s.saveLocked(slices.Delete(slices.Clone(s.results), i, i+1))
}

func (s *unpublishedStore) indexLocked(repo, commit, checkName string) int {
	return slices.IndexFunc(s.results, func(r unpublishedResult) bool {
		return r.Repo == repo && r.Review.Commit == commit && r.Review.CheckName == checkName
	})
}

func (s *unpublishedStore) saveLocked(results []unpublishedResult) error {
	if err := statefile.WriteJSON(s.path, results, 0o700, 0o600); err != nil {
		return fmt.Errorf("save unpublished reviews: %w", err)
	}
	s.results = results
	return nil
}
