package githubissues

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/pdeslaur/hl-agents/internal/statefile"
)

// Question is a question an agent asked on an issue, until it's answered,
// withdrawn or the issue is closed.
type Question struct {
	Agent string `json:"agent"`
	Repo  string `json:"repo"`
	Issue int    `json:"issue"`
	// Nonce marks the question's comment, to find it again if hl-agentd
	// stopped before it saved the comment's ID.
	Nonce string `json:"nonce"`
	// Text is the sanitized question, kept until it's posted.
	Text string `json:"text,omitempty"`
	// Options are the sanitized options, if the question has any. They're
	// kept once it's posted, to read "/answer N" as option N.
	Options []string `json:"options,omitempty"`
	// Recommendation is the number of the recommended option, from 1.
	Recommendation int       `json:"recommendation,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	// FailedPosts counts the attempts to post the question that failed.
	FailedPosts int `json:"failedPosts,omitempty"`

	// CommentID is the question's comment, 0 until it's posted.
	CommentID  int64     `json:"commentId,omitempty"`
	CommentURL string    `json:"commentUrl,omitempty"`
	PostedAt   time.Time `json:"postedAt,omitzero"`
}

// Posted reports whether q's comment is on the issue.
func (q Question) Posted() bool { return q.CommentID != 0 }

// QuestionKey identifies the issue a question is on. An issue has one question at most.
func QuestionKey(repo string, issue int) string {
	return repo + "#" + strconv.Itoa(issue)
}

// Key returns QuestionKey(q.Repo, q.Issue).
func (q Question) Key() string { return QuestionKey(q.Repo, q.Issue) }

// QuestionStore keeps the open questions in a JSON file, so they outlive a restart.
type QuestionStore struct {
	mu   sync.Mutex
	path string
	qs   map[string]Question
}

// OpenQuestions loads or initializes a QuestionStore at path.
func OpenQuestions(path string) (*QuestionStore, error) {
	s := &QuestionStore{path: path, qs: map[string]Question{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read questions file %s: %w", path, err)
	}
	var list []Question
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse questions file %s: %w", path, err)
	}
	for _, q := range list {
		s.qs[q.Key()] = q
	}
	return s, nil
}

// Add saves q unless its issue already has a question, and reports whether it
// did.
func (s *QuestionStore) Add(q Question) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.qs[q.Key()]; ok {
		return false, nil
	}
	s.qs[q.Key()] = q
	if err := s.saveLocked(); err != nil {
		delete(s.qs, q.Key())
		return false, err
	}
	return true, nil
}

// Update replaces the question on q's issue.
func (s *QuestionStore) Update(q Question) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.qs[q.Key()]
	s.qs[q.Key()] = q
	if err := s.saveLocked(); err != nil {
		if had {
			s.qs[q.Key()] = old
		} else {
			delete(s.qs, q.Key())
		}
		return err
	}
	return nil
}

// Delete removes the question on repo's issue, if there's one.
func (s *QuestionStore) Delete(repo string, issue int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := QuestionKey(repo, issue)
	old, ok := s.qs[k]
	if !ok {
		return nil
	}
	delete(s.qs, k)
	if err := s.saveLocked(); err != nil {
		s.qs[k] = old
		return err
	}
	return nil
}

// Get returns the question on repo's issue.
func (s *QuestionStore) Get(repo string, issue int) (Question, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, ok := s.qs[QuestionKey(repo, issue)]
	return q, ok
}

// List returns agent's questions, oldest first.
func (s *QuestionStore) List(agent string) []Question {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Question
	for _, q := range s.qs {
		if q.Agent == agent {
			out = append(out, q)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *QuestionStore) saveLocked() error {
	list := make([]Question, 0, len(s.qs))
	for _, q := range s.qs {
		list = append(list, q)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Key() < list[j].Key() })
	if err := statefile.WriteJSON(s.path, list, 0o700, 0o600); err != nil {
		return fmt.Errorf("save questions file: %w", err)
	}
	return nil
}
