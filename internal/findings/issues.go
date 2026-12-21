package findings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pdeslaur/hl-agents/internal/question"
)

// DefaultAPIURL is the GitHub REST API base URL.
const DefaultAPIURL = "https://api.github.com"

// ErrNotFound is returned when a GitHub resource does not exist.
var ErrNotFound = errors.New("not found on github")

const (
	// maxLabelLen is GitHub's maximum length for a label name.
	maxLabelLen = 50
	// managedLabelColor is the hex color used when creating a managed label.
	managedLabelColor = "0e8a16"
	// managedLabelDesc is the description set when creating a managed label.
	managedLabelDesc = "Managed by hl-agentd audit findings reconciler"
	// closeComment is posted when an open finding is no longer reported.
	closeComment = "Closing: this finding was not reported in the latest audit."
	// maxIssuePages bounds how many pages of open issues one list call reads.
	maxIssuePages = 20
)

// Issue is an open GitHub issue returned by the GitHub REST API.
type Issue struct {
	Number  int
	Title   string
	Body    string
	HTMLURL string
	Labels  []string
}

// OpenFinding is an open managed issue paired with its decoded finding.
type OpenFinding struct {
	IssueNumber int
	HTMLURL     string
	Finding     Finding
	Skipped     bool
}

// ReconcileOptions configures one reconciliation pass for a single repo and path.
type ReconcileOptions struct {
	// Token is the GitHub token for the agent's issuesIdentity.
	Token string
	// Repo is the target repository in "owner/name" form.
	Repo string
	// Identity is the agent's identity name, used for managed and skip labels.
	Identity string
	// Path is the audited path within the repo (empty or "." for the repo root).
	Path string
	// Labels are the extra labels from the agent's config to apply to filed issues.
	Labels []string
	// MaxOpenIssues caps the number of open managed issues for this path.
	// Zero or negative means no cap.
	MaxOpenIssues int
}

// ReconcileResult summarizes the actions taken by Reconcile and the findings
// that remain open afterward (for use as prior input on the next run).
type ReconcileResult struct {
	Created int
	Updated int
	Closed  int
	Skipped int
	Capped  int
	Open    []OpenFinding
}

// IssuesAPI is the subset of GitHub's REST API used by the findings reconciler.
type IssuesAPI interface {
	ListOpenIssues(ctx context.Context, token, repo, label string) ([]Issue, error)
	EnsureLabel(ctx context.Context, token, repo, name, color, description string) error
	CreateIssue(ctx context.Context, token, repo, title, body string, labels []string) (Issue, error)
	UpdateIssue(ctx context.Context, token, repo string, number int, title, body string, labels []string) error
	CreateComment(ctx context.Context, token, repo string, number int, body string) error
	CloseIssue(ctx context.Context, token, repo string, number int) error
}

// Reconciler reconciles audit findings against open GitHub issues.
type Reconciler struct {
	API IssuesAPI
}

func (r *Reconciler) api() IssuesAPI {
	if r != nil && r.API != nil {
		return r.API
	}
	return &GitHub{}
}

// ManagedLabel returns the label used to identify issues managed for identity
// and auditPath. Labels longer than GitHub's 50-character limit are truncated
// and suffixed with a deterministic SHA-256 hash.
func ManagedLabel(identity, auditPath string) string {
	clean := cleanAuditPath(auditPath)
	raw := "hl:" + identity + ":" + clean
	if len(raw) <= maxLabelLen && utf8.RuneCountInString(raw) <= maxLabelLen {
		return raw
	}
	sum := sha256.Sum256([]byte(raw))
	hash := hex.EncodeToString(sum[:6]) // 12 hex chars
	budget := maxLabelLen - 1 - len(hash)
	prefix := truncateUTF8(raw, budget)
	return prefix + "-" + hash
}

// SkipLabel returns the label people add to opt an issue out of updates and closes.
func SkipLabel(identity string) string {
	return "skip:" + identity
}

func cleanAuditPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "."
	}
	c := path.Clean(p)
	c = strings.TrimPrefix(c, "/")
	if c == "" {
		return "."
	}
	return c
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := range s {
		if i > maxBytes {
			return s[:n]
		}
		n = i
	}
	return s[:n]
}

// RenderIssue formats a finding as a GitHub issue title and body, embedding
// the JSON finding comment at the end of the body.
func RenderIssue(f Finding) (title, body string, err error) {
	sanitized := Finding{
		ID:    f.ID,
		Title: question.Sanitize(f.Title),
		Body:  question.Sanitize(f.Body),
		Path:  question.Sanitize(f.Path),
	}
	encoded, err := Encode(sanitized)
	if err != nil {
		return "", "", err
	}
	bodyText := strings.TrimRight(sanitized.Body, "\n")
	return sanitized.Title, bodyText + "\n\n" + encoded, nil
}

