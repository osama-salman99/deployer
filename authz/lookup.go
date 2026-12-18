package authz

import (
	"container/list"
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
	staleFor   = 5 * time.Minute  // a guest's 200 is reused this long while osmosis-auth cannot answer
	maxEntries = 1000
)

// errRefused is a clear no: a 401, or a 200 about someone other than the cookie's user.
var errRefused = errors.New("not signed in")

// lookup asks osmosis-auth who holds a cookie and what they may do, through the
// loopback listener that follows its live copy.
type lookup struct {
	url    string
	client *http.Client
	now    func() time.Time
	fresh  time.Duration // how long any answer is reused: freshFor, shorter in tests

	mu       sync.Mutex
	cache    map[[32]byte]*list.Element // keyed by the SHA-256 of the cookie, never the cookie itself
	order    *list.List                 // of *entry, most recently used first
	inflight map[[32]byte]*call         // one question per cookie at a time
}

type entry struct {
	key  [32]byte
	at   time.Time // when the last 200 or 401 arrived
	ok   bool      // the last answer was a 200
	who  Principal // what the last 200 said
	okAt time.Time // when that 200 arrived; zero after a no
	exp  time.Time // the cookie's expiry: never kept past it
}

// call is a question to osmosis-auth in flight; others asking about the same cookie wait for it.
type call struct {
	done chan struct{}
	who  Principal
	ok   bool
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
		now:      time.Now,
		fresh:    freshFor,
		cache:    map[[32]byte]*list.Element{},
		order:    list.New(),
		inflight: map[[32]byte]*call{},
	}
}

// principal says who holds cookie (naming user, expiring at exp, as read from the cookie)
// and what they may do. ok is false when osmosis-auth says nobody, and when it cannot be
// asked and gave no yes recently enough: for the owner, any yes until the cookie expires;
// for anyone else, a yes from the last five minutes.
func (l *lookup) principal(cookie, user string, exp int64) (Principal, bool) {
	key := sha256.Sum256([]byte(cookie))
	expires := time.Unix(exp, 0)

	l.mu.Lock()
	now := l.now()
	if e := l.get(key); e != nil {
		if !now.Before(e.exp) {
			l.remove(key)
		} else if now.Sub(e.at) < l.fresh {
			who, ok := e.who, e.ok
			l.mu.Unlock()
			return who, ok
		}
	}
	if c := l.inflight[key]; c != nil {
		l.mu.Unlock()
		<-c.done
		return c.who, c.ok
	}
	c := &call{done: make(chan struct{})}
	l.inflight[key] = c
	l.mu.Unlock()

	who, err := l.fetch(cookie, user)

	l.mu.Lock()
	switch {
	case err == nil:
		l.store(&entry{key: key, at: now, ok: true, who: who, okAt: now, exp: expires})
		c.who, c.ok = who, true
	case errors.Is(err, errRefused):
		// A no wipes any earlier yes: it must not come back while osmosis-auth is down.
		l.store(&entry{key: key, at: now, exp: expires})
	default:
		log.Printf("authz: osmosis-auth could not check a cookie: %v", err)
		later := l.now()
		if e := l.get(key); e != nil && e.ok && later.Before(e.exp) && (e.who.Owner || later.Sub(e.okAt) <= staleFor) {
			c.who, c.ok = e.who, true
		}
	}
	delete(l.inflight, key)
	l.mu.Unlock()
	close(c.done)
	return c.who, c.ok
}

// get returns the entry for key, marking it as just used.
func (l *lookup) get(key [32]byte) *entry {
	el, ok := l.cache[key]
	if !ok {
		return nil
	}
	l.order.MoveToFront(el)
	return el.Value.(*entry)
}

func (l *lookup) remove(key [32]byte) {
	if el, ok := l.cache[key]; ok {
		l.order.Remove(el)
		delete(l.cache, key)
	}
}

// store keeps an answer, dropping the least recently used ones past maxEntries.
func (l *lookup) store(e *entry) {
	if el, ok := l.cache[e.key]; ok {
		el.Value = e
		l.order.MoveToFront(el)
		return
	}
	l.cache[e.key] = l.order.PushFront(e)
	for l.order.Len() > maxEntries {
		l.remove(l.order.Back().Value.(*entry).key)
	}
}

// fetch asks osmosis-auth once. It returns errRefused for a clear no, and another error
// for anything that is not a clear answer (no answer, a timeout, a 5xx, a redirect, a
// malformed reply).
func (l *lookup) fetch(cookie, user string) (Principal, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.url, nil)
	if err != nil {
		return Principal{}, err
	}
	// Only the sign-in cookie goes along: nothing else from the visitor's request.
	req.Header.Set("Cookie", CookieName+"="+cookie)
	req.Header.Set("Accept", "application/json")
	resp, err := l.client.Do(req)
	if err != nil {
		return Principal{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return Principal{}, errRefused
	case http.StatusOK:
	default:
		return Principal{}, fmt.Errorf("osmosis-auth answered %d", resp.StatusCode)
	}
	var me struct {
		User       *string  `json:"user"`
		Owner      *bool    `json:"owner"`
		Privileges []string `json:"privileges"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&me); err != nil {
		return Principal{}, fmt.Errorf("unreadable answer: %w", err)
	}
	if me.User == nil || me.Owner == nil {
		return Principal{}, errors.New("answer without a user")
	}
	if *me.User != user {
		return Principal{}, fmt.Errorf("answer is for someone else: %w", errRefused)
	}
	if *me.Owner {
		return Principal{User: user, Owner: true}, nil
	}
	// Only the owner holds everything: a "*" for anyone else is a mistake on the other
	// side and is not honoured.
	privs := make([]string, 0, len(me.Privileges))
	for _, p := range me.Privileges {
		if p != "*" && ValidPrivilege(p) {
			privs = append(privs, p)
		}
	}
	return Principal{User: user, Privileges: privs}, nil
}
