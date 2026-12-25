// Package githubevents checks GitHub's webhook deliveries, and passes on which item changed as CloudEvents.
package githubevents

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/chainguard-dev/clog"
)

const (
	// maxBodyBytes is the largest payload that GitHub sends.
	maxBodyBytes = 25 << 20
	// maxReads limits the memory that senders without the secret can fill, to maxReads*maxBodyBytes.
	maxReads = 8
	// readWait leaves time to answer before GitHub gives up, after 10 seconds.
	readWait = 5 * time.Second
	// bufferSize is how many events can wait to be sent.
	bufferSize = 1000
)

// Config holds the settings of a Receiver.
type Config struct {
	// Secret is the webhook's secret.
	Secret string
	// EventsURL is the full URL that events are posted to, with its path.
	EventsURL string
	// Allow lists organizations ("example") and repositories ("example/app"). Empty allows all.
	Allow []string
	// Transport sends the events. Nil means http.DefaultTransport.
	Transport http.RoundTripper
}

// Receiver is the handler for GitHub's webhook deliveries. Run sends the events that it accepts.
type Receiver struct {
	secret []byte
	allow  []string
	url    string
	client *http.Client
	reads  chan struct{}
	events chan event
}

// New checks the settings and returns a Receiver.
func New(cfg Config) (*Receiver, error) {
	if cfg.Secret == "" {
		return nil, errors.New("the webhook secret is empty")
	}
	u, err := url.Parse(cfg.EventsURL)
	if err != nil {
		return nil, fmt.Errorf("parse the events URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("the events URL must start with http:// or https:// and name a host")
	}
	allow := make([]string, 0, len(cfg.Allow))
	for _, entry := range cfg.Allow {
		entry = strings.TrimSpace(entry)
		owner, name, isRepo := strings.Cut(entry, "/")
		if owner == "" || (isRepo && name == "") || strings.Contains(name, "/") {
			return nil, fmt.Errorf("allowed repository %q must be an organization or owner/name", entry)
		}
		allow = append(allow, entry)
	}
	return &Receiver{
		secret: []byte(cfg.Secret),
		allow:  allow,
		url:    cfg.EventsURL,
		client: &http.Client{
			Transport:     cfg.Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		reads:  make(chan struct{}, maxReads),
		events: make(chan event, bufferSize),
	}, nil
}

// ServeHTTP answers one delivery, without waiting until its event is sent.
func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	signature, ok := parseSignature(req.Header.Get("X-Hub-Signature-256"))
	if !ok {
		http.Error(w, "missing or malformed signature", http.StatusUnauthorized)
		return
	}

	select {
	case r.reads <- struct{}{}:
		defer func() { <-r.reads }()
	case <-time.After(readWait):
		http.Error(w, "too many deliveries", http.StatusServiceUnavailable)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxBodyBytes))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.Error(w, "can't read the body", http.StatusBadRequest)
		return
	}
	mac := hmac.New(sha256.New, r.secret)
	mac.Write(body)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		http.Error(w, "wrong signature", http.StatusUnauthorized)
		return
	}

	if mediaType, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type")); mediaType != "application/json" {
		http.Error(w, "the content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	// The signature doesn't cover the headers, so newEvent checks that the payload fits the event's name.
	name, id := req.Header.Get("X-GitHub-Event"), req.Header.Get("X-GitHub-Delivery")
	if !knownEvent(name) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		// The error can quote the payload, so it isn't logged.
		http.Error(w, "malformed payload", http.StatusBadRequest)
		return
	}
	e, ok := newEvent(name, id, p)
	if !ok {
		http.Error(w, "the payload or a header lacks a field", http.StatusBadRequest)
		return
	}
	if r.allowed(e.repo) {
		select {
		case r.events <- e:
		default:
			clog.FromContext(req.Context()).Error("dropped an event, because too many wait to be sent", "type", e.eventType, "repo", e.repo, "id", e.id)
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

func (r *Receiver) allowed(repo string) bool {
	owner, _, _ := strings.Cut(repo, "/")
	return len(r.allow) == 0 || slices.ContainsFunc(r.allow, func(entry string) bool {
		return strings.EqualFold(entry, owner) || strings.EqualFold(entry, repo)
	})
}

func parseSignature(header string) ([]byte, bool) {
	digest, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return nil, false
	}
	signature, err := hex.DecodeString(digest)
	return signature, err == nil && len(signature) == sha256.Size
}
