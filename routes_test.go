package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/osama-salman99/deployer/authz"
	"github.com/osama-salman99/deployer/web"
)

// Every route and who may use it. A new route fails this test until it is added here,
// so what it needs is a decision someone wrote down, not a default.
var wantRoutes = map[string]string{
	// Pages and reads; any other method on them needs edit.
	"/": "view", "/apps": "view", "/activity": "view", "/settings": "view", "/api/overview": "view", "/api/live": "view", "/api/pushes": "view",
	"/api/week": "view", "/api/app/{name}": "view", "/api/rollback-check/{name}": "view", "/api/app/{name}/commit/{sha}": "view",
	// Changes, and the settings (they say whether the secrets are set).
	"/api/app/{name}/{action}": "edit", "/api/apps": "edit", "/api/queue/{id}/cancel": "edit", "/api/settings": "edit",
	// What a home-screen app and GitHub need before anyone signs in.
	"/version": "public", "/favicon.svg": "public", "/favicon.png": "public", "/apple-touch-icon.png": "public",
	"/startup-dark.png": "public", "/brand.css": "public", "/manifest.json": "public", "/icon-192.png": "public",
	"/icon-512.png": "public", "/icon-maskable-512.png": "public", "/hooks/github": "public", "/logout": "public",
}

func newMux() *authz.Mux      { return web.New(staticFS, version).Mux() }
func newLocalMux() *authz.Mux { return web.New(staticFS, version).LocalMux() }

func kind(r authz.RouteInfo) string {
	switch {
	case r.Public:
		return "public"
	case r.Read == authz.View && r.Write == authz.Edit:
		return "view"
	case r.Read == authz.Edit && r.Write == authz.Edit:
		return "edit"
	}
	return fmt.Sprintf("read %q, write %q", r.Read, r.Write)
}

func TestEveryRouteDeclaresWhoMayUseIt(t *testing.T) {
	got := map[string]string{}
	for _, r := range newMux().Routes() {
		if !r.Public && (!authz.ValidPrivilege(r.Read) || !authz.ValidPrivilege(r.Write)) {
			t.Errorf("%s declares no valid privilege (read %q, write %q)", r.Pattern, r.Read, r.Write)
		}
		got[r.Pattern] = kind(r)
	}
	var diffs []string
	for p, k := range got {
		if wantRoutes[p] != k {
			diffs = append(diffs, fmt.Sprintf("%s is %s, the table says %q", p, k, wantRoutes[p]))
		}
	}
	for p, k := range wantRoutes {
		if _, ok := got[p]; !ok {
			diffs = append(diffs, fmt.Sprintf("%s (%s) is in the table but not registered", p, k))
		}
	}
	sort.Strings(diffs)
	for _, d := range diffs {
		t.Error(d)
	}
	for _, r := range newLocalMux().Routes() {
		if (r.Pattern != "/state" && r.Pattern != "/ready") || !r.Public {
			t.Errorf("local route %+v, want only /state and /ready", r)
		}
	}
}

func cookie(user string) *http.Cookie {
	return &http.Cookie{Name: authz.CookieName, Value: authz.TestCookie(user, time.Now().Add(time.Hour).Unix())}
}

// fakeMe stands in for osmosis-auth's /api/me: the owner for any cookie naming "owner",
// whatever grant says for the others, and a 401 for the rest.
func fakeMe(t *testing.T) (url string, grant func(c *http.Cookie, user string, privs ...string)) {
	var mu sync.Mutex
	users := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if c, err := r.Cookie(authz.CookieName); err == nil {
			if body, ok := users[c.Value]; ok {
				fmt.Fprint(w, body)
				return
			}
			if raw, err := base64.URLEncoding.DecodeString(c.Value); err == nil && strings.HasPrefix(string(raw), "owner:") {
				fmt.Fprint(w, `{"user":"owner","owner":true,"role":"osmosis","privileges":["*"]}`)
				return
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"user":null,"role":null,"privileges":[]}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/api/me", func(c *http.Cookie, user string, privs ...string) {
		mu.Lock()
		defer mu.Unlock()
		users[c.Value] = fmt.Sprintf(`{"user":%q,"owner":false,"role":"guest","privileges":["%s"]}`, user, strings.Join(privs, `","`))
	}
}

