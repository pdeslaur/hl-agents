package reconcile

import "context"

// Steps are what a trigger does itself before and after the run of a WorkItem.
type Steps interface {
	// Before prepares what the microVM needs. It isn't called when the run fails before its microVM can start.
	Before(ctx context.Context) (Extras, error)
	// After is called once the run has ended, even if it never started. ctx isn't done yet when the run's is. If
	// hl-agentd restarts before it has cleaned up after the run, After can be called again, maybe with another Result.
	After(ctx context.Context, end End)
	// State returns what encodes to the JSON object that the steps are restored from after a restart. It's saved in
	// plain text, next to the dispatcher's own keys, so it can't have a secret or one of those keys.
	State() any
}

// Extras are what a trigger adds to a run's microVM.
type Extras struct {
	Folders []Folder
	Env     map[string]string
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
}
