package reconcile

import (
	"fmt"
	"strconv"
	"strings"
)

// IssueRunLabel returns the worktree/session label used for an issue number.
func IssueRunLabel(number int) string {
	return fmt.Sprintf("issue-%d", number)
}

// IssueBranch returns the git branch created by worktree.Manager for an issue.
func IssueBranch(number int) string {
	return "agent/" + IssueRunLabel(number)
}

// IssueOfBranch returns the number of the issue whose IssueBranch is branch, or 0 when it's another kind of branch.
func IssueOfBranch(branch string) int {
	number, err := strconv.Atoi(branch[strings.LastIndex(branch, "-")+1:])
	if err != nil || IssueBranch(number) != branch {
		return 0
	}
	return number
}