func request(h http.Handler, method, path string, c *http.Cookie, accept string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://deploy.example.test"+path, nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func concrete(pattern string) string {
	return strings.NewReplacer("{name}", "nothing-by-this-name", "{action}", "install", "{id}", "999999").Replace(pattern)
}

// No /api/ route answers a caller with no cookie: Deploy has no open APIs.
func TestNoAPIIsOpen(t *testing.T) {
	me, _ := fakeMe(t)
	defer authz.SetForTest(me)()
	mux := newMux()
	n := 0
	for _, r := range mux.Routes() {
		if !strings.HasPrefix(r.Pattern, "/api/") {
			continue
		}
		for _, method := range []string{"GET", "POST", "PUT"} {
			n++
			if w := request(mux, method, concrete(r.Pattern), nil, ""); w.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with no cookie: %d, want 401", method, r.Pattern, w.Code)
			}
		}
	}
	if n < 3*7 {
		t.Fatalf("only %d checks: the route list is not what it should be", n)
	}
}

func TestAnonymousPagesGoToTheSignIn(t *testing.T) {
	me, _ := fakeMe(t)
	defer authz.SetForTest(me)()
	mux := newMux()
	for _, p := range []string{"/", "/apps", "/activity", "/settings", "/no-such-page"} {
		w := request(mux, "GET", p, nil, "text/html")
		if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "https://auth.example.test/?next=https%3A%2F%2Fdeploy.example.test") {
			t.Errorf("%s: %d to %q", p, w.Code, w.Header().Get("Location"))
		}
	}
}

// The owner, as osmosis-auth says, sees every page.
func TestOwnerSeesEverything(t *testing.T) {
	me, _ := fakeMe(t)
	defer authz.SetForTest(me)()
	mux := newMux()
	owner := cookie("owner")
	for _, p := range []string{"/", "/apps", "/activity", "/settings", "/api/overview", "/api/pushes", "/api/week"} {
		if w := request(mux, "GET", p, owner, "text/html"); w.Code != http.StatusOK {
			t.Errorf("owner %s: %d", p, w.Code)
		}
	}
	if w := request(mux, "GET", "/", owner, "text/html"); !strings.Contains(w.Body.String(), `<div id="osmosis-ver">dev</div>`) ||
		!strings.Contains(w.Body.String(), "osmosis-fit.js") {
		t.Error("the page lacks the fleet's version badge or fit script")
	}
	if w := request(mux, "GET", "/no-such-page", owner, "text/html"); w.Code != http.StatusNotFound {
		t.Errorf("owner, unknown page: %d, want the 404 page", w.Code)
	}
	// Past the wall, the handler itself answers: an unknown app, or "only watching".
	if w := request(mux, "POST", "/api/app/nothing-by-this-name/install", owner, ""); w.Code != http.StatusNotFound && w.Code != http.StatusConflict {
		t.Errorf("owner install: %d, want the handler's 404 or 409", w.Code)
	}
}

// Deploy is one page: the address follows the tab and the open app, but only by replacing it. A pushed
// entry is a "back" step, which the phone then offers as a swipe from the screen's edge.
func TestThePageAddsNoBackSteps(t *testing.T) {
	me, _ := fakeMe(t)
	defer authz.SetForTest(me)()
	body := request(newMux(), "GET", "/", cookie("owner"), "text/html").Body.String()
	if !strings.Contains(body, "history.replaceState(") {
		t.Fatal("the page no longer keeps its address in step with the tab and the open app")
	}
	for _, bad := range []string{"pushState", "popstate", "history.back", "history.go(", "location.hash"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page uses %q: tabs and sheets must not add or walk history entries", bad)
		}
	}
}

