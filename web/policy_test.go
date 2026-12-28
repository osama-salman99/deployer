package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every page says which scripts may run, on each of its answers, and holds none the browser would refuse.
func TestEveryPageNamesTheScriptsThatMayRun(t *testing.T) {
	st := New(os.DirFS(".."), "v7")
	since := ""
	answers := map[string]func(w http.ResponseWriter, r *http.Request){
		"page": st.servePage, "missing page": st.servePage, "not modified": st.servePage,
		"no access": func(w http.ResponseWriter, r *http.Request) {
			st.serveNoAccess(w, r, "https://auth.example.test/logout")
		},
	}
	attribute := regexp.MustCompile(`<[a-z][^<>]*\son[a-z]+=`)
	for _, name := range []string{"page", "missing page", "no access", "not modified"} {
		r := httptest.NewRequest("GET", map[bool]string{true: "/nothing-here", false: "/"}[name == "missing page"], nil)
		if name == "not modified" {
			r.Header.Set("If-Modified-Since", since)
		}
		rec := httptest.NewRecorder()
		answers[name](rec, r)
		policy, body := rec.Header().Get("Content-Security-Policy"), rec.Body.Bytes()
		if !strings.HasPrefix(policy, "default-src 'none'; script-src 'self' https://example.test 'sha256-") || strings.Contains(policy, "unsafe-eval") {
			t.Errorf("%s (%d) has the policy %q", name, rec.Code, policy)
		}
		if !strings.Contains(policy, "; connect-src 'self' https://example.test https://*.example.test;") {
			t.Errorf("%s can't send its opening time to one of the site's apps: %q", name, policy)
		}
		if name == "not modified" {
			if rec.Code != http.StatusNotModified {
				t.Errorf("not modified: answered %d", rec.Code)
			}
			continue
		}
		since = rec.Header().Get("Last-Modified") + since
		scripts := inlineScripts(body)
		if len(scripts) == 0 {
			t.Errorf("%s holds no script: not the page this test means", name)
		}
		for _, s := range scripts {
			if !strings.Contains(policy, fingerprint(s)) {
				t.Errorf("%s holds a script that would not run: %.80s", name, s)
			}
		}
		if m := attribute.Find(body); m != nil {
			t.Errorf("%s holds a script in an attribute, which never runs: %s", name, m)
		}
	}
}
