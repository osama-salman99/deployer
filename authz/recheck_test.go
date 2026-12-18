package authz

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const testRecheck = 100 * time.Millisecond

// openFeed starts a walled route that stays open like a live feed, asked about again
// every testRecheck, and opens it with cookie. ended closes when the response ends.
func openFeed(t *testing.T, f *fakeAuth, cookie string) (ended chan struct{}) {
	t.Helper()
	t.Cleanup(SetForTestEvery(f.url(), testRecheck))
	m := NewMux()
	m.Route("/feed", View, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: open\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest("GET", srv.URL+"/feed", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("opening the feed: %d, want 200", resp.StatusCode)
	}
	ended = make(chan struct{})
	go func() {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		close(ended)
	}()
	t.Cleanup(func() { srv.CloseClientConnections(); <-ended })
	return ended
}

func endsWithin(t *testing.T, ended chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-ended:
	case <-time.After(d):
		t.Fatalf("%s: the feed is still open after %v", what, d)
	}
}

func staysOpen(t *testing.T, ended chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-ended:
		t.Fatalf("%s: the feed ended", what)
	case <-time.After(d):
	}
}

func (f *fakeAuth) grantOwner(cookie, user string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[cookie] = `{"user":"` + user + `","owner":true,"role":"osmosis","privileges":["*"]}`
}

// A feed that is already open ends once its cookie is signed out.
func TestAnOpenFeedEndsOnceItsCookieIsSignedOut(t *testing.T) {
	f := newFakeAuth(t)
	cookie := TestCookie("gus", far)
	f.grant(cookie, "gus", View)
	ended := openFeed(t, f, cookie)
	staysOpen(t, ended, 4*testRecheck, "still signed in")
	f.revoke(cookie)
	endsWithin(t, ended, 10*testRecheck, "signed out")
}

// The owner is asked about again like anyone else.
func TestAnOpenFeedEndsForASignedOutOwnerToo(t *testing.T) {
	f := newFakeAuth(t)
	cookie := TestCookie("boss", far)
	f.grantOwner(cookie, "boss")
	ended := openFeed(t, f, cookie)
	f.revoke(cookie)
	endsWithin(t, ended, 10*testRecheck, "owner signed out")
}

// Taking the privilege away ends the feed, though the cookie still signs in.
func TestAnOpenFeedEndsOnceItsPrivilegeIsTakenAway(t *testing.T) {
	f := newFakeAuth(t)
	cookie := TestCookie("gus", far)
	f.grant(cookie, "gus", View)
	ended := openFeed(t, f, cookie)
	f.grant(cookie, "gus", "cart:view")
	endsWithin(t, ended, 10*testRecheck, "privilege taken away")
}

// While osmosis-auth cannot answer, the owner's last yes keeps the feed; a no once it
// is back ends it.
func TestAnOpenFeedKeepsTheOwnerWhileSignInIsUnreachable(t *testing.T) {
	f := newFakeAuth(t)
	cookie := TestCookie("boss", far)
	f.grantOwner(cookie, "boss")
	ended := openFeed(t, f, cookie)
	f.setFailing(true)
	f.revoke(cookie)
	staysOpen(t, ended, 5*testRecheck, "osmosis-auth failing")
	f.setFailing(false)
	endsWithin(t, ended, 10*testRecheck, "osmosis-auth back and refusing")
}

// A request that is over before the first recheck asks osmosis-auth only once.
func TestAShortRequestIsAskedAboutOnce(t *testing.T) {
	f := newFakeAuth(t)
	t.Cleanup(SetForTestEvery(f.url(), testRecheck))
	cookie := TestCookie("gus", far)
	f.grant(cookie, "gus", View)
	m := NewMux()
	m.Route("/page", View, func(w http.ResponseWriter, r *http.Request) {})
	r := httptest.NewRequest("GET", "/page", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
	m.ServeHTTP(httptest.NewRecorder(), r)
	time.Sleep(3 * testRecheck)
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("osmosis-auth was asked %d times, want 1", n)
	}
}