func TestOthersGetOnlyWhatTheyHold(t *testing.T) {
	me, grant := fakeMe(t)
	defer authz.SetForTest(me)()
	mux := newMux()
	viewer, editor, healthOnly, lights := cookie("vera"), cookie("dan"), cookie("hal"), cookie("gus")
	grant(viewer, "vera", "deploy:view")
	grant(editor, "dan", "deploy:view", "deploy:edit")
	grant(healthOnly, "hal", "health:view", "health:deploy")
	grant(lights, "gus", "home-control:lights")

	cases := []struct {
		who    string
		c      *http.Cookie
		method string
		path   string
		code   int
	}{
		{"viewer", viewer, "GET", "/apps", 200},
		{"viewer", viewer, "GET", "/api/overview", 200},
		{"viewer", viewer, "GET", "/api/settings", 403}, // says whether the secrets are set
		{"viewer", viewer, "PUT", "/api/settings", 403},
		{"viewer", viewer, "POST", "/api/app/nothing-by-this-name/install", 403},
		{"viewer", viewer, "POST", "/api/app/nothing-by-this-name/takedown", 403},
		{"viewer", viewer, "PUT", "/api/app/nothing-by-this-name/settings", 403},
		{"viewer", viewer, "POST", "/api/queue/1/cancel", 403},
		{"viewer", viewer, "POST", "/api/apps", 403},
		{"editor", editor, "GET", "/api/settings", 200},
		{"Health's privileges only", healthOnly, "GET", "/api/overview", 403},
		{"lights only", lights, "GET", "/api/pushes", 403},
	}
	for _, c := range cases {
		if w := request(mux, c.method, c.path, c.c, ""); w.Code != c.code {
			t.Errorf("%s %s %s: %d, want %d (%s)", c.who, c.method, c.path, w.Code, c.code, strings.TrimSpace(w.Body.String()))
		}
	}
}

