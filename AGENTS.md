# Working on hl-agents

- GitHub API calls go in `internal/github`, one method per operation, and only that package imports go-github. Other packages ask it for what they need and make the decisions.
