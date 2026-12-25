package dispatcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/pdeslaur/hl-agents/internal/discovery"
)

const maxEventBytes = 64 << 10

// EventHandler returns the HTTP handler for the event socket, which only accepts CloudEvents. It can't tell who sent an
// event, so an event only makes hl-agentd look at GitHub. It refuses events until RunQueue is called.
func (s *Server) EventHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /events", s.handleEvent)
	return mux
}

func (s *Server) handleEvent(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEventBytes))
	if err != nil {
		status := http.StatusBadRequest
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), status)
		return
	}
	change, err := parseEvent(r.Header, data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if change != nil {
		s.mu.Lock()
		poller := s.poller
		s.mu.Unlock()
		if poller == nil {
			http.Error(w, "not looking for work on GitHub", http.StatusServiceUnavailable)
			return
		}
		if !poller.Offer(*change) {
			http.Error(w, "too many events are waiting", http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

// parseEvent returns what a CloudEvent in binary mode says has changed, or nil when its type is unknown.
func parseEvent(header http.Header, data []byte) (*discovery.Change, error) {
	if v := header.Get("ce-specversion"); v != "1.0" {
		return nil, fmt.Errorf("ce-specversion is %q, want 1.0", v)
	}
	for _, name := range []string{"ce-id", "ce-source", "ce-type"} {
		if header.Get(name) == "" {
			return nil, fmt.Errorf("%s is required", name)
		}
	}
	change := discovery.Change{Repo: header.Get("ce-subject")}
	switch header.Get("ce-type") {
	case "github.issues":
	case "github.pull_request", "github.pull_request_review":
		change.PullRequest = true
	default:
		return nil, nil
	}
	owner, name, _ := strings.Cut(change.Repo, "/")
	if owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf(`ce-subject %q is not in "owner/name" form`, change.Repo)
	}
	var item struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(data, &item); err != nil {
		return nil, fmt.Errorf("parse data: %w", err)
	}
	if item.Number <= 0 {
		return nil, errors.New("data has no valid number")
	}
	change.Number = item.Number
	return &change, nil
}
