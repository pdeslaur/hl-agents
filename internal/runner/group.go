package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"github.com/chainguard-dev/clog"

	"github.com/pdeslaur/hl-agents/internal/rex"
	"github.com/pdeslaur/hl-agents/internal/statefile"
	"github.com/pdeslaur/hl-agents/internal/untrusted"
)

// Tab is where a run's terminal is in Rex.
type Tab struct {
	SessionID string
	// WindowID is Rex's ID of the tab, empty when the run has the session to itself.
	WindowID string
	BlockID  string
}

// Group is a Rex session that runs share, each in a tab of its own.
type Group struct {
	// Key identifies the group, also after a restart.
	Key string
	// Name and Title make up the session's name. Title can be untrusted text.
	Name  string
	Title string
	// TitleIsFallback has Title used only when no earlier run of the group had one.
	TitleIsFallback bool
	// Tab is the name of the run's tab.
	Tab string
}

// groupSession is the last session opened for a group. It may be gone.
type groupSession struct {
	SessionID string `json:"sessionId"`
	Title     string `json:"title,omitempty"`
}

// maxSessionName is the longest name that Rex accepts.
const maxSessionName = 128

// overviewTab is the name of the tab that lists a group's runs.
const overviewTab = "Overview"

// errNotGrouped means that a run can't share a session, and that nothing was started.
var errNotGrouped = errors.New("can't share a Rex session")

// openTab starts command in the session of the run's group, or in a session of its own when it has no group or
// the group's can't be used.
func (r *RexKrunRunner) openTab(ctx context.Context, req RunRequest, command []string) (Tab, error) {
	if req.Group != nil {
		tab, err := r.openGroupTab(ctx, *req.Group, req.KeepOpen > 0, command)
		if !errors.Is(err, errNotGrouped) {
			return tab, err
		}
		clog.FromContext(ctx).Warn("giving run a session of its own", "label", req.Label, "group", req.Group.Key, "err", err)
	}
	created, err := r.rex().New(ctx, req.Label, "", req.KeepOpen > 0, command...)
	if err != nil {
		return Tab{}, err
	}
	if created.ID == "" || created.BlockID == "" {
		return Tab{}, fmt.Errorf("rex new returned incomplete response: %s", created.Output)
	}
	return Tab{SessionID: created.ID, BlockID: created.BlockID}, nil
}

func (r *RexKrunRunner) openGroupTab(ctx context.Context, g Group, keepOpen bool, command []string) (Tab, error) {
	r.groups.Lock()
	defer r.groups.Unlock()
	sessions, err := r.readGroups()
	if err != nil {
		return Tab{}, fmt.Errorf("%w: %w", errNotGrouped, err)
	}
	saved := sessions[g.Key]
	title := g.Title
	if g.TitleIsFallback && saved.Title != "" {
		title = saved.Title
	}

	save := func(sessionID string) {
		now := groupSession{SessionID: sessionID, Title: title}
		if now == saved {
			return
		}
		saved = now
		sessions[g.Key] = now
		if err := statefile.WriteJSON(r.GroupsFile, sessions, 0o700, 0o600); err != nil {
			clog.FromContext(ctx).Warn("save session failed, later runs may not join it", "group", g.Key, "session", sessionID, "err", err)
		}
	}

	var created rex.Session
	err = rex.ErrNotFound
	if saved.SessionID != "" {
		created, err = r.rex().NewWindow(ctx, saved.SessionID, g.Tab, keepOpen, command...)
	}
	if errors.Is(err, rex.ErrNotFound) {
		name := untrusted.Line(g.Name+" "+title, maxSessionName)
		if id := r.openOverview(ctx, g.Key, name); id != "" {
			save(id)
			created, err = r.rex().NewWindow(ctx, id, g.Tab, keepOpen, command...)
			if err != nil || created.WindowID == "" || created.BlockID == "" {
				r.closeOverview(ctx, id)
			}
		} else {
			created, err = r.rex().New(ctx, name, g.Tab, keepOpen, command...)
		}
	}
	var failed *rex.Error
	if errors.As(err, &failed) && ctx.Err() == nil {
		return Tab{}, fmt.Errorf("%w: %w", errNotGrouped, failed.Err)
	}
	if err != nil {
		return Tab{}, err
	}
	if created.ID == "" || created.WindowID == "" || created.BlockID == "" {
		return Tab{}, fmt.Errorf("rex returned incomplete response: %s", created.Output)
	}

	save(created.ID)
	return Tab{SessionID: created.ID, WindowID: created.WindowID, BlockID: created.BlockID}, nil
}