// ListOpen returns all currently open managed findings for opts's repo,
// identity, and path. Open issues without a valid embedded finding comment are
// ignored.
func (r *Reconciler) ListOpen(ctx context.Context, token, repo, identity, auditPath string) ([]OpenFinding, error) {
	if repo == "" {
		return nil, errors.New("repo is required")
	}
	if identity == "" {
		return nil, errors.New("identity is required")
	}
	managed := ManagedLabel(identity, auditPath)
	skip := SkipLabel(identity)
	issues, err := r.api().ListOpenIssues(ctx, token, repo, managed)
	if err != nil {
		return nil, err
	}
	var out []OpenFinding
	seen := make(map[string]struct{}, len(issues))
	for _, iss := range issues {
		f, ok, err := Decode(iss.Body)
		if err != nil || !ok || f.ID == "" {
			continue
		}
		if _, dup := seen[f.ID]; dup {
			continue
		}
		seen[f.ID] = struct{}{}
		out = append(out, OpenFinding{
			IssueNumber: iss.Number,
			HTMLURL:     iss.HTMLURL,
			Finding:     f,
			Skipped:     hasLabel(iss.Labels, skip),
		})
	}
	return out, nil
}

// Reconcile makes the repository's open managed issues for opts.Path match
// latest:
//   - Open managed issues whose ID is not in latest are closed with a comment.
//   - Open managed issues whose ID is in latest are updated only when the
//     rendered title or body changed; labels people added are preserved.
//   - New findings are created with opts.Labels + the managed label, up to
//     opts.MaxOpenIssues (counted after closes).
//   - Issues carrying skip:<identity> are left alone.
func (r *Reconciler) Reconcile(ctx context.Context, opts ReconcileOptions, latest []Finding) (ReconcileResult, error) {
	if opts.Repo == "" {
		return ReconcileResult{}, errors.New("repo is required")
	}
	if opts.Identity == "" {
		return ReconcileResult{}, errors.New("identity is required")
	}

	latestByID := make(map[string]Finding, len(latest))
	for _, f := range latest {
		if f.ID == "" {
			return ReconcileResult{}, errors.New("finding has empty id")
		}
		if _, dup := latestByID[f.ID]; dup {
			return ReconcileResult{}, fmt.Errorf("duplicate finding id %q", f.ID)
		}
		latestByID[f.ID] = f
	}

	api := r.api()
	managed := ManagedLabel(opts.Identity, opts.Path)
	skip := SkipLabel(opts.Identity)

	issues, err := api.ListOpenIssues(ctx, opts.Token, opts.Repo, managed)
	if err != nil {
		return ReconcileResult{}, err
	}

	type tracked struct {
		issue   Issue
		finding Finding
		skipped bool
	}

	var openTracked []tracked
	byID := make(map[string]tracked, len(issues))
	for _, iss := range issues {
		f, ok, err := Decode(iss.Body)
		if err != nil || !ok || f.ID == "" {
			continue
		}
		if _, dup := byID[f.ID]; dup {
			continue
		}
		tr := tracked{
			issue:   iss,
			finding: f,
			skipped: hasLabel(iss.Labels, skip),
		}
		openTracked = append(openTracked, tr)
		byID[f.ID] = tr
	}

	var res ReconcileResult
	openCount := 0

	// 1. Close open managed issues whose ID is no longer in latest (unless skipped).
	// Closes run before creates so freed slots count toward MaxOpenIssues.
	for _, tr := range openTracked {
		if _, exists := latestByID[tr.finding.ID]; exists {
			continue
		}
		if tr.skipped {
			res.Skipped++
			openCount++
			res.Open = append(res.Open, OpenFinding{
				IssueNumber: tr.issue.Number,
				HTMLURL:     tr.issue.HTMLURL,
				Finding:     tr.finding,
				Skipped:     true,
			})
			continue
		}
		if err := api.CreateComment(ctx, opts.Token, opts.Repo, tr.issue.Number, closeComment); err != nil {
			return res, err
		}
		if err := api.CloseIssue(ctx, opts.Token, opts.Repo, tr.issue.Number); err != nil {
			return res, err
		}
		res.Closed++
	}

	// 2. Update open managed issues that still exist in latest (only if changed).
	for _, tr := range openTracked {
		f, exists := latestByID[tr.finding.ID]
		if !exists {
			continue
		}
		openCount++
		if tr.skipped {
			res.Skipped++
			res.Open = append(res.Open, OpenFinding{
				IssueNumber: tr.issue.Number,
				HTMLURL:     tr.issue.HTMLURL,
				Finding:     tr.finding,
				Skipped:     true,
			})
			continue
		}
		title, body, err := RenderIssue(f)
		if err != nil {
			return res, err
		}
		if tr.issue.Title == title && normalizeNewlines(tr.issue.Body) == body {
			res.Open = append(res.Open, OpenFinding{
				IssueNumber: tr.issue.Number,
				HTMLURL:     tr.issue.HTMLURL,
				Finding:     tr.finding,
			})
			continue
		}
		labels := mergeLabels(tr.issue.Labels, opts.Identity, managed, opts.Labels)
		if err := api.UpdateIssue(ctx, opts.Token, opts.Repo, tr.issue.Number, title, body, labels); err != nil {
			return res, err
		}
		res.Updated++
		decoded, _, _ := Decode(body)
		res.Open = append(res.Open, OpenFinding{
			IssueNumber: tr.issue.Number,
			HTMLURL:     tr.issue.HTMLURL,
			Finding:     decoded,
		})
	}

	// 3. Create issues for new findings, respecting MaxOpenIssues.
	labelEnsured := false
	for _, f := range latest {
		if _, exists := byID[f.ID]; exists {
			continue
		}
		if opts.MaxOpenIssues > 0 && openCount >= opts.MaxOpenIssues {
			res.Capped++
			continue
		}
		if !labelEnsured {
			if err := api.EnsureLabel(ctx, opts.Token, opts.Repo, managed, managedLabelColor, managedLabelDesc); err != nil {
				return res, err
			}
			labelEnsured = true
		}
		title, body, err := RenderIssue(f)
		if err != nil {
			return res, err
		}
		labels := createLabels(managed, opts.Labels)
		created, err := api.CreateIssue(ctx, opts.Token, opts.Repo, title, body, labels)
		if err != nil {
			return res, err
		}
		openCount++
		res.Created++
		decoded, _, _ := Decode(body)
		res.Open = append(res.Open, OpenFinding{
			IssueNumber: created.Number,
			HTMLURL:     created.HTMLURL,
			Finding:     decoded,
		})
	}

	return res, nil
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func hasLabel(labels []string, target string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, target) {
			return true
		}
	}
	return false
}

