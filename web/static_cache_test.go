package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// The tab icon is asked for under the release's address and then kept for a year,
// so an opening does not fetch it again; any other address is never stored, so Cloudflare
// can't hold an old logo for four hours after a release.
func TestTheTabIconIsKeptUnderTheReleaseAddress(t *testing.T) {
	st := New(fstest.MapFS{"static/favicon.svg": {Data: []byte("<svg/>")}}, "v7")
	page := string(st.withBadge([]byte(`<link rel="icon" href="/favicon.svg"><link rel="icon" href="/favicon.png"></body>`)))
	for _, want := range []string{`href="/favicon.svg?v=v7"`, `href="/favicon.png?v=v7"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	get := func(url string) string {
		rec := httptest.NewRecorder()
		st.serveStatic("static/favicon.svg", "image/svg+xml")(rec, httptest.NewRequest("GET", url, nil))
		return rec.Header().Get("Cache-Control")
	}
	if c := get("/favicon.svg?v=v7"); c != keepForAYear {
		t.Errorf("this release's icon: Cache-Control %q, want %q", c, keepForAYear)
	}
	if c := get("/favicon.svg?v=v6"); c != "no-store" {
		t.Errorf("an old release's icon: Cache-Control %q, want no-store", c)
	}
	if c := get("/favicon.svg"); c != "no-store" {
		t.Errorf("unversioned icon: Cache-Control %q, want no-store", c)
	}
}
