package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/osama-salman99/deployer/authz"
)

// The page's live feed, already open, ends once its cookie is signed out: the sign-in
// service is asked about an open feed again and again, not only when it opens.
func TestTheLiveFeedEndsOnceItsCookieIsSignedOut(t *testing.T) {
	const every = 100 * time.Millisecond
	c := cookie("gus")
	var mu sync.Mutex
	signedIn := true
	me := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ok := signedIn
		mu.Unlock()
		got, err := r.Cookie(authz.CookieName)
		if !ok || err != nil || got.Value != c.Value {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"user":null,"role":null,"privileges":[]}`)
			return
		}
		fmt.Fprint(w, `{"user":"gus","owner":false,"role":"guest","privileges":["deploy:view"]}`)
	}))
	defer me.Close()
	defer authz.SetForTestEvery(me.URL+"/api/me", every)()

	srv := httptest.NewServer(newMux())
	defer srv.Close()
	defer srv.CloseClientConnections()

	req, _ := http.NewRequest("GET", srv.URL+"/api/live", nil)
	req.AddCookie(c)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("opening the feed: %d, want 200", resp.StatusCode)
	}
	ended := make(chan struct{})
	go func() {
		io.Copy(io.Discard, resp.Body)
		close(ended)
	}()
	select {
	case <-ended:
		t.Fatal("the feed ended while still signed in")
	case <-time.After(3 * every):
	}

	mu.Lock()
	signedIn = false
	mu.Unlock()
	select {
	case <-ended:
	case <-time.After(10 * every):
		t.Fatalf("the feed is still open %v after its cookie was signed out", 10*every)
	}
}
