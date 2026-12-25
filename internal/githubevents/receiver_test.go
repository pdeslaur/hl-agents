package githubevents

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const (
	testSecret = "webhook-secret"
	testURL    = "http://relay.example.com/events"
	issueBody  = `{"action":"opened","issue":{"number":7,"title":"PRIVATE"},"repository":{"full_name":"example/app"}}`
)

type sentEvent struct {
	method, url string
	header      http.Header
	body        string
}

// fakeRelay records what it gets, and answers with status or hangs. Use change while the receiver runs.
type fakeRelay struct {
	mu     sync.Mutex
	status int
	hang   bool
	got    []sentEvent
}

func (f *fakeRelay) change(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.hang = status, false
}

func (f *fakeRelay) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.got = append(f.got, sentEvent{req.Method, req.URL.String(), req.Header, string(body)})
	status, hang := f.status, f.hang
	f.mu.Unlock()
	if hang {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	rec := httptest.NewRecorder()
	rec.WriteHeader(status)
	return rec.Result(), nil
}

// startReceiver must be called in a synctest bubble. The receiver sends until the test calls stop, which waits for it.
func startReceiver(t *testing.T, relay *fakeRelay, allow ...string) (r *Receiver, stop func()) {
	t.Helper()
	r, err := New(Config{Secret: testSecret, EventsURL: testURL, Allow: allow, Transport: relay})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	return r, func() {
		cancel()
		<-done
	}
}

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func delivery(event, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", "delivery-1")
	req.Header.Set("X-Hub-Signature-256", sign(testSecret, body))
	return req
}

func answer(r *Receiver, req *http.Request) int {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

func TestReceiverSendsOnlyWhichItemChanged(t *testing.T) {
	const repo = `"repository":{"full_name":"example/app","description":"PRIVATE"},"sender":{"login":"PRIVATE"}`
	tests := map[string]struct{ event, body, want string }{
		"issues": {"issues",
			`{"action":"opened","issue":{"number":7,"title":"PRIVATE","body":"PRIVATE"},` + repo + `}`,
			`{"action":"opened","number":7}`},
		"issue_comment": {"issue_comment",
			`{"action":"created","issue":{"number":7,"title":"PRIVATE"},"comment":{"body":"PRIVATE"},` + repo + `}`,
			`{"action":"created","number":7}`},
		"pull_request": {"pull_request",
			`{"action":"synchronize","number":8,"after":"abc","pull_request":{"number":8,"title":"PRIVATE"},` + repo + `}`,
			`{"action":"synchronize","number":8}`},
		"pull_request_review": {"pull_request_review",
			`{"action":"submitted","review":{"body":"PRIVATE"},"pull_request":{"number":8,"title":"PRIVATE"},` + repo + `}`,
			`{"action":"submitted","number":8}`},
		"check_run": {"check_run",
			`{"action":"completed","check_run":{"head_sha":"abc","output":{"text":"PRIVATE"},"pull_requests":[{"number":8},{"number":9}]},` + repo + `}`,
			`{"action":"completed","sha":"abc","numbers":[8,9]}`},
		"check_suite of a fork": {"check_suite",
			`{"action":"completed","check_suite":{"head_sha":"abc","head_commit":{"message":"PRIVATE"},"pull_requests":[]},` + repo + `}`,
			`{"action":"completed","sha":"abc","numbers":[]}`},
		"push": {"push",
			`{"ref":"refs/heads/main","before":"abc","after":"def","commits":[{"message":"PRIVATE"}],` + repo + `}`,
			`{"ref":"refs/heads/main","sha":"def"}`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				relay := &fakeRelay{status: http.StatusAccepted}
				r, stop := startReceiver(t, relay)
				if got := answer(r, delivery(tc.event, tc.body)); got != http.StatusAccepted {
					t.Errorf("answer = %d, want 202", got)
				}
				stop()

				want := []sentEvent{{http.MethodPost, testURL, http.Header{
					"Content-Type":   {"application/json"},
					"Ce-Specversion": {"1.0"},
					"Ce-Type":        {"github." + tc.event},
					"Ce-Source":      {"https://github.com"},
					"Ce-Subject":     {"example/app"},
					"Ce-Id":          {"delivery-1"},
				}, tc.want}}
				if !reflect.DeepEqual(relay.got, want) {
					t.Errorf("sent %+v, want %+v", relay.got, want)
				}
			})
		})
	}
}

