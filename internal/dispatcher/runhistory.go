package dispatcher

import (
	"slices"
	"sync"
)

const maxRunHistory = 100

// runHistory knows the last maxRunHistory runs, and which runs are going. The zero value is ready to use.
type runHistory struct {
	mu sync.Mutex
	// runs are oldest first. A run can drop out while it's still going.
	runs []*RunRecord
	// going has every run until end, which is later than its status says: it includes the cleanup.
	going map[*RunRecord]bool
}

// start adds rec. From then on, change it with update and read what can change with copyOf.
func (h *runHistory) start(rec *RunRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.going == nil {
		h.going = map[*RunRecord]bool{}
	}
	h.going[rec] = true
	h.runs = append(h.runs, rec)
	if len(h.runs) > maxRunHistory {
		h.runs = h.runs[len(h.runs)-maxRunHistory:]
	}
}

func (h *runHistory) end(rec *RunRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.going, rec)
}

// update calls change with rec, which may have dropped out of the history. change can't use the history.
func (h *runHistory) update(rec *RunRecord, change func(*RunRecord)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(rec)
}

// copyOf returns rec as it is now. It may have dropped out of the history.
func (h *runHistory) copyOf(rec *RunRecord) RunRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return *rec
}

// list returns copies of the runs, newest first.
func (h *runHistory) list() []RunRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]RunRecord, 0, len(h.runs))
	for _, r := range slices.Backward(h.runs) {
		out = append(out, *r)
	}
	return out
}

func (h *runHistory) bySession(id string) (RunRecord, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.runs {
		if r.SessionID == id {
			return *r, true
		}
	}
	return RunRecord{}, false
}

func (h *runHistory) isRunning(agent string) bool { return h.count(agent) > 0 }

// count returns how many runs agent has going.
func (h *runHistory) count(agent string) int {
	return h.countFunc(agent, func(string, string) bool { return true })
}

// countFunc returns how many runs agent has going whose repo and label match.
func (h *runHistory) countFunc(agent string, match func(repo, label string) bool) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for rec := range h.going {
		if rec.Agent == agent && match(rec.Repo, rec.Label) {
			n++
		}
	}
	return n
}

// inProgress reports whether the run in container has no result yet.
func (h *runHistory) inProgress(container string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.runs, func(r *RunRecord) bool {
		return r.ContainerName == container && r.Status == "running"
	})
}
