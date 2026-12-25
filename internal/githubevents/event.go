package githubevents

import "encoding/json"

// event is a CloudEvent about one repository. Its data must not have any text that people write, such as a title.
type event struct {
	eventType string
	repo      string
	id        string
	data      []byte
}

type itemData struct {
	Action string `json:"action"`
	Number int    `json:"number"`
}

type checkData struct {
	Action  string `json:"action"`
	SHA     string `json:"sha"`
	Numbers []int  `json:"numbers"`
}

type pushData struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

// payload has the fields that the receiver reads from any kind of delivery.
type payload struct {
	Action     string `json:"action"`
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Issue       item  `json:"issue"`
	PullRequest item  `json:"pull_request"`
	CheckRun    check `json:"check_run"`
	CheckSuite  check `json:"check_suite"`
}

type item struct {
	Number int `json:"number"`
}

type check struct {
	HeadSHA      string `json:"head_sha"`
	PullRequests []item `json:"pull_requests"`
}

func knownEvent(name string) bool {
	switch name {
	case "issues", "issue_comment", "pull_request", "pull_request_review", "check_run", "check_suite", "push":
		return true
	}
	return false
}

// newEvent returns false if the payload doesn't fit the event's name, or something is missing.
func newEvent(name, id string, p payload) (event, bool) {
	var data any
	var ok bool
	switch name {
	case "issues", "issue_comment":
		data, ok = newItemData(p.Action, p.Issue)
	case "pull_request", "pull_request_review":
		data, ok = newItemData(p.Action, p.PullRequest)
	case "check_run":
		data, ok = newCheckData(p.Action, p.CheckRun)
	case "check_suite":
		data, ok = newCheckData(p.Action, p.CheckSuite)
	case "push":
		data, ok = pushData{Ref: p.Ref, SHA: p.After}, p.Ref != "" && p.After != ""
	}
	if !ok || id == "" || p.Repository.FullName == "" {
		return event{}, false
	}
	body, err := json.Marshal(data)
	if err != nil {
		return event{}, false
	}
	return event{eventType: "github." + name, repo: p.Repository.FullName, id: id, data: body}, true
}

func newItemData(action string, i item) (itemData, bool) {
	return itemData{Action: action, Number: i.Number}, action != "" && i.Number > 0
}

func newCheckData(action string, c check) (checkData, bool) {
	numbers := make([]int, 0, len(c.PullRequests))
	for _, pr := range c.PullRequests {
		numbers = append(numbers, pr.Number)
	}
	return checkData{Action: action, SHA: c.HeadSHA, Numbers: numbers}, action != "" && c.HeadSHA != ""
}