func TestNoAccessPage(t *testing.T) {
	me, grant := fakeMe(t)
	defer authz.SetForTest(me)()
	lights := cookie("gus")
	grant(lights, "gus", "home-control:lights")
	w := request(newMux(), "GET", "/apps?app=x", lights, "text/html,application/xhtml+xml")
	body := w.Body.String()
	if w.Code != http.StatusForbidden || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("%d %q, want a 403 page", w.Code, w.Header().Get("Content-Type"))
	}
	for _, want := range []string{
		"Deploy", `href="https://auth.example.test/logout?next=https%3A%2F%2Fdeploy.example.test%2Fapps%3Fapp%3Dx"`,
		`<div id="osmosis-ver">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no-access page lacks %q", want)
		}
	}
	if strings.Contains(body, "{{") || strings.Contains(body, "·") {
		t.Error("no-access page has a placeholder or a middle dot left in it")
	}
}

func TestWebhookIsJudgedByItsSignatureNotACookie(t *testing.T) {
	me, _ := fakeMe(t)
	defer authz.SetForTest(me)()
	w := request(newMux(), "POST", "/hooks/github", nil, "")
	if w.Code == http.StatusOK || w.Code == http.StatusSeeOther || strings.TrimSpace(w.Body.String()) == "unauthorized" {
		t.Fatalf("%d %q: the webhook's own check did not answer", w.Code, w.Body.String())
	}
}

// The local port answers the VPS itself and nothing that came through a proxy or a browser.
func TestTheLocalPortIsForTheVPSOnly(t *testing.T) {
	mux := newLocalMux()
	call := func(remote string, header ...string) int {
		r := httptest.NewRequest("GET", "http://127.0.0.1:8203/state", nil)
		r.RemoteAddr = remote
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	if c := call("127.0.0.1:5000"); c != http.StatusOK {
		t.Errorf("from the VPS: %d, want 200", c)
	}
	if c := call("203.0.113.9:5000"); c != http.StatusForbidden {
		t.Errorf("from elsewhere: %d, want 403", c)
	}
	for _, h := range []string{"X-Forwarded-For", "Origin", "Sec-Fetch-Site", "Via"} {
		if c := call("127.0.0.1:5000", h, "x"); c != http.StatusForbidden {
			t.Errorf("from the VPS with %s: %d, want 403", h, c)
		}
	}
}

// Health reads every app's release state from the local port, but only when it asks:
// the plain reply, polled every second, must not probe every app each time.
func TestTheLocalStateCarriesStatusOnlyWhenAsked(t *testing.T) {
	get := func(path string) map[string]json.RawMessage {
		r := httptest.NewRequest("GET", "http://127.0.0.1:8203"+path, nil)
		r.RemoteAddr = "127.0.0.1:5000"
		w := httptest.NewRecorder()
		newLocalMux().ServeHTTP(w, r)
		var out map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %d %q", path, w.Code, w.Body.String())
		}
		return out
	}
	if _, ok := get("/state")["status"]; ok {
		t.Error("the plain /state reply carries the status rows")
	}
	st, ok := get("/state?status=1")["status"]
	if !ok || !strings.HasPrefix(string(st), "[") {
		t.Errorf("/state?status=1: status = %s, want a list", st)
	}
}

// Alerts go to Health's inbox with the full Deploy address, and ntfy only takes over
// when no phone took it.
func TestAlertsGoThroughHealth(t *testing.T) {
	var got string
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(strings.Builder)
		fmt.Fprint(buf, r.Header.Get("Content-Type"), " ")
		b := make([]byte, 512)
		n, _ := r.Body.Read(b)
		buf.Write(b[:n])
		got = buf.String()
		w.WriteHeader(code)
	}))
	defer srv.Close()
	old := inboxURL
	inboxURL = srv.URL
	defer func() { inboxURL = old }()
	if !sendToHealth("Deploy failed", "notes", "https://deploy.example.test/apps?app=notes") {
		t.Fatal("a phone took it, but sendToHealth said no")
	}
	if !strings.Contains(got, `"url":"https://deploy.example.test/apps?app=notes"`) || !strings.HasPrefix(got, "application/json") {
		t.Errorf("inbox got %q", got)
	}
	code = http.StatusServiceUnavailable
	if sendToHealth("t", "m", "https://deploy.example.test/") {
		t.Error("no phone took it, but sendToHealth said yes")
	}
}

// The stylesheet blocks the first frame: the page asks for it under the release's address, which the phone keeps
// for a year, so an opening never waits to ask for it again. Any other address is revalidated.
func TestTheStylesheetIsKeptUnderTheReleaseAddress(t *testing.T) {
	me, _ := fakeMe(t)
	defer authz.SetForTest(me)()
	old := version
	version = "v99-abc1234"
	defer func() { version = old }()
	mux := newMux()
	body := request(mux, "GET", "/", cookie("owner"), "text/html").Body.String()
	if !strings.Contains(body, `href="/brand.css?v=v99-abc1234"`) {
		t.Fatal("the page asks for /brand.css without the release in its address")
	}
	if cc := request(mux, "GET", "/brand.css?v=v99-abc1234", nil, "").Header().Get("Cache-Control"); cc != "private, max-age=31536000, immutable" {
		t.Errorf("the release's stylesheet: Cache-Control %q, want it kept for a year", cc)
	}
	if cc := request(mux, "GET", "/brand.css?v=v98-old", nil, "").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("another release's address: Cache-Control %q, want no-cache", cc)
	}
}

// During a tab switch the browser gives a tap to the whole page (Chrome) or sends no click at all (iPhone), so a quick
// second tap was lost. It is matched to a tab by position on pointerup, and the switch it overtakes must stop there.
func TestLastTabTappedWins(t *testing.T) {
	page, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"document.addEventListener('pointerup'", "tabAt(e) !== p.a", "sliding.skipTransition()", "if (mine !== trip) { return; }"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("index.html lacks %q: a tap during a tab switch can be lost", want)
		}
	}
}
