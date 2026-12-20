// Package quota tracks and persists per-agent daily run limits.
package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type diskState struct {
	Date   string         `json:"date"`
	Counts map[string]int `json:"counts"`
}

// Store persists daily per-agent run counts in a JSON file.
type Store struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
	st   diskState
}

// Open loads or initializes a quota Store at path.
func Open(path string) (*Store, error) {
	return openWithClock(path, time.Now)
}

func openWithClock(path string, now func() time.Time) (*Store, error) {
	s := &Store{
		path: path,
		now:  now,
		st: diskState{
			Date:   now().UTC().Format(time.DateOnly),
			Counts: map[string]int{},
		},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read quota file %s: %w", path, err)
	}
	var loaded diskState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, fmt.Errorf("parse quota file %s: %w", path, err)
	}
	if loaded.Date == s.st.Date && loaded.Counts != nil {
		s.st = loaded
	}
	return s, nil
}

// TryConsume increments agent's count for today if it is below dailyCap.
// A dailyCap <= 0 means unlimited. It returns the updated count and whether
// the run is allowed.
func (s *Store) TryConsume(agent string, dailyCap int) (int, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.rolloverLocked()
	used := s.st.Counts[agent]
	if dailyCap > 0 && used >= dailyCap {
		return used, false, nil
	}
	s.st.Counts[agent] = used + 1
	if err := s.saveLocked(); err != nil {
		s.st.Counts[agent] = used
		return used, false, err
	}
	return used + 1, true, nil
}

// Reset sets key's count for today back to zero.
func (s *Store) Reset(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.rolloverLocked()
	used, ok := s.st.Counts[key]
	if !ok {
		return nil
	}
	delete(s.st.Counts, key)
	if err := s.saveLocked(); err != nil {
		s.st.Counts[key] = used
		return err
	}
	return nil
}

// Day returns the UTC date that counts are kept for now, to pass to GiveBack.
func (s *Store) Day() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.rolloverLocked()
	return s.st.Date
}

// GiveBack takes one off key's count, if day, from Day, is still today. A
// count from an earlier day is already gone, and a count never goes below
// zero.
func (s *Store) GiveBack(key, day string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.rolloverLocked()
	used := s.st.Counts[key]
	if s.st.Date != day || used <= 0 {
		return nil
	}
	if used == 1 {
		delete(s.st.Counts, key)
	} else {
		s.st.Counts[key] = used - 1
	}
	if err := s.saveLocked(); err != nil {
		s.st.Counts[key] = used
		return err
	}
	return nil
}

// Counts returns a snapshot of today's run counts by agent.
func (s *Store) Counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.rolloverLocked()
	out := make(map[string]int, len(s.st.Counts))
	for k, v := range s.st.Counts {
		out[k] = v
	}
	return out
}

func (s *Store) rolloverLocked() {
	today := s.now().UTC().Format(time.DateOnly)
	if s.st.Date != today {
		s.st.Date = today
		s.st.Counts = map[string]int{}
	}
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return fmt.Errorf("create quota dir: %w", err)
	}
	raw, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o640); err != nil {
		return fmt.Errorf("write quota temp file: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return fmt.Errorf("rename quota file: %w", err)
	}
	return nil
}
