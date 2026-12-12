package authz

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ok(w http.ResponseWriter, r *http.Request) { w.Write([]byte("handler ran")) }

func testMux() *Mux {
	m := NewMux()
	m.RouteRW("/", View, Edit, ok)
	m.RouteRW("/api/status", View, Edit, ok)
	m.Route("/api/redeploy/", Edit, ok)
	m.Public("/api/fleet", ok)
	m.NoAccessPage = func(w http.ResponseWriter, r *http.Request, signOut string) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("NO ACCESS PAGE " + signOut))
	}
	return m
}

func cookieFor(user string) *http.Cookie {
	return &http.Cookie{Name: CookieName, Value: TestCookie(user, time.Now().Add(time.Hour).Unix())}
}

func do(m http.Handler, method, target string, c *http.Cookie, accept string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://deploy.example.test"+target, nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	return w
}

const html = "text/html,application/xhtml+xml"

// A visitor who names another host must not get a sign-in link that leads back to it.
func TestLoginLinkIgnoresTheRequestedHost(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(f.url())()
	m := testMux()

	r := httptest.NewRequest("GET", "https://evil.example/builds", nil)
	r.Header.Set("Accept", html)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if loc := w.Header().Get("Location"); loc != "https://auth.example.test/?next=https%3A%2F%2Fdeploy.example.test%2Fbuilds" {
		t.Errorf("sign-in link = %q, want it back to Deploy's own address", loc)
	}
	lights := cookieFor("gus")
	f.grant(lights.Value, "gus", "home-control:lights")
	r = httptest.NewRequest("GET", "https://evil.example/builds", nil)
	r.Header.Set("Accept", html)
	r.AddCookie(lights)
	w = httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "NO ACCESS PAGE") || strings.Contains(w.Body.String(), "evil.example") {
		t.Errorf("sign-out link names the requested host: %q", w.Body.String())
	}
}

func TestAnonymousGetsTheLoginAsBefore(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(f.url())()
	m := testMux()

	w := do(m, "GET", "/builds?x=1", nil, html)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "https://auth.example.test/?next=https%3A%2F%2Fdeploy.example.test%2Fbuilds%3Fx%3D1" {
		t.Errorf("page: %d to %q, want 303 to the sign-in", w.Code, w.Header().Get("Location"))
	}
	if w := do(m, "GET", "/api/status", nil, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("api: %d, want 401", w.Code)
	}
	if c := w.Header().Get("Cache-Control"); c != "no-store" {
		t.Errorf("way to the sign-in: Cache-Control %q, want no-store", c)
	}
	if w := do(m, "GET", "/api/status", nil, ""); w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("signed-out api answer: Cache-Control %q, want no-store", w.Header().Get("Cache-Control"))
	}
	if w := do(m, "GET", "/api/fleet", nil, ""); w.Code != http.StatusOK {
		t.Errorf("public route: %d, want 200", w.Code)
	}
	if n := f.calls.Load(); n != 0 {
		t.Errorf("asked osmosis-auth %d times about nobody", n)
	}
}

// The owner, as osmosis-auth says, gets everything.
func TestOwnerHasEverything(t *testing.T) {
	defer SetForTest(newFakeAuth(t).url())()
	m := testMux()
	for _, c := range []struct{ method, path string }{{"GET", "/"}, {"GET", "/api/status"}, {"POST", "/api/redeploy/x"}, {"POST", "/api/status"}} {
		if w := do(m, c.method, c.path, cookieFor("owner"), html); w.Code != http.StatusOK {
			t.Errorf("owner %s %s: %d, want 200", c.method, c.path, w.Code)
		}
	}
}

func TestGuestPrivileges(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(f.url())()
	m := testMux()
	viewer, deployer, lights := cookieFor("vera"), cookieFor("dan"), cookieFor("gus")
	f.grant(viewer.Value, "vera", "deploy:view")
	f.grant(deployer.Value, "dan", "deploy:view", "deploy:edit")
	f.grant(lights.Value, "gus", "home-control:lights")

	cases := []struct {
		name   string
		c      *http.Cookie
		method string
		path   string
		accept string
		code   int
		body   string
	}{
		{"viewer reads a page", viewer, "GET", "/", html, 200, "handler ran"},
		{"viewer reads the api", viewer, "GET", "/api/status", "", 200, "handler ran"},
		{"viewer HEAD", viewer, "HEAD", "/api/status", "", 200, "handler ran"},
		{"viewer may not redeploy", viewer, "POST", "/api/redeploy/x", "", 403, `{"error":"not allowed"}`},
		{"viewer may not post to a read route", viewer, "POST", "/api/status", "", 403, `{"error":"not allowed"}`},
		{"viewer may not read a deploy-only route", viewer, "GET", "/api/redeploy/x", "", 403, `{"error":"not allowed"}`},
		{"viewer, page they may not use", viewer, "GET", "/api/redeploy/x", html, 403, "Not allowed."},
		{"deployer redeploys", deployer, "POST", "/api/redeploy/x", "", 200, "handler ran"},
		{"lights only: page", lights, "GET", "/builds", html, 403, "NO ACCESS PAGE https://auth.example.test/logout?next=https%3A%2F%2Fdeploy.example.test%2Fbuilds"},
		{"lights only: api", lights, "GET", "/api/status", "", 403, `{"error":"no access"}`},
		{"lights only: public", lights, "GET", "/api/fleet", "", 200, "handler ran"},
	}
	for _, c := range cases {
		w := do(m, c.method, c.path, c.c, c.accept)
		if w.Code != c.code || strings.TrimSpace(w.Body.String()) != c.body {
			t.Errorf("%s: %d %q, want %d %q", c.name, w.Code, strings.TrimSpace(w.Body.String()), c.code, c.body)
		}
		if w.Code == http.StatusSeeOther {
			t.Errorf("%s: sent a signed-in user back to the login", c.name)
		}
	}
}

