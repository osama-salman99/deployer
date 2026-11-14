package authz

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAuth stands in for osmosis-auth's /api/me: it answers for the cookies it knows,
// and can be switched to failing (500) or gone (connection refused) mid-test.
type fakeAuth struct {
	srv   *httptest.Server
	mu    sync.Mutex
	users map[string]string // cookie -> JSON body of a 200; anything else gets a 401
	fail  bool
	calls atomic.Int32
	seen  http.Header
}

func newFakeAuth(t *testing.T) *fakeAuth {
	f := &fakeAuth{users: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.seen = r.Header.Clone()
		if f.fail {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		c, err := r.Cookie(CookieName)
		body, ok := f.users[valueOr(c, err)]
		if r.URL.Path != "/api/me" || !ok {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"user":null,"role":null,"privileges":[]}`)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func valueOr(c *http.Cookie, err error) string {
	if err != nil {
		return ""
	}
	return c.Value
}

func (f *fakeAuth) url() string { return f.srv.URL + "/api/me" }

func (f *fakeAuth) grant(cookie, user string, privs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := make([]string, len(privs))
	for i, p := range privs {
		q[i] = `"` + p + `"`
	}
	f.users[cookie] = `{"user":"` + user + `","owner":false,"role":"guest","privileges":[` + strings.Join(q, ",") + `]}`
}

func (f *fakeAuth) revoke(cookie string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.users, cookie)
}

func (f *fakeAuth) setFailing(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = v
}

// clock is a hand-wound time for the cache.
type clock struct{ t time.Time }

func (c *clock) now() time.Time               { return c.t }
func (c *clock) advance(d time.Duration)      { c.t = c.t.Add(d) }
func newClock() *clock                        { return &clock{t: time.Unix(1_900_000_000, 0)} }
func testLookup(url string, c *clock) *lookup { l := newLookup(url); l.now = c.now; return l }

const far = int64(4102444800)

func TestLookupAsksWithTheCookieAlone(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	l := testLookup(f.url(), newClock())
	if got := l.privileges("c1", "alice", far); len(got) != 1 || got[0] != "deploy:view" {
		t.Fatalf("privileges = %v", got)
	}
	if got := f.seen.Get("Cookie"); got != CookieName+"=c1" {
		t.Errorf("sent Cookie %q, want only the sign-in cookie", got)
	}
}

func TestLookupCachesFifteenSeconds(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	c := newClock()
	l := testLookup(f.url(), c)
	l.privileges("c1", "alice", far)
	c.advance(14 * time.Second)
	l.privileges("c1", "alice", far)
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("%d calls within 15 s, want 1", n)
	}
	c.advance(2 * time.Second)
	l.privileges("c1", "alice", far)
	if n := f.calls.Load(); n != 2 {
		t.Fatalf("%d calls after 16 s, want 2", n)
	}
}

// A no is cached like a yes, so a stranger's cookie cannot hammer osmosis-auth.
func TestLookupCachesANo(t *testing.T) {
	f := newFakeAuth(t)
	l := testLookup(f.url(), newClock())
	for i := 0; i < 5; i++ {
		if got := l.privileges("nobody", "bob", far); len(got) != 0 {
			t.Fatalf("privileges = %v for an unknown cookie", got)
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("%d calls, want 1", n)
	}
}

func TestLookupDownWithNothingCachedDenies(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	f.srv.Close() // connection refused
	l := testLookup(f.url(), newClock())
	if got := l.privileges("c1", "alice", far); len(got) != 0 {
		t.Fatalf("osmosis-auth down, nothing cached: got %v, want nothing", got)
	}
}

func TestLookupFailingReusesAYesUpToFiveMinutes(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	c := newClock()
	l := testLookup(f.url(), c)
	l.privileges("c1", "alice", far)
	f.setFailing(true)
	c.advance(4 * time.Minute)
	if got := l.privileges("c1", "alice", far); len(got) != 1 {
		t.Fatalf("4 min after the last yes, osmosis-auth failing: got %v, want the old answer", got)
	}
	c.advance(90 * time.Second)
	if got := l.privileges("c1", "alice", far); len(got) != 0 {
		t.Fatalf("5.5 min after the last yes: got %v, want nothing", got)
	}
	f.setFailing(false)
	c.advance(time.Second)
	if got := l.privileges("c1", "alice", far); len(got) != 1 {
		t.Fatalf("osmosis-auth back: got %v", got)
	}
}

// Once osmosis-auth has said no, an older yes never comes back while it is down.
func TestLookupANoWipesTheOldYes(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	c := newClock()
	l := testLookup(f.url(), c)
	l.privileges("c1", "alice", far)
	f.revoke("c1")
	c.advance(20 * time.Second)
	if got := l.privileges("c1", "alice", far); len(got) != 0 {
		t.Fatalf("after a 401: got %v", got)
	}
	f.setFailing(true)
	c.advance(20 * time.Second)
	if got := l.privileges("c1", "alice", far); len(got) != 0 {
		t.Fatalf("after a 401, then osmosis-auth down: got %v, want nothing", got)
	}
}

func TestLookupNeverPastTheCookiesExpiry(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	c := newClock()
	l := testLookup(f.url(), c)
	exp := c.t.Add(10 * time.Second).Unix()
	l.privileges("c1", "alice", exp)
	f.setFailing(true)
	c.advance(11 * time.Second)
	if got := l.privileges("c1", "alice", exp); len(got) != 0 {
		t.Fatalf("past the cookie's expiry: got %v", got)
	}
}

// An answer is only believed when it is for the cookie's own user, and only the owner
// (never looked up) may hold everything.
func TestLookupDistrustsOddAnswers(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "mallory", "deploy:view")
	f.grant("c2", "bob", "*", "deploy:view", "BAD", "deploy:edit")
	l := testLookup(f.url(), newClock())
	if got := l.privileges("c1", "alice", far); len(got) != 0 {
		t.Errorf("answer for another user believed: %v", got)
	}
	got := l.privileges("c2", "bob", far)
	if strings.Join(got, ",") != "deploy:view,deploy:edit" {
		t.Errorf("privileges = %v, want deploy:view,deploy:edit", got)
	}
}

func TestLookupFollowsNoRedirect(t *testing.T) {
	var hops atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		fmt.Fprint(w, `{"user":"alice","privileges":["deploy:view"]}`)
	}))
	defer elsewhere.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	}))
	defer redirect.Close()
	l := testLookup(redirect.URL, newClock())
	if got := l.privileges("c1", "alice", far); len(got) != 0 || hops.Load() != 0 {
		t.Fatalf("followed a redirect: %v, %d hops", got, hops.Load())
	}
}

func TestLookupGivesUpQuickly(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	l := testLookup(slow.URL, newClock())
	start := time.Now()
	if got := l.privileges("c1", "alice", far); len(got) != 0 {
		t.Fatalf("got %v from a server that never answered", got)
	}
	if d := time.Since(start); d > 2500*time.Millisecond {
		t.Fatalf("waited %v, want about 1.5 s at most", d)
	}
}

func TestLookupCacheStaysBounded(t *testing.T) {
	f := newFakeAuth(t)
	c := newClock()
	l := testLookup(f.url(), c)
	for i := 0; i < maxEntries+50; i++ {
		l.privileges(fmt.Sprint("cookie-", i), "u", far)
		c.advance(time.Millisecond)
	}
	if n := len(l.cache); n > maxEntries {
		t.Fatalf("cache holds %d entries, bound is %d", n, maxEntries)
	}
	if _, ok := l.cache[hashOf("cookie-0")]; ok {
		t.Error("the oldest entry survived")
	}
	if _, ok := l.cache[hashOf(fmt.Sprint("cookie-", maxEntries+49))]; !ok {
		t.Error("the newest entry was dropped")
	}
}

func hashOf(cookie string) [32]byte { return sha256.Sum256([]byte(cookie)) }
