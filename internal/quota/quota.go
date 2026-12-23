// Package quota tracks and persists when agents started runs, and the daily attempts on their work items.
package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pdeslaur/hl-agents/internal/statefile"
)

// Window allows up to Limit runs, 1 or more, in any period as long as Per.
type Window struct {
	Limit int
	Per   time.Duration
}

type diskState struct {
	// Date is the UTC day of Counts, which has the attempts by key.
	Date   string         `json:"date"`
	Counts map[string]int `json:"counts"`
	// Runs has the start times of each agent's runs, oldest first.
	Runs map[string][]time.Time `json:"runs"`
}

// Store persists the start times of runs and the daily attempts in a JSON file.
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
			Runs:   map[string][]time.Time{},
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
	if loaded.Runs == nil {
		fi, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("read quota file %s: %w", path, err)
		}
		loaded.Runs = takeUndatedRuns(loaded.Counts, fi.ModTime())
	}
	s.st.Runs = loaded.Runs
	if loaded.Date == s.st.Date && loaded.Counts != nil {
		s.st.Counts = loaded.Counts
	}
	return s, nil
}

// takeUndatedRuns moves the runs out of the counts of a file that has no start times. They count as started at saved,
// when the file was written, because none started later. Only attempt keys have spaces.
func takeUndatedRuns(counts map[string]int, saved time.Time) map[string][]time.Time {
	runs := map[string][]time.Time{}
	for key, n := range counts {
		if !strings.Contains(key, " ") {
			runs[key] = slices.Repeat([]time.Time{saved}, n)
			delete(counts, key)
		}
	}
	return runs
}

// StartRun counts a run of agent that starts now if every window has room. Otherwise, it returns when they all will.
func (s *Store) StartRun(agent string, windows []Window) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	starts := s.st.Runs[agent]
	if next := nextSlot(starts, windows, now); !next.IsZero() {
		return next, nil
	}
	var longest time.Duration
	for _, w := range windows {
		longest = max(longest, w.Per)
	}
	kept := slices.DeleteFunc(slices.Clone(starts), func(t time.Time) bool { return !t.Add(longest).After(now) })
	// Round drops the monotonic clock, which stops while the host sleeps.
	kept = append(kept, now.UTC().Round(0))
	slices.SortFunc(kept, time.Time.Compare)
	s.st.Runs[agent] = kept
	if err := s.saveLocked(); err != nil {
		s.st.Runs[agent] = starts
		return time.Time{}, err
	}
	return time.Time{}, nil
}

// NextSlot returns when every window has room for a run of agent, or the zero time when they do now.
func (s *Store) NextSlot(agent string, windows []Window) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return nextSlot(s.st.Runs[agent], windows, s.now())
}

func nextSlot(starts []time.Time, windows []Window, now time.Time) time.Time {
	var next time.Time
	for _, w := range windows {
		// The window has room once this run is out of it, also when it holds more than Limit runs.
		i := len(starts) - w.Limit
		if i < 0 {
			continue
		}
		if opens := starts[i].Add(w.Per); opens.After(now) && opens.After(next) {
			next = opens
		}
	}
	return next
}

// Used returns how many runs of agent each window holds now.
func (s *Store) Used(agent string, windows []Window) []int {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	used := make([]int, len(windows))
	for i, w := range windows {
		for _, start := range s.st.Runs[agent] {
			if start.Add(w.Per).After(now) {
				used[i]++
			}
		}
	}
	return used
}

// AddAttempt adds one to key's count for today.
func (s *Store) AddAttempt(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.rolloverLocked()
	s.st.Counts[key]++
	if err := s.saveLocked(); err != nil {
		s.st.Counts[key]--
		return err
	}
	return nil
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

// GiveBack takes one off key's count, never below zero, if day, from Day, is still today.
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

// Counts returns a snapshot of today's attempts by key.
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
	if err := statefile.WriteJSON(s.path, s.st, 0o750, 0o640); err != nil {
		return fmt.Errorf("save quota file: %w", err)
	}
	return nil
}
