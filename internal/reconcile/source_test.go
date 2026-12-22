package reconcile

import (
	"net/http"
	"net/url"

	"github.com/pdeslaur/hl-agents/internal/github"
	"github.com/pdeslaur/hl-agents/internal/github/githubtest"
)

func newTestPoller(h http.Handler) *GitHubPoller {
	return &GitHubPoller{Client: &github.Client{
		APIURL:     "https://api.github.example",
		HTTPClient: &http.Client{Transport: githubtest.Transport(h)},
	}}
}

// queriesTo returns the queries of the requests that gh received for path.
func queriesTo(gh *githubtest.GitHub, path string) []url.Values {
	var out []url.Values
	for _, r := range gh.Requests() {
		if r.Path == path {
			out = append(out, r.Query)
		}
	}
	return out
}