func TestReceiverSendsNothing(t *testing.T) {
	tests := map[string]struct {
		req  func() *http.Request
		want int
	}{
		"missing signature": {func() *http.Request {
			req := delivery("issues", issueBody)
			req.Header.Del("X-Hub-Signature-256")
			return req
		}, http.StatusUnauthorized},
		"signature with another secret": {func() *http.Request {
			req := delivery("issues", issueBody)
			req.Header.Set("X-Hub-Signature-256", sign("other", issueBody))
			return req
		}, http.StatusUnauthorized},
		"signature of another body": {func() *http.Request {
			req := delivery("issues", issueBody)
			req.Header.Set("X-Hub-Signature-256", sign(testSecret, issueBody+" "))
			return req
		}, http.StatusUnauthorized},
		"malformed signature": {func() *http.Request {
			req := delivery("issues", issueBody)
			req.Header.Set("X-Hub-Signature-256", "sha256=xyz")
			return req
		}, http.StatusUnauthorized},
		"unsigned body that isn't JSON": {func() *http.Request {
			req := delivery("issues", "{")
			req.Header.Set("X-Hub-Signature-256", sign("other", "{"))
			return req
		}, http.StatusUnauthorized},
		"form content type": {func() *http.Request {
			req := delivery("issues", issueBody)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return req
		}, http.StatusUnsupportedMediaType},
		"GET": {func() *http.Request {
			req := delivery("issues", issueBody)
			req.Method = http.MethodGet
			return req
		}, http.StatusMethodNotAllowed},
		"missing delivery ID": {func() *http.Request {
			req := delivery("issues", issueBody)
			req.Header.Del("X-GitHub-Delivery")
			return req
		}, http.StatusBadRequest},
		"malformed payload":        {func() *http.Request { return delivery("issues", "{") }, http.StatusBadRequest},
		"payload of another event": {func() *http.Request { return delivery("push", issueBody) }, http.StatusBadRequest},
		"ping":                     {func() *http.Request { return delivery("ping", `{"zen":"PRIVATE","hook_id":1}`) }, http.StatusAccepted},
		"unknown event":            {func() *http.Request { return delivery("star", issueBody) }, http.StatusAccepted},
		"body over the limit": {func() *http.Request {
			return delivery("issues", issueBody+strings.Repeat(" ", maxBodyBytes))
		}, http.StatusRequestEntityTooLarge},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				relay := &fakeRelay{status: http.StatusAccepted}
				r, stop := startReceiver(t, relay)
				if got := answer(r, tc.req()); got != tc.want {
					t.Errorf("answer = %d, want %d", got, tc.want)
				}
				stop()
				if len(relay.got) != 0 {
					t.Errorf("sent %+v, want nothing", relay.got)
				}
			})
		})
	}
}

func TestReceiverAcceptsBodyAtTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relay := &fakeRelay{status: http.StatusAccepted}
		r, stop := startReceiver(t, relay)
		body := issueBody + strings.Repeat(" ", maxBodyBytes-len(issueBody))
		if got := answer(r, delivery("issues", body)); got != http.StatusAccepted {
			t.Errorf("answer = %d, want 202", got)
		}
		stop()
		if len(relay.got) != 1 {
			t.Errorf("sent %d events, want 1", len(relay.got))
		}
	})
}

func TestReceiverAllowlist(t *testing.T) {
	tests := map[string]struct {
		allow []string
		want  int
	}{
		"none":                   {nil, 1},
		"organization":           {[]string{"example"}, 1},
		"repository":             {[]string{"other", " Example/App "}, 1},
		"another organization":   {[]string{"exam"}, 0},
		"another repository":     {[]string{"example/ap"}, 0},
		"organization named app": {[]string{"app"}, 0},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				relay := &fakeRelay{status: http.StatusAccepted}
				r, stop := startReceiver(t, relay, tc.allow...)
				if got := answer(r, delivery("issues", issueBody)); got != http.StatusAccepted {
					t.Errorf("answer = %d, want 202", got)
				}
				stop()
				if len(relay.got) != tc.want {
					t.Errorf("sent %d events, want %d", len(relay.got), tc.want)
				}
			})
		})
	}
}

