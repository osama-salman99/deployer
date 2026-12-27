package engine

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A well-formed commit id that GitHub doesn't know is "not found", not a server error
// carrying GitHub's own reply text to the page.
func TestAnUnknownCommitIsNotFound(t *testing.T) {
	resetGitHubLimit(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		w.Write([]byte(`{"message":"No commit found for SHA: abc1234","documentation_url":"https://docs.github.com/rest"}`))
	}))
	defer srv.Close()
	toServer(t, srv)
	mu.Lock()
	prevCfg := cfg
	cfg = Config{Services: []Service{{Name: "notes", Repo: "o/notes", Enabled: true}}}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); cfg = prevCfg; mu.Unlock() })

	_, err := CommitNote("notes", "abc1234", "")
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown commit: err %v, want ErrUnknown", err)
	}
	if strings.Contains(err.Error(), "documentation_url") {
		t.Errorf("GitHub's reply leaks into the error: %v", err)
	}
}
