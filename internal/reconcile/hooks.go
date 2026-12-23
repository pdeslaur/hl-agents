package reconcile

import (
	"context"

	"github.com/pdeslaur/hl-agents/internal/mcptools/tool"
)

// Hooks are what a reconciler does itself around the run of a WorkItem.
type Hooks interface {
	// Before prepares what the microVM needs. The run can fail before it's called, or after it and before the microVM
	// starts.
	Before(ctx context.Context) (Extras, error)
	// After is called once the run has ended, even if it never started. ctx isn't done yet when the run's is. If
	// hl-agentd restarts before it has cleaned up after the run, After can be called again, maybe with another Result.
	After(ctx context.Context, end End)
	// State returns what encodes to the JSON object that the hooks are restored from after a restart. It's saved in
	// plain text, next to the dispatcher's own keys, so it can't have a secret or one of those keys.
	State() any
}

// Watcher is implemented by Hooks that also act while the run is going.
type Watcher interface {
	Hooks
	// Watch starts to watch a run, also one that a restart interrupted. guestToken is as in End. The run's tab closes
	// once done is closed, and a nil done never closes it.
	//
	// stop is called once, when the run has ended or hl-agentd is stopping, and before After. last is whether to look
	// at the run one more time, which is false when hl-agentd is stopping. stop reports whether the run has done its
	// work, so that it succeeded whatever its exit code.
	Watch(ctx context.Context, guestToken string) (done <-chan struct{}, stop func(last bool) (worked bool))
}

// Extras are what a reconciler adds to a run's microVM.
type Extras struct {
	Folders []Folder
	Env     map[string]string
	// Tools are the MCP tools the agent gets, next to those of its image.
	Tools []tool.Tool
}

// Folder is a host folder that one run can write to. The dispatcher deletes it after the run.
type Folder struct {
	// Name says what the folder is in errors.
	Name      string
	HostPath  string
	GuestPath string
}

// Result is how a run ended.
type Result int

const (
	// Failed is also the Result of a run that a restart interrupted.
	Failed Result = iota
	NotStarted
	Succeeded
)

// End describes the end of a run.
type End struct {
	Result Result
	// GuestToken is the GitHub token that the microVM had, empty when it had none or a restart lost it.
	GuestToken string
	// ExitCode is the agent's. It can be anything when Result is Succeeded, and says nothing when it's NotStarted.
	ExitCode int
	// TimedOut is set when Result is Failed because the run reached its ttl.
	TimedOut bool
}