// Someone osmosis-auth does not know (deleted, signed out everywhere) is not signed in
// here either: the sign-in page agrees, so it shows the login instead of sending them back.
func TestUnknownToAuthIsSignedOut(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(f.url())()
	w := do(testMux(), "GET", "/", cookieFor("ghost"), html)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "https://auth.example.test/?next=") {
		t.Fatalf("%d to %q, want the sign-in redirect", w.Code, w.Header().Get("Location"))
	}
	if w := do(testMux(), "GET", "/api/status", cookieFor("ghost"), ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("api: %d, want 401", w.Code)
	}
}

// A cookie that has expired or does not parse is nobody, and osmosis-auth is not asked.
func TestExpiredOrBrokenCookieAsksNobody(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(f.url())()
	expired := &http.Cookie{Name: CookieName, Value: TestCookie("owner", time.Now().Add(-time.Second).Unix())}
	broken := &http.Cookie{Name: CookieName, Value: "not-a-cookie"}
	f.users[expired.Value] = `{"user":"owner","owner":true,"privileges":["*"]}`
	m := testMux()
	for name, c := range map[string]*http.Cookie{"expired": expired, "broken": broken} {
		if w := do(m, "GET", "/api/status", c, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401 as if not signed in", name, w.Code)
		}
		if w := do(m, "GET", "/", c, html); w.Code != http.StatusSeeOther {
			t.Errorf("%s page: %d, want the sign-in redirect", name, w.Code)
		}
	}
	if n := f.calls.Load(); n != 0 {
		t.Errorf("osmosis-auth asked %d times about cookies that cannot be valid", n)
	}
}

// osmosis-auth down from the start: nobody is signed in, the owner included.
func TestAuthDownColdSignsNobodyIn(t *testing.T) {
	f := newFakeAuth(t)
	viewer := cookieFor("vera")
	f.grant(viewer.Value, "vera", "deploy:view")
	f.srv.Close()
	defer SetForTest(f.url())()
	m := testMux()
	if w := do(m, "GET", "/api/status", viewer, ""); w.Code != http.StatusUnauthorized {
		t.Errorf("guest with osmosis-auth down: %d, want 401", w.Code)
	}
	if w := do(m, "POST", "/api/redeploy/x", cookieFor("owner"), ""); w.Code != http.StatusUnauthorized {
		t.Errorf("owner with osmosis-auth down, never checked: %d, want 401", w.Code)
	}
}

// osmosis-auth restarting: cookies it already said yes to keep working.
func TestAuthDownKeepsCheckedCookies(t *testing.T) {
	f := newFakeAuth(t)
	viewer, owner := cookieFor("vera"), cookieFor("owner")
	f.grant(viewer.Value, "vera", "deploy:view")
	defer SetForTest(f.url())()
	m := testMux()
	do(m, "GET", "/api/status", viewer, "")
	do(m, "GET", "/api/status", owner, "")
	f.setFailing(true)
	current().lookup.now = func() time.Time { return time.Now().Add(time.Minute) }
	if w := do(m, "GET", "/api/status", viewer, ""); w.Code != http.StatusOK {
		t.Errorf("guest a minute into an outage: %d, want 200", w.Code)
	}
	if w := do(m, "POST", "/api/redeploy/x", owner, ""); w.Code != http.StatusOK {
		t.Errorf("owner a minute into an outage: %d, want 200", w.Code)
	}
}

// A route that declares no valid privilege refuses everyone, the owner included.
func TestRouteWithoutAValidPrivilegeRefusesEveryone(t *testing.T) {
	defer SetForTest(newFakeAuth(t).url())()
	m := NewMux()
	m.Route("/a", "", ok)
	m.RouteRW("/b", View, "deploy", ok)
	if w := do(m, "GET", "/a", cookieFor("owner"), ""); w.Code != http.StatusForbidden {
		t.Errorf("empty privilege: %d, want 403", w.Code)
	}
	if w := do(m, "POST", "/b", cookieFor("owner"), ""); w.Code != http.StatusForbidden {
		t.Errorf("malformed write privilege: %d, want 403", w.Code)
	}
	if w := do(m, "GET", "/b", cookieFor("owner"), ""); w.Code != http.StatusOK {
		t.Errorf("valid read privilege: %d, want 200", w.Code)
	}
}

func TestUnregisteredPathIs404(t *testing.T) {
	m := NewMux()
	m.Public("/notify", ok)
	if w := do(m, "GET", "/other", nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("%d, want 404", w.Code)
	}
}

func TestRoutesListsWhatEachNeeds(t *testing.T) {
	got, _ := json.Marshal(testMux().Routes())
	want := `[{"Pattern":"/","Public":false,"Read":"deploy:view","Write":"deploy:edit"},` +
		`{"Pattern":"/api/status","Public":false,"Read":"deploy:view","Write":"deploy:edit"},` +
		`{"Pattern":"/api/redeploy/","Public":false,"Read":"deploy:edit","Write":"deploy:edit"},` +
		`{"Pattern":"/api/fleet","Public":true,"Read":"","Write":""}]`
	if string(got) != want {
		t.Fatalf("routes:\n%s\nwant\n%s", got, want)
	}
}
