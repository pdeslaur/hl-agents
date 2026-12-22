package fleet

import (
	"fmt"
	"text/template"
)

// Check returns an error that names the agent when one of a's settings is invalid.
func (a Agent) Check(name string) error {
	if a.Prompt != "" {
		if _, err := template.New("prompt").Parse(a.Prompt); err != nil {
			return fmt.Errorf("agent %q invalid prompt template: %w", name, err)
		}
	}
	for _, check := range []func() error{
		a.CheckQuestionIdentity,
		a.CheckIssuesIdentity,
		a.checkTrigger,
		a.checkCLIs,
		a.checkSkills,
		func() error { _, err := a.MemoryMiB(); return err },
		func() error { _, err := a.KeepOpenTime(); return err },
	} {
		if err := check(); err != nil {
			return fmt.Errorf("agent %q: %w", name, err)
		}
	}
	return nil
}
