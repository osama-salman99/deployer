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

// fakeAuth stands in for osmosis-auth's /api/me: it answers for the cookies it knows
// (and the owner for any cookie naming "owner"), and can be switched to failing (503)
// or gone (connection refused) mid-test.
type fakeAuth struct {
	srv   *httptest.Server
	mu    sync.Mutex
	users map[string]string // cookie -> JSON body of a 200; anything else gets a 401
	fail  bool
	hold  chan struct{} // when set, every answer waits for it to close
	calls atomic.Int32
	seen  http.Header
}

func newFakeAuth(t *testing.T) *fakeAuth {
	f := &fakeAuth{users: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.mu.Lock()
		hold := f.hold
		f.mu.Unlock()
		if hold != nil {
			<-hold
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.seen = r.Header.Clone()
		if f.fail {
			http.Error(w, `{"error":"unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		c, err := r.Cookie(CookieName)
		value := valueOr(c, err)
		body, ok := f.users[value]
		if !ok {
			if user, _, valid := parseCookie(value, time.Now().Unix()); valid && user == "owner" {
				body, ok = `{"user":"owner","owner":true,"role":"osmosis","privileges":["*"]}`, true
			}
		}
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
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{t: time.Unix(1_900_000_000, 0)} }
func testLookup(url string, c *clock) *lookup {
	l := newLookup(url)
	l.now = c.now
	return l
}

const far = int64(4102444800)

// privileges is what the holder of cookie may do, or nil when they are not signed in.
func (l *lookup) privileges(cookie, user string, exp int64) []string {
	p, ok := l.principal(cookie, user, exp)
	if !ok {
		return nil
	}
	return p.Privileges
}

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

// The owner is whoever osmosis-auth says is the owner, with every privilege.
func TestLookupOwnerFromTheAnswer(t *testing.T) {
	f := newFakeAuth(t)
	f.users["c1"] = `{"user":"boss","owner":true,"role":"osmosis","privileges":["*"]}`
	f.grant("c2", "owner", "deploy:view") // named "owner", but not the owner
	l := testLookup(f.url(), newClock())
	p, ok := l.principal("c1", "boss", far)
	if !ok || !p.Owner || p.User != "boss" || !p.Has("anything:new") {
		t.Fatalf("owner answer: %+v, %v", p, ok)
	}
	p, ok = l.principal("c2", "owner", far)
	if !ok || p.Owner || p.Has(Edit) || !p.Has(View) {
		t.Fatalf("guest named owner: %+v, %v", p, ok)
	}
}

func TestLookupGuestGetsItsPrivileges(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "gus", "home-control:lights", "deploy:view")
	l := testLookup(f.url(), newClock())
	p, ok := l.principal("c1", "gus", far)
	if !ok || p.Owner || strings.Join(p.Privileges, ",") != "home-control:lights,deploy:view" {
		t.Fatalf("guest: %+v, %v", p, ok)
	}
}

func TestLookupA401IsNotSignedIn(t *testing.T) {
	f := newFakeAuth(t)
	l := testLookup(f.url(), newClock())
	if p, ok := l.principal("nobody", "bob", far); ok {
		t.Fatalf("401 gave %+v", p)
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
		if _, ok := l.principal("nobody", "bob", far); ok {
			t.Fatal("an unknown cookie signed someone in")
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("%d calls, want 1", n)
	}
}

func TestLookupDownWithNothingCachedIsNotSignedIn(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	f.srv.Close() // connection refused
	l := testLookup(f.url(), newClock())
	if p, ok := l.principal("c1", "alice", far); ok {
		t.Fatalf("osmosis-auth down, nothing cached: got %+v", p)
	}
	if p, ok := l.principal("owner-cookie", "owner", far); ok {
		t.Fatalf("osmosis-auth down, nothing cached, owner's name: got %+v", p)
	}
}

func TestLookupFailingReusesAGuestsYesUpToFiveMinutes(t *testing.T) {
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
	if _, ok := l.principal("c1", "alice", far); ok {
		t.Fatal("5.5 min after the last yes: still signed in")
	}
	f.setFailing(false)
	c.advance(time.Second)
	if got := l.privileges("c1", "alice", far); len(got) != 1 {
		t.Fatalf("osmosis-auth back: got %v", got)
	}
}

// The owner keeps working through an osmosis-auth restart of any length, up to the
// cookie's own expiry and never past it.
func TestLookupFailingReusesTheOwnersYesUntilTheCookieExpires(t *testing.T) {
	f := newFakeAuth(t)
	c := newClock()
	l := testLookup(f.url(), c)
	cookie := TestCookie("owner", far)
	exp := c.now().Add(3 * time.Hour).Unix()
	if p, ok := l.principal(cookie, "owner", exp); !ok || !p.Owner {
		t.Fatalf("owner: %+v, %v", p, ok)
	}
	f.setFailing(true)
	c.advance(2 * time.Hour)
	if p, ok := l.principal(cookie, "owner", exp); !ok || !p.Owner {
		t.Fatalf("2 h into an osmosis-auth outage: %+v, %v, want the owner still", p, ok)
	}
	f.srv.Close()
	c.advance(59 * time.Minute)
	if p, ok := l.principal(cookie, "owner", exp); !ok || !p.Owner {
		t.Fatalf("osmosis-auth gone, cookie not yet expired: %+v, %v", p, ok)
	}
	c.advance(2 * time.Minute)
	if p, ok := l.principal(cookie, "owner", exp); ok {
		t.Fatalf("past the cookie's expiry: %+v", p)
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
	if _, ok := l.principal("c1", "alice", far); ok {
		t.Fatal("after a 401: still signed in")
	}
	f.setFailing(true)
	c.advance(20 * time.Second)
	if _, ok := l.principal("c1", "alice", far); ok {
		t.Fatal("after a 401, then osmosis-auth down: signed in again")
	}
}

func TestLookupNeverPastTheCookiesExpiry(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	c := newClock()
	l := testLookup(f.url(), c)
	exp := c.now().Add(10 * time.Second).Unix()
	l.privileges("c1", "alice", exp)
	f.setFailing(true)
	c.advance(11 * time.Second)
	if _, ok := l.principal("c1", "alice", exp); ok {
		t.Fatal("past the cookie's expiry: still signed in")
	}
}

// An answer about anyone but the cookie's own user is a refusal, and only the owner
// may hold everything.
func TestLookupDistrustsOddAnswers(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "mallory", "deploy:view")
	f.grant("c2", "bob", "*", "deploy:view", "BAD", "deploy:edit")
	f.users["c3"] = `{"user":"owner","owner":true,"privileges":["*"]}`
	f.users["c4"] = `{"user":"carol","privileges":["deploy:view"]}` // no owner field
	f.users["c5"] = `not json`
	l := testLookup(f.url(), newClock())
	if p, ok := l.principal("c1", "alice", far); ok {
		t.Errorf("answer for another user believed: %+v", p)
	}
	if got := l.privileges("c2", "bob", far); strings.Join(got, ",") != "deploy:view,deploy:edit" {
		t.Errorf("privileges = %v, want deploy:view,deploy:edit", got)
	}
	if p, ok := l.principal("c3", "alice", far); ok {
		t.Errorf("an owner answer for another name believed: %+v", p)
	}
	if p, ok := l.principal("c4", "carol", far); ok {
		t.Errorf("an answer without owner believed: %+v", p)
	}
	if p, ok := l.principal("c5", "dave", far); ok {
		t.Errorf("an unreadable answer believed: %+v", p)
	}
}

// A mismatched answer is a no: it wipes an earlier yes instead of being treated as an outage.
func TestLookupMismatchWipesTheOldYes(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	c := newClock()
	l := testLookup(f.url(), c)
	l.privileges("c1", "alice", far)
	f.grant("c1", "mallory", "deploy:view")
	c.advance(20 * time.Second)
	if _, ok := l.principal("c1", "alice", far); ok {
		t.Fatal("an answer about mallory kept alice signed in")
	}
	f.setFailing(true)
	c.advance(time.Second)
	if _, ok := l.principal("c1", "alice", far); ok {
		t.Fatal("after a mismatch, then osmosis-auth down: signed in again")
	}
}

// Many requests with the same cookie at once make one call, and all get its answer.
func TestLookupOneCallInFlightPerCookie(t *testing.T) {
	f := newFakeAuth(t)
	f.grant("c1", "alice", "deploy:view")
	f.hold = make(chan struct{})
	l := testLookup(f.url(), newClock())
	var wg sync.WaitGroup
	var signedIn atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if p, ok := l.principal("c1", "alice", far); ok && p.Has(View) {
				signedIn.Add(1)
			}
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for f.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // let the others pile up behind the first
	f.mu.Lock()
	close(f.hold)
	f.hold = nil
	f.mu.Unlock()
	wg.Wait()
	if n := f.calls.Load(); n != 1 {
		t.Errorf("%d calls for one cookie at once, want 1", n)
	}
	if n := signedIn.Load(); n != 20 {
		t.Errorf("%d of 20 requests signed in", n)
	}
}

func TestLookupFollowsNoRedirect(t *testing.T) {
	var hops atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		fmt.Fprint(w, `{"user":"alice","owner":false,"privileges":["deploy:view"]}`)
	}))
	defer elsewhere.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	}))
	defer redirect.Close()
	l := testLookup(redirect.URL, newClock())
	if _, ok := l.principal("c1", "alice", far); ok || hops.Load() != 0 {
		t.Fatalf("followed a redirect: %v, %d hops", ok, hops.Load())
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
	if _, ok := l.principal("c1", "alice", far); ok {
		t.Fatal("signed in by a server that never answered")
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
		l.principal(fmt.Sprint("cookie-", i), "u", far)
		if i == maxEntries-1 {
			l.principal("cookie-0", "u", far) // used again: no longer the oldest
		}
		c.advance(time.Millisecond)
	}
	if n := len(l.cache); n > maxEntries || l.order.Len() != n {
		t.Fatalf("cache holds %d entries (%d in order), bound is %d", n, l.order.Len(), maxEntries)
	}
	if _, ok := l.cache[hashOf("cookie-1")]; ok {
		t.Error("the least recently used entry survived")
	}
	if _, ok := l.cache[hashOf("cookie-0")]; !ok {
		t.Error("an entry used again was dropped as if it were the oldest")
	}
	if _, ok := l.cache[hashOf(fmt.Sprint("cookie-", maxEntries+49))]; !ok {
		t.Error("the newest entry was dropped")
	}
}

func hashOf(cookie string) [32]byte { return sha256.Sum256([]byte(cookie)) }
