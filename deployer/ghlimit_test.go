package deployer

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// GitHub's hourly allowance once ran out and the deployer kept
// asking every 10 s until the reset, logging a "403 Forbidden" each time. Once
// GitHub says the limit is used up, nothing more may go out before the reset.
func TestGitHubLimitStopsCallsUntilTheReset(t *testing.T) {
	resetGitHubLimit(t)
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	var out any
	if _, _, err := ghGet(srv.URL, "", &out); err == nil {
		t.Fatal("a refused request must report an error")
	}
	for i := 0; i < 3; i++ {
		if _, _, err := ghGet(srv.URL, "", &out); err == nil {
			t.Fatal("a paused call must report an error")
		}
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("GitHub was asked %d times after it said the limit is used up, want only the first", n)
	}
}