func isManagedLabel(label, identity, currentManaged string) bool {
	if strings.EqualFold(label, currentManaged) {
		return true
	}
	prefix := "hl:" + identity + ":"
	return len(label) >= len(prefix) && strings.EqualFold(label[:len(prefix)], prefix)
}

func createLabels(managed string, configLabels []string) []string {
	out := make([]string, 0, len(configLabels)+1)
	add := func(l string) {
		l = strings.TrimSpace(l)
		if l == "" || hasLabel(out, l) {
			return
		}
		out = append(out, l)
	}
	for _, l := range configLabels {
		add(l)
	}
	add(managed)
	return out
}

func mergeLabels(existing []string, identity, managed string, configLabels []string) []string {
	out := make([]string, 0, len(existing)+len(configLabels)+1)
	add := func(l string) {
		l = strings.TrimSpace(l)
		if l == "" || hasLabel(out, l) {
			return
		}
		out = append(out, l)
	}
	for _, l := range existing {
		if isManagedLabel(l, identity, managed) {
			continue
		}
		add(l)
	}
	for _, l := range configLabels {
		add(l)
	}
	add(managed)
	return out
}

// GitHub implements IssuesAPI with GitHub's REST API.
type GitHub struct {
	APIURL     string
	HTTPClient *http.Client
}

