package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// Handler returns the HTTP handler for the dispatcher API.
func (s *Server) Handler(baseCtx context.Context) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /agents", s.handleListAgents)
	mux.HandleFunc("GET /runs", s.handleListRuns)
	mux.HandleFunc("GET /groups/{key}", s.handleGroupRuns)
	mux.HandleFunc("POST /runs", func(w http.ResponseWriter, r *http.Request) {
		s.handleDispatch(baseCtx, w, r)
	})
	mux.HandleFunc("POST /interactive", func(w http.ResponseWriter, r *http.Request) {
		s.handleInteractive(baseCtx, w, r)
	})
	mux.HandleFunc("POST /reconcile", func(w http.ResponseWriter, r *http.Request) {
		s.handleReconcile(baseCtx, w, r)
	})
	return mux
}

func (s *Server) handleListAgents(w http.ResponseWriter, _ *http.Request) {
	counts := map[string]int{}
	if s.Quotas != nil {
		counts = s.Quotas.Counts()
	}
	s.mu.Lock()
	out := make(map[string]AgentStatus, len(s.Config.Agents))
	for name, a := range s.Config.Agents {
		st := AgentStatus{
			Agent:     a,
			UsedToday: counts[name],
			Running:   s.runs.isRunning(name),
		}
		if pause, ok := s.paused(name); ok {
			st.Paused = &pause
		}
		out[name] = st
	}
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) handleListRuns(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.runs.list())
}

func (s *Server) handleGroupRuns(w http.ResponseWriter, r *http.Request) {
	g, err := s.readGroup(r.PathValue("key"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(g)
}

func (s *Server) handleDispatch(baseCtx context.Context, w http.ResponseWriter, r *http.Request) {
	var req DispatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if req.Async {
		rec, err := s.DispatchAsync(baseCtx, req)
		if err != nil {
			writeDispatchError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(rec)
		return
	}

	rec, err := s.Dispatch(r.Context(), req)
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

// handleInteractive has an endpoint of its own, so that an hl-agentd without
// interactive runs refuses the request instead of starting another kind of run.
func (s *Server) handleInteractive(baseCtx context.Context, w http.ResponseWriter, r *http.Request) {
	var req InteractiveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rec, err := s.DispatchInteractive(baseCtx, req)
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

func (s *Server) handleReconcile(baseCtx context.Context, w http.ResponseWriter, r *http.Request) {
	var req ReconcileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if req.Async {
		ctx = baseCtx
	}
	rec, err := s.Reconcile(ctx, req.Agent, req.Async)
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	if rec == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if req.Async {
		w.WriteHeader(http.StatusAccepted)
	}
	_ = json.NewEncoder(w).Encode(rec)
}

func writeDispatchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrQuotaExceeded), errors.Is(err, ErrUsageLimitReached):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	case errors.Is(err, errUnknownAgent):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, errInvalidRequest):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