func TestReceiverAnswersRightAwayWhileRelayHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relay := &fakeRelay{hang: true}
		r, stop := startReceiver(t, relay)
		start := time.Now()
		// One more than fits, while Run holds the first.
		for i := range bufferSize + 2 {
			if got := answer(r, delivery("issues", issueBody)); got != http.StatusAccepted {
				t.Fatalf("answer %d = %d, want 202", i, got)
			}
			if i == 0 {
				synctest.Wait()
			}
		}
		if got := time.Since(start); got != 0 {
			t.Errorf("answers took %s, want no wait", got)
		}

		start = time.Now()
		stop()
		if got := time.Since(start); got != drainTimeout {
			t.Errorf("Run took %s to stop, want %s", got, drainTimeout)
		}
	})
}

func TestReceiverRetriesUntilRelayIsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relay := &fakeRelay{status: http.StatusServiceUnavailable}
		r, stop := startReceiver(t, relay)
		answer(r, delivery("issues", issueBody))
		synctest.Wait()
		relay.change(http.StatusAccepted)
		time.Sleep(sendTimeout)
		stop()
		if len(relay.got) != 2 {
			t.Errorf("relay got %d requests, want 2", len(relay.got))
		}
	})
}

func TestReceiverGivesUpOnAnEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relay := &fakeRelay{hang: true}
		r, stop := startReceiver(t, relay)
		answer(r, delivery("issues", issueBody))
		time.Sleep(sendTimeout + time.Second)
		synctest.Wait()
		relay.change(http.StatusAccepted)
		answer(r, delivery("push", `{"ref":"refs/heads/main","after":"def","repository":{"full_name":"example/app"}}`))
		stop()
		var pushes int
		for _, e := range relay.got {
			if e.header.Get("ce-type") == "github.push" {
				pushes++
			}
		}
		if last := relay.got[len(relay.got)-1]; pushes != 1 || last.header.Get("ce-type") != "github.push" {
			t.Errorf("relay got %+v, want the push once, after the attempts for the issue", relay.got)
		}
	})
}

func TestReceiverSendsRefusedEventOnce(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTemporaryRedirect} {
		synctest.Test(t, func(t *testing.T) {
			relay := &fakeRelay{status: status}
			r, stop := startReceiver(t, relay)
			answer(r, delivery("issues", issueBody))
			time.Sleep(sendTimeout)
			stop()
			if len(relay.got) != 1 {
				t.Errorf("relay that answers %d got %d requests, want 1", status, len(relay.got))
			}
		})
	}
}

func TestReceiverLimitsConcurrentReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relay := &fakeRelay{status: http.StatusAccepted}
		r, stop := startReceiver(t, relay)
		var slow []*io.PipeWriter
		for range maxReads {
			body, w := io.Pipe()
			slow = append(slow, w)
			req := delivery("issues", issueBody)
			req.Body = body
			go answer(r, req)
		}
		synctest.Wait()
		if got := answer(r, delivery("issues", issueBody)); got != http.StatusServiceUnavailable {
			t.Errorf("answer while all reads are taken = %d, want 503", got)
		}
		for _, w := range slow {
			w.CloseWithError(io.ErrUnexpectedEOF)
		}
		synctest.Wait()
		if got := answer(r, delivery("issues", issueBody)); got != http.StatusAccepted {
			t.Errorf("answer after the reads ended = %d, want 202", got)
		}
		stop()
	})
}

func TestNewRejectsInvalidSettings(t *testing.T) {
	tests := map[string]Config{
		"no secret":          {EventsURL: testURL},
		"no URL":             {Secret: testSecret},
		"URL without scheme": {Secret: testSecret, EventsURL: "relay.example.com/events"},
		"URL without host":   {Secret: testSecret, EventsURL: "http:///events"},
		"blank allowlist":    {Secret: testSecret, EventsURL: testURL, Allow: []string{" "}},
		"no name":            {Secret: testSecret, EventsURL: testURL, Allow: []string{"example/"}},
		"too many slashes":   {Secret: testSecret, EventsURL: testURL, Allow: []string{"example/app/x"}},
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := New(cfg); err == nil {
				t.Error("New succeeded, want an error")
			}
		})
	}
}