type rawIssue struct {
	Number      int              `json:"number"`
	Title       string           `json:"title"`
	Body        string           `json:"body"`
	HTMLURL     string           `json:"html_url"`
	PullRequest *json.RawMessage `json:"pull_request"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (ri rawIssue) issue() Issue {
	labels := make([]string, 0, len(ri.Labels))
	for _, l := range ri.Labels {
		labels = append(labels, l.Name)
	}
	return Issue{
		Number:  ri.Number,
		Title:   ri.Title,
		Body:    ri.Body,
		HTMLURL: ri.HTMLURL,
		Labels:  labels,
	}
}

// ListOpenIssues implements IssuesAPI.
func (g *GitHub) ListOpenIssues(ctx context.Context, token, repo, label string) ([]Issue, error) {
	var out []Issue
	for page := 1; page <= maxIssuePages; page++ {
		q := url.Values{
			"state":    {"open"},
			"labels":   {label},
			"per_page": {"100"},
			"page":     {strconv.Itoa(page)},
		}
		var raw []rawIssue
		u := g.apiURL() + "/repos/" + repo + "/issues?" + q.Encode()
		if err := g.do(ctx, http.MethodGet, u, token, nil, &raw); err != nil {
			return nil, fmt.Errorf("list open issues on %s: %w", repo, err)
		}
		for _, ri := range raw {
			if ri.PullRequest != nil {
				continue
			}
			out = append(out, ri.issue())
		}
		if len(raw) < 100 {
			break
		}
	}
	return out, nil
}

// EnsureLabel implements IssuesAPI.
func (g *GitHub) EnsureLabel(ctx context.Context, token, repo, name, color, description string) error {
	u := g.apiURL() + "/repos/" + repo + "/labels/" + url.PathEscape(name)
	err := g.do(ctx, http.MethodGet, u, token, nil, nil)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("check label %q on %s: %w", name, repo, err)
	}

	payload := struct {
		Name        string `json:"name"`
		Color       string `json:"color,omitempty"`
		Description string `json:"description,omitempty"`
	}{
		Name:        name,
		Color:       color,
		Description: description,
	}
	createURL := g.apiURL() + "/repos/" + repo + "/labels"
	if err := g.do(ctx, http.MethodPost, createURL, token, payload, nil); err != nil {
		var apiErr *apiError
		if errors.As(err, &apiErr) && apiErr.statusCode == http.StatusUnprocessableEntity && strings.Contains(apiErr.body, "already_exists") {
			return nil
		}
		return fmt.Errorf("create label %q on %s: %w", name, repo, err)
	}
	return nil
}

// CreateIssue implements IssuesAPI.
func (g *GitHub) CreateIssue(ctx context.Context, token, repo, title, body string, labels []string) (Issue, error) {
	payload := struct {
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		Labels []string `json:"labels,omitempty"`
	}{
		Title:  title,
		Body:   body,
		Labels: labels,
	}
	var raw rawIssue
	u := g.apiURL() + "/repos/" + repo + "/issues"
	if err := g.do(ctx, http.MethodPost, u, token, payload, &raw); err != nil {
		return Issue{}, fmt.Errorf("create issue on %s: %w", repo, err)
	}
	if raw.Number == 0 {
		return Issue{}, fmt.Errorf("create issue on %s: response has no issue number", repo)
	}
	return raw.issue(), nil
}

// UpdateIssue implements IssuesAPI.
func (g *GitHub) UpdateIssue(ctx context.Context, token, repo string, number int, title, body string, labels []string) error {
	payload := struct {
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		Labels []string `json:"labels"`
	}{
		Title:  title,
		Body:   body,
		Labels: labels,
	}
	if err := g.do(ctx, http.MethodPatch, g.issueURL(repo, number), token, payload, nil); err != nil {
		return fmt.Errorf("update issue %s#%d: %w", repo, number, err)
	}
	return nil
}

// CreateComment implements IssuesAPI.
func (g *GitHub) CreateComment(ctx context.Context, token, repo string, number int, body string) error {
	if err := g.do(ctx, http.MethodPost, g.issueURL(repo, number)+"/comments", token, map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("comment on %s#%d: %w", repo, number, err)
	}
	return nil
}

// CloseIssue implements IssuesAPI.
func (g *GitHub) CloseIssue(ctx context.Context, token, repo string, number int) error {
	payload := map[string]string{
		"state":        "closed",
		"state_reason": "completed",
	}
	if err := g.do(ctx, http.MethodPatch, g.issueURL(repo, number), token, payload, nil); err != nil {
		return fmt.Errorf("close issue %s#%d: %w", repo, number, err)
	}
	return nil
}

func (g *GitHub) issueURL(repo string, number int) string {
	return g.apiURL() + "/repos/" + repo + "/issues/" + strconv.Itoa(number)
}

func (g *GitHub) apiURL() string {
	base := strings.TrimRight(g.APIURL, "/")
	if base == "" {
		return DefaultAPIURL
	}
	return base
}

type apiError struct {
	statusCode int
	status     string
	body       string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("github api %s: %s", e.status, e.body)
}

func (g *GitHub) do(ctx context.Context, method, u, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "hl-agents")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	client := g.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return fmt.Errorf("%w: %s", ErrNotFound, resp.Status)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return &apiError{
			statusCode: resp.StatusCode,
			status:     resp.Status,
			body:       strings.TrimSpace(string(msg)),
		}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}
