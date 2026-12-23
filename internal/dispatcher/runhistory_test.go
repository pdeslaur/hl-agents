package dispatcher

import (
	"fmt"
	"testing"
)

func TestRunHistoryDropsOldestWhileGoing(t *testing.T) {
	var h runHistory
	oldest := &RunRecord{Agent: "old", Label: "oldest", Status: "running"}
	h.start(oldest)
	for i := range maxRunHistory {
		h.start(&RunRecord{Agent: "new", Label: fmt.Sprint(i), Status: "running"})
	}

	runs := h.list()
	if len(runs) != maxRunHistory {
		t.Fatalf("%d runs, want %d", len(runs), maxRunHistory)
	}
	if first, last := runs[0].Label, runs[len(runs)-1].Label; first != fmt.Sprint(maxRunHistory-1) || last != "0" {
		t.Errorf("runs go from %q to %q, want from %d to 0", first, last, maxRunHistory-1)
	}

	if !h.isRunning("old") {
		t.Error("agent of the dropped run isn't running, want running until its end")
	}
	h.update(oldest, func(r *RunRecord) { r.Status = "succeeded" })
	if got := h.copyOf(oldest).Status; got != "succeeded" {
		t.Errorf("status of the dropped run = %q, want succeeded", got)
	}
	if !h.isRunning("old") {
		t.Error("agent isn't running once its run has a result, want running until its end")
	}
	h.end(oldest)
	if h.isRunning("old") {
		t.Error("agent is running after its only run ended")
	}
}

func TestRunHistoryCountsRunsOfAnAgent(t *testing.T) {
	var h runHistory
	a, b := &RunRecord{Agent: "worker"}, &RunRecord{Agent: "worker"}
	h.start(a)
	h.start(b)
	h.end(a)
	if !h.isRunning("worker") {
		t.Error("agent isn't running with one of its two runs going")
	}
	h.end(b)
	if h.isRunning("worker") {
		t.Error("agent is running after both runs ended")
	}
}

func TestRunHistoryFindsRuns(t *testing.T) {
	var h runHistory
	rec := &RunRecord{Agent: "worker", Status: "running", ContainerName: "c1"}
	h.start(rec)
	h.update(rec, func(r *RunRecord) { r.SessionID = "session:1" })

	got, ok := h.bySession("session:1")
	if !ok || got.ContainerName != "c1" {
		t.Errorf("bySession(session:1) = %+v, %v; want the run in c1", got, ok)
	}
	if got, ok := h.bySession("session:2"); ok {
		t.Errorf("bySession(session:2) = %+v, want none", got)
	}
	if !h.inProgress("c1") || h.inProgress("c2") {
		t.Errorf("inProgress = %v for c1 and %v for c2, want true and false", h.inProgress("c1"), h.inProgress("c2"))
	}
	h.update(rec, func(r *RunRecord) { r.Status = "failed" })
	if h.inProgress("c1") {
		t.Error("run in c1 is in progress after it failed")
	}
	if got.Status != "running" {
		t.Errorf("earlier copy has status %q, want it unchanged", got.Status)
	}
}