// openOverview opens a session called name with only the group's Overview, and returns its ID, empty when it
// can't.
func (r *RexKrunRunner) openOverview(ctx context.Context, key, name string) string {
	if r.Overview == nil {
		return ""
	}
	created, err := r.rex().New(ctx, name, overviewTab, false, r.Overview(key)...)
	if err == nil && created.ID == "" {
		err = fmt.Errorf("rex new returned incomplete response: %s", created.Output)
	}
	if err != nil {
		clog.FromContext(ctx).Warn("opening session without an Overview", "group", key, "err", rexFailed("new", err))
		return ""
	}
	return created.ID
}

// closeOverview closes a new session that its first run couldn't join.
func (r *RexKrunRunner) closeOverview(ctx context.Context, sessionID string) {
	// The run's own time may be up.
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTimeout)
	defer cancel()
	if err := r.CloseSession(closeCtx, sessionID); err != nil {
		clog.FromContext(ctx).Warn("close session without runs failed", "session", sessionID, "err", err)
	}
}

func (r *RexKrunRunner) readGroups() (map[string]groupSession, error) {
	if r.GroupsFile == "" {
		return nil, errors.New("no file to keep the sessions in")
	}
	sessions := map[string]groupSession{}
	raw, err := os.ReadFile(r.GroupsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return sessions, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sessions: %w", err)
	}
	if err := json.Unmarshal(raw, &sessions); err != nil {
		return nil, fmt.Errorf("parse sessions %s: %w", r.GroupsFile, err)
	}
	return sessions, nil
}

// CloseTab closes a run's tab, and its session once that has no tabs left. One that's already gone isn't an
// error.
func (r *RexKrunRunner) CloseTab(ctx context.Context, tab Tab) error {
	if tab.WindowID == "" {
		return r.CloseSession(ctx, tab.SessionID)
	}
	// A run that joins the session now would lose its tab.
	r.groups.Lock()
	defer r.groups.Unlock()
	closeErr := r.rex().CloseWindow(ctx, tab.SessionID, tab.WindowID)
	if errors.Is(closeErr, rex.ErrNotFound) {
		closeErr = nil
	}
	if closeErr != nil {
		closeErr = rexFailed("window close", closeErr)
	}
	windows, err := r.rex().Windows(ctx, tab.SessionID)
	if errors.Is(err, rex.ErrNotFound) {
		return nil
	}
	if err != nil {
		return errors.Join(closeErr, rexFailed("window ls", err))
	}
	if len(windows) == 0 {
		return r.CloseSession(ctx, tab.SessionID)
	}
	if slices.Contains(windows, tab.WindowID) {
		return closeErr
	}
	return nil
}

// TabOpen reports whether a run's tab is open.
func (r *RexKrunRunner) TabOpen(ctx context.Context, tab Tab) (bool, error) {
	if tab.WindowID == "" {
		return r.SessionOpen(ctx, tab.SessionID)
	}
	windows, err := r.rex().Windows(ctx, tab.SessionID)
	if errors.Is(err, rex.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, rexFailed("window ls", err)
	}
	return slices.Contains(windows, tab.WindowID), nil
}

// OpenGroups returns the keys of the groups whose session is open.
func (r *RexKrunRunner) OpenGroups(ctx context.Context) ([]string, error) {
	groups, err := r.readGroups()
	if err != nil {
		return nil, err
	}
	open, err := r.rex().Sessions(ctx)
	if err != nil {
		return nil, rexFailed("ls", err)
	}
	var keys []string
	for key, g := range groups {
		if slices.Contains(open, g.SessionID) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// CloseGroup closes the session of the group with this key and forgets it, unless idle returns false. closed reports
// whether it did. No tab of a group can open until it returns, so idle has to be quick and can't open or close one.
func (r *RexKrunRunner) CloseGroup(ctx context.Context, key string, idle func() bool) (closed bool, _ error) {
	r.groups.Lock()
	defer r.groups.Unlock()
	sessions, err := r.readGroups()
	if err != nil {
		return false, err
	}
	saved, ok := sessions[key]
	if !ok || !idle() {
		return false, nil
	}
	if err := r.CloseSession(ctx, saved.SessionID); err != nil {
		return false, err
	}
	delete(sessions, key)
	if err := statefile.WriteJSON(r.GroupsFile, sessions, 0o700, 0o600); err != nil {
		clog.FromContext(ctx).Warn("forget closed session failed", "group", key, "session", saved.SessionID, "err", err)
	}
	return true, nil
}
