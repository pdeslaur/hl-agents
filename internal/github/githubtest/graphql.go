package githubtest

import (
	"net/http"
	"strconv"
)

// reviewThreadsQuery is the only GraphQL query that the fake knows. It's a copy
// of the client's, because graphQL answers with exactly these fields and limits.
const reviewThreadsQuery = `query($owner: String!, $name: String!, $number: Int!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $cursor) {
        pageInfo {
          hasNextPage
          endCursor
        }
        nodes {
          isResolved
          path
          line
          comments(last: 20) {
            nodes {
              author {
                __typename
                login
              }
              authorAssociation
              body
              url
            }
          }
        }
      }
    }
  }
}`

func (g *GitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Query     string `json:"query"`
		Variables struct {
			Owner  string `json:"owner"`
			Name   string `json:"name"`
			Number int    `json:"number"`
			Cursor string `json:"cursor"`
		} `json:"variables"`
	}
	if !decode(w, r, &in) {
		return
	}
	v := in.Variables
	if in.Query != reviewThreadsQuery || v.Owner+"/"+v.Name != g.repo {
		g.unknown(w, r)
		return
	}
	pr, ok := g.issues[v.Number]
	if !ok || !pr.IsPullRequest {
		reply(w, http.StatusOK, object{
			"data":   nil,
			"errors": []object{{"message": "Could not resolve to a PullRequest with the number of " + strconv.Itoa(v.Number) + "."}},
		})
		return
	}

	// A cursor is the number of threads before the page.
	start := 0
	if v.Cursor != "" {
		var err error
		if start, err = strconv.Atoi(v.Cursor); err != nil || start < 0 || start > len(pr.ReviewThreads) {
			g.unknown(w, r)
			return
		}
	}
	end := min(start+100, len(pr.ReviewThreads))
	nodes := []object{}
	for _, th := range pr.ReviewThreads[start:end] {
		nodes = append(nodes, reviewThreadJSON(th))
	}
	reply(w, http.StatusOK, object{"data": object{"repository": object{"pullRequest": object{"reviewThreads": object{
		"pageInfo": object{"hasNextPage": end < len(pr.ReviewThreads), "endCursor": strconv.Itoa(end)},
		"nodes":    nodes,
	}}}}})
}

func reviewThreadJSON(th ReviewThread) object {
	comments := []object{}
	for _, c := range th.Comments[max(0, len(th.Comments)-20):] {
		comment := object{
			"author":            nil,
			"authorAssociation": c.AuthorAssociation,
			"body":              c.Body,
			"url":               c.URL,
		}
		if c.Author != "" {
			comment["author"] = object{"__typename": c.AuthorType, "login": c.Author}
		}
		comments = append(comments, comment)
	}
	out := object{
		"isResolved": th.Resolved,
		"path":       th.Path,
		"line":       nil,
		"comments":   object{"nodes": comments},
	}
	if th.Line != 0 {
		out["line"] = th.Line
	}
	return out
}
