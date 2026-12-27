package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A release keeps its version when a repo's history is rewritten, but its commit gets a new id:
// the page's links must lead to the ones GitHub has now, and a deleted release gets no link.
func TestAReleaseIsFoundUnderItsNewCommit(t *testing.T) {
	resetGitHubLimit(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/matching-refs/tags/v7-"):
			w.Write([]byte(`[{"ref":"refs/tags/v7-bbbbbbb"}]`))
		case strings.HasSuffix(p, "/matching-refs/tags/v8-"):
			w.Write([]byte(`[]`))
		case strings.HasSuffix(p, "/commits/bbbbbbb"):
			w.Write([]byte(`{"commit":{"message":"Notes open faster\n\nThey waited."}}`))
		case strings.HasSuffix(p, "/commits/ccccccc"):
			w.Write([]byte(`{"commit":{"message":"Still here"}}`))
		default:
			w.WriteHeader(http.StatusUnprocessableEntity)
		}
	}))
	defer srv.Close()
	toServer(t, srv)
	mu.Lock()
	prevCfg := cfg
	cfg = Config{Services: []Service{{Name: "notes", Repo: "o/moved", Enabled: true}}}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); cfg = prevCfg; mu.Unlock() })

	for _, c := range []struct {
		sha, tag string
		want     Note
	}{
		{"aaaaaaa", "v7-aaaaaaa", Note{Title: "Notes open faster", Body: "They waited.", SHA: "bbbbbbb", Tag: "v7-bbbbbbb"}},
		{"bbbbbbb", "v7-bbbbbbb", Note{Title: "Notes open faster", Body: "They waited.", SHA: "bbbbbbb", Tag: "v7-bbbbbbb"}},
		{"ccccccc", "v8-ccccccc", Note{Title: "Still here", SHA: "ccccccc"}},
	} {
		if n, err := CommitNote("notes", c.sha, c.tag); err != nil || n != c.want {
			t.Errorf("%s: got %+v, %v; want %+v", c.tag, n, err, c.want)
		}
	}
	if _, err := CommitNote("notes", "aaaaaaa", "v7-aaaaaaa/../x"); err == nil {
		t.Error("a tag that isn't one was accepted")
	}
}
