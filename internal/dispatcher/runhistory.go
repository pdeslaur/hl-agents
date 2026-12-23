package dispatcher

import (
	"slices"
	"sync"
)

const maxRunHistory = 100

// runHistory knows the last maxRunHistory runs, and how many runs each agent
// has going. The zero value is empty and ready to use.
type runHistory struct {
	mu sync.Mutex
	// runs are oldest first. A run can drop out while it's still going.
	runs []*RunRecord
	// running counts each agent's runs until end, which is later than their
	// status says: it includes the cleanup.
	running map[string]int
}

// start adds rec. From then on, change it with update and read what can change
// with copyOf.
func (h *runHistory) start(rec *RunRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running == nil {
		h.running = map[string]int{}
	}
	h.running[rec.Agent]++
	h.runs = append(h.runs, rec)
	if len(h.runs) > maxRunHistory {
		h.runs = h.runs[len(h.runs)-maxRunHistory:]
	}
}

// end stops counting rec's run as going.
func (h *runHistory) end(rec *RunRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running[rec.Agent] > 0 {
		h.running[rec.Agent]--
	}
}

// update calls change with rec, which may have dropped out of the history.
// change can't use the history.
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

// bySession returns a copy of the run in the Rex session id.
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

func (h *runHistory) isRunning(agent string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running[agent] > 0
}

// inProgress reports whether the run in container has no result yet.
func (h *runHistory) inProgress(container string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.runs, func(r *RunRecord) bool {
		return r.ContainerName == container && r.Status == "running"
	})
}
