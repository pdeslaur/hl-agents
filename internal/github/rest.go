package github

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"

	gogithub "github.com/google/go-github/v94/github"
)

// perPage is how many items list calls ask for per page, GitHub's maximum.
const perPage = 100

const noPageLimit = math.MaxInt

func (c *Client) rest(token string) (*gogithub.Client, error) {
	baseURL := c.url("/")
	hc := c.httpClient()
	opts := []gogithub.ClientOptionsFunc{
		gogithub.WithTimeout(hc.Timeout),
		gogithub.WithURLs(&baseURL, nil),
		gogithub.WithUserAgent(userAgent),
		// Let GitHub answer every request, so a rate limit is always an error with GitHub's own status and message.
		gogithub.WithDisableRateLimitCheck(),
	}
	// go-github rejects a nil transport.
	if hc.Transport != nil {
		opts = append(opts, gogithub.WithTransport(hc.Transport))
	}
	if token != "" {
		opts = append(opts, gogithub.WithAuthToken(token))
	}
	return gogithub.NewClient(opts...)
}

func (c *Client) repoClient(token, repo string) (gh *gogithub.Client, owner, name string, err error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, "", "", errors.New(`repository is not in "owner/name" form`)
	}
	gh, err = c.rest(token)
	return gh, owner, name, err
}

// apiError replaces go-github's error for an unexpected HTTP status with a StatusError.
func apiError(err error) error {
	var resp *http.Response
	var (
		errResp   *gogithub.ErrorResponse
		rateLimit *gogithub.RateLimitError
		abuse     *gogithub.AbuseRateLimitError
		twoFactor *gogithub.TwoFactorAuthError
	)
	switch {
	case errors.As(err, &errResp):
		resp = errResp.Response
	case errors.As(err, &rateLimit):
		resp = rateLimit.Response
	case errors.As(err, &abuse):
		resp = abuse.Response
	case errors.As(err, &twoFactor):
		resp = twoFactor.Response
	}
	if resp == nil {
		return err
	}
	return statusError(resp)
}

func statusError(resp *http.Response) *StatusError {
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	return &StatusError{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Body:       strings.TrimSpace(string(msg)),
	}
}

// errEmptyResponse is for a response without the object that was asked for, which go-github doesn't treat as an error.
var errEmptyResponse = errors.New("github api: empty response")

// readPages returns up to maxPages pages of a list. more is set when the list goes on after them.
func readPages[T any](maxPages int, list func(gogithub.ListOptions) ([]T, *gogithub.Response, error)) (out []T, more bool, err error) {
	opts := gogithub.ListOptions{PerPage: perPage}
	for range maxPages {
		items, resp, err := list(opts)
		if err != nil {
			return nil, false, apiError(err)
		}
		out = append(out, items...)
		next := resp.NextPage
		if next == 0 && len(items) == perPage && resp.Header.Get(rememberedHeader) != "" {
			// GitHub's ETag doesn't cover Link, so a full page looks unchanged when the list grows by a page after it.
			next = max(opts.Page, 1) + 1
		}
		if next == 0 {
			return out, false, nil
		}
		opts.Page = next
	}
	return out, true, nil
}

// issueRef names an issue in errors, such as o/r#7.
func issueRef(repo string, number int) string {
	return fmt.Sprintf("%s#%d", repo, number)
}
