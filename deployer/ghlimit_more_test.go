package deployer

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// resetGitHubLimit gives a test a fresh pause with a clock it can move.
func resetGitHubLimit(t *testing.T) *time.Time {
	t.Helper()
	clock := time.Now()
	prevGate, prevResume := ghLimit, onGitHubResume
	ghLimit = &ghGate{now: func() time.Time { return clock }}
	onGitHubResume = func() {}
	t.Cleanup(func() {
		if ghLimit.timer != nil {
			ghLimit.timer.Stop()
		}
		ghLimit, onGitHubResume = prevGate, prevResume
	})
	return &clock
}

// toServer sends the GitHub client's requests to a test server instead.
func toServer(t *testing.T, srv *httptest.Server) {
	t.Helper()
	prev := ghClient.Transport
	ghClient.Transport = ghTransport{base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		u, _ := url.Parse(srv.URL)
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host, r.Host = u.Scheme, u.Host, u.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
	t.Cleanup(func() { ghClient.Transport = prev })
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func limitResponse(status int, h map[string]string) *http.Response {
	r := &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{}}
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return r
}

func TestRetryAfterPausesAndResumesOnItsOwn(t *testing.T) {
	clock := resetGitHubLimit(t)
	resumed := 0
	onGitHubResume = func() { resumed++ }
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	var out map[string]any
	ghGet(srv.URL, "", &out)
	want := clock.Add(30 * time.Second)
	if got := GitHubPausedUntil(); !got.Equal(want) {
		t.Fatalf("paused until %v, want %v", got, want)
	}
	_, _, err := ghGet(srv.URL, "", &out)
	var le *ghLimitError
	if !errors.As(err, &le) {
		t.Fatalf("a call during the pause must say why, got %v", err)
	}

	*clock = clock.Add(31 * time.Second)
	ghLimit.resume()
	if !GitHubPausedUntil().IsZero() || resumed != 1 {
		t.Fatalf("after the reset the pause must lift and resume once (paused %v, resumed %d)", GitHubPausedUntil(), resumed)
	}
	if _, _, err := ghGet(srv.URL, "", &out); err != nil {
		t.Fatalf("after the reset GitHub must be asked again: %v", err)
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Fatalf("GitHub asked %d times, want 2", n)
	}
}

func TestOrdinary403DoesNotPause(t *testing.T) {
	resetGitHubLimit(t)
	ghLimit.observe(limitResponse(http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "4211"}))
	ghLimit.observe(limitResponse(http.StatusForbidden, nil))
	if !GitHubPausedUntil().IsZero() {
		t.Fatal("a 403 that is not about the limit (a missing permission) must not pause GitHub calls")
	}
}

func TestLimitIsLoggedOnceWithItsResetTime(t *testing.T) {
	clock := resetGitHubLimit(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	reset := clock.Add(20 * time.Minute).Truncate(time.Second)
	for i := 0; i < 3; i++ {
		ghLimit.observe(limitResponse(http.StatusForbidden, map[string]string{
			"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10)}))
	}
	if n := strings.Count(buf.String(), "pausing GitHub calls"); n != 1 {
		t.Fatalf("logged the pause %d times, want once:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), reset.UTC().Format("15:04:05")) {
		t.Fatalf("the log line must name the reset time:\n%s", buf.String())
	}
}

// A deploy that only failed because GitHub is paused is not a failed release: it
// must not burn its retries or be written off, so the poller installs it after the reset.
func TestDeployWaitsOutTheLimitWithoutRecordingAFailure(t *testing.T) {
	stubNotify(t)
	clock := resetGitHubLimit(t)
	s := tempJarService(t)
	calls := stubDeployOnce(t, func(int) error {
		ghLimit.observe(limitResponse(http.StatusForbidden, map[string]string{
			"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(clock.Add(time.Hour).Unix(), 10)}))
		return errors.New("locate asset: github 403 Forbidden")
	})
	if err := Deploy(s, "v9-abc1234"); err == nil {
		t.Fatal("the deploy did not happen, so it must say so")
	}
	if *calls != 1 {
		t.Fatalf("tried %d times while GitHub was paused, want 1", *calls)
	}
	if _, ok := readFailure(s); ok {
		t.Fatal("a release that waited for GitHub must not be recorded as failed")
	}
}

// While a build runs, its step is asked for every 10 s. Those requests carry the
// last ETag, so an unchanged answer (304) costs nothing against the hourly limit.
func TestRunningBuildStepIsAskedWithItsETag(t *testing.T) {
	resetGitHubLimit(t)
	var conditional int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"j1"` {
			atomic.AddInt32(&conditional, 1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"j1"`)
		w.Write([]byte(`{"jobs":[{"status":"in_progress","started_at":"2026-11-15T12:00:00Z","steps":[{"name":"Run ./gradlew build","status":"in_progress"}]}]}`))
	}))
	defer srv.Close()
	toServer(t, srv)
	runningMu.Lock()
	delete(runningJobs, "o/r")
	runningMu.Unlock()

	for i := 0; i < 3; i++ {
		if step, _ := currentStep("o/r", 7); step != "./gradlew build" {
			t.Fatalf("ask %d: step %q, want the running one", i+1, step)
		}
	}
	if n := atomic.LoadInt32(&conditional); n != 2 {
		t.Fatalf("%d of the 2 repeat asks carried the ETag", n)
	}
}
