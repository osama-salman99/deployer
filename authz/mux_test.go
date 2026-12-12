package authz

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const tKey = "unit-test-signing-key"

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
	return &http.Cookie{Name: CookieName, Value: Mint(tKey, "owner", user, time.Now().Add(time.Hour).Unix())}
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
	defer SetForTest(tKey, "owner", f.url())()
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
	defer SetForTest(tKey, "owner", f.url())()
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

// The owner gets everything from the cookie alone: osmosis-auth is not even running here.
func TestOwnerNeedsNoNetwork(t *testing.T) {
	defer SetForTest(tKey, "owner", "http://127.0.0.1:1/api/me")()
	m := testMux()
	for _, c := range []struct{ method, path string }{{"GET", "/"}, {"GET", "/api/status"}, {"POST", "/api/redeploy/x"}, {"POST", "/api/status"}} {
		if w := do(m, c.method, c.path, cookieFor("owner"), html); w.Code != http.StatusOK {
			t.Errorf("owner %s %s: %d, want 200", c.method, c.path, w.Code)
		}
	}
}

func TestGuestPrivileges(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(tKey, "owner", f.url())()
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

// Someone osmosis-auth no longer knows (deleted, signed out everywhere) is told they have
// no access, never sent back to the login, which would send them straight back here.
func TestUnknownToAuthIsNoAccessNotALoop(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(tKey, "owner", f.url())()
	w := do(testMux(), "GET", "/", cookieFor("ghost"), html)
	if w.Code != http.StatusForbidden || !strings.HasPrefix(w.Body.String(), "NO ACCESS PAGE") {
		t.Fatalf("%d %q, want the no-access page", w.Code, w.Body.String())
	}
}

// Old cookies cannot cross: a v1 signature on a guest is nobody, a v2 on the owner is nobody.
func TestWrongCookieVersionIsAnonymous(t *testing.T) {
	f := newFakeAuth(t)
	defer SetForTest(tKey, "owner", f.url())()
	exp := time.Now().Add(time.Hour).Unix()
	v1Alice := &http.Cookie{Name: CookieName, Value: Mint(tKey, "alice", "alice", exp)} // signed as if alice were the owner
	v2Owner := &http.Cookie{Name: CookieName, Value: Mint(tKey, "someone-else", "owner", exp)}
	f.grant(v1Alice.Value, "alice", "deploy:view", "deploy:edit")
	f.grant(v2Owner.Value, "owner", "deploy:view", "deploy:edit")
	m := testMux()
	for name, c := range map[string]*http.Cookie{"v1 on a guest": v1Alice, "v2 on the owner": v2Owner} {
		if w := do(m, "GET", "/api/status", c, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401 as if not signed in", name, w.Code)
		}
		if w := do(m, "GET", "/", c, html); w.Code != http.StatusSeeOther {
			t.Errorf("%s page: %d, want the sign-in redirect", name, w.Code)
		}
	}
	if n := f.calls.Load(); n != 0 {
		t.Errorf("osmosis-auth asked %d times about invalid cookies", n)
	}
}

// osmosis-auth down from the start: guests get nothing, the owner everything.
func TestAuthDownColdDeniesGuestsNotTheOwner(t *testing.T) {
	f := newFakeAuth(t)
	viewer := cookieFor("vera")
	f.grant(viewer.Value, "vera", "deploy:view")
	f.srv.Close()
	defer SetForTest(tKey, "owner", f.url())()
	m := testMux()
	if w := do(m, "GET", "/api/status", viewer, ""); w.Code != http.StatusForbidden {
		t.Errorf("guest with osmosis-auth down: %d, want 403", w.Code)
	}
	if w := do(m, "POST", "/api/redeploy/x", cookieFor("owner"), ""); w.Code != http.StatusOK {
		t.Errorf("owner with osmosis-auth down: %d, want 200", w.Code)
	}
}

// A route that declares no valid privilege refuses everyone, the owner included.
func TestRouteWithoutAValidPrivilegeRefusesEveryone(t *testing.T) {
	defer SetForTest(tKey, "owner", "http://127.0.0.1:1/api/me")()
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
