package authz

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

// How long osmosis-auth's answers are trusted.
const (
	freshFor   = 15 * time.Second // any answer, 200 or 401, is reused this long
	staleFor   = 5 * time.Minute  // a 200 is reused this long while osmosis-auth cannot answer
	maxEntries = 1000
)

// lookup asks osmosis-auth what a signed-in non-owner may do, through the loopback
// listener that follows its live copy. The owner never comes here.
type lookup struct {
	url    string
	client *http.Client
	now    func() time.Time

	mu    sync.Mutex
	cache map[[32]byte]*entry // keyed by the SHA-256 of the cookie, never the cookie itself
}

type entry struct {
	at    time.Time // when the last 200 or 401 arrived
	ok    bool      // the last answer was a 200
	privs []string  // what the last 200 said
	okAt  time.Time // when that 200 arrived; zero after a 401
	exp   time.Time // the cookie's expiry: never kept past it
}

func newLookup(url string) *lookup {
	return &lookup{
		url: url,
		client: &http.Client{
			Timeout: 1500 * time.Millisecond,
			Transport: &http.Transport{
				Proxy:                 nil, // loopback, never through a proxy
				DialContext:           (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext,
				ResponseHeaderTimeout: 1500 * time.Millisecond,
				MaxIdleConns:          4,
				IdleConnTimeout:       30 * time.Second,
			},
			// A redirect is not an answer, and following one would send the cookie on.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now:   time.Now,
		cache: map[[32]byte]*entry{},
	}
}

// privileges returns what the holder of cookie (already validated as a v2 cookie for
// user, expiring at exp) may do. Nothing when osmosis-auth says no, and nothing when
// it cannot be asked and has not said yes in the last five minutes.
func (l *lookup) privileges(cookie, user string, exp int64) []string {
	key := sha256.Sum256([]byte(cookie))
	now := l.now()
	expires := time.Unix(exp, 0)

	l.mu.Lock()
	e := l.cache[key]
	if e != nil && !now.Before(e.exp) {
		delete(l.cache, key)
		e = nil
	}
	if e != nil && now.Sub(e.at) < freshFor {
		privs := e.answer()
		l.mu.Unlock()
		return privs
	}
	l.mu.Unlock()

	privs, status, err := l.fetch(cookie, user)

	l.mu.Lock()
	defer l.mu.Unlock()
	e = l.cache[key]
	switch {
	case err == nil && status == http.StatusOK:
		l.store(key, &entry{at: now, ok: true, privs: privs, okAt: now, exp: expires})
		return privs
	case err == nil && status == http.StatusUnauthorized:
		// A no wipes any earlier yes: it must not come back while osmosis-auth is down.
		l.store(key, &entry{at: now, exp: expires})
		return nil
	}
	log.Printf("authz: privilege lookup failed: %v", err)
	if e != nil && !e.okAt.IsZero() && now.Sub(e.okAt) <= staleFor && now.Before(e.exp) {
		return e.privs
	}
	return nil
}

func (e *entry) answer() []string {
	if e.ok {
		return e.privs
	}
	return nil
}

// store keeps an answer, making room first when the cache is full.
func (l *lookup) store(key [32]byte, e *entry) {
	if _, ok := l.cache[key]; !ok && len(l.cache) >= maxEntries {
		now := l.now()
		for k, old := range l.cache {
			if !now.Before(old.exp) || (now.Sub(old.at) >= freshFor && (old.okAt.IsZero() || now.Sub(old.okAt) > staleFor)) {
				delete(l.cache, k)
			}
		}
		for len(l.cache) >= maxEntries {
			var oldest [32]byte
			first := true
			for k, old := range l.cache {
				if first || old.at.Before(l.cache[oldest].at) {
					oldest, first = k, false
				}
			}
			delete(l.cache, oldest)
		}
	}
	l.cache[key] = e
}

// fetch asks osmosis-auth once. err is set for anything that is not a clear 200 or 401
// (no answer, a timeout, a 5xx, a redirect, a malformed or mismatched reply).
func (l *lookup) fetch(cookie, user string) ([]string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.url, nil)
	if err != nil {
		return nil, 0, err
	}
	// Only the sign-in cookie goes along: nothing else from the visitor's request.
	req.Header.Set("Cookie", CookieName+"="+cookie)
	req.Header.Set("Accept", "application/json")
	resp, err := l.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, resp.StatusCode, nil
	case http.StatusOK:
	default:
		return nil, resp.StatusCode, fmt.Errorf("osmosis-auth answered %d", resp.StatusCode)
	}
	var me struct {
		User       *string  `json:"user"`
		Privileges []string `json:"privileges"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&me); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("unreadable answer: %w", err)
	}
	if me.User == nil || *me.User != user {
		return nil, resp.StatusCode, errors.New("answer is for someone else")
	}
	// Only the owner holds everything, and the owner is never looked up: a "*" here is
	// a mistake on the other side and is not honoured.
	privs := make([]string, 0, len(me.Privileges))
	for _, p := range me.Privileges {
		if p != "*" && ValidPrivilege(p) {
			privs = append(privs, p)
		}
	}
	return privs, resp.StatusCode, nil
}
