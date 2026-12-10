package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/osama-salman99/deployer/engine"
)

// Every change is refused unless it comes from Deploy's own page (or a non-browser caller).
// The SSO cookie is SameSite=Lax, which lets a same-site page (any page under the domain) send a
// plain POST with it; this guard is what stops that.
func TestChangesComeFromThisSiteOnly(t *testing.T) {
	defer engine.ForTest(t.TempDir(), true)()
	cases := []struct {
		name string
		sfs  string // Sec-Fetch-Site ("" = omitted, like a non-browser client)
		want int
	}{
		{"cross-site refused", "cross-site", http.StatusForbidden},
		{"same-site refused", "same-site", http.StatusForbidden},
		{"same-origin allowed through", "same-origin", http.StatusNotFound},
		{"non-browser (no header) allowed through", "", http.StatusNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/app/no-such-app/install", nil)
			req.SetPathValue("name", "no-such-app")
			req.SetPathValue("action", "install")
			if c.sfs != "" {
				req.Header.Set("Sec-Fetch-Site", c.sfs)
			}
			rec := httptest.NewRecorder()
			handleAppAction(rec, req)
			if rec.Code != c.want {
				t.Fatalf("Sec-Fetch-Site %q: got %d, want %d", c.sfs, rec.Code, c.want)
			}
		})
	}
}

// While Health is in charge, every change is refused with a sentence saying so.
func TestChangesWaitWhileHealthDeploys(t *testing.T) {
	defer engine.ForTest(t.TempDir(), false)()
	req := httptest.NewRequest(http.MethodPost, "/api/app/notes/pause", nil)
	req.SetPathValue("name", "notes")
	req.SetPathValue("action", "pause")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	handleAppAction(rec, req)
	if rec.Code != http.StatusConflict || rec.Body.String() != engine.ErrWatching.Error()+"\n" {
		t.Fatalf("%d %q, want 409 saying Health is deploying", rec.Code, rec.Body.String())
	}
}
