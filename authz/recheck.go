package authz

import (
	"context"
	"net/http"
	"time"
)

// recheckEvery is how often a response that is still open is asked about again. A
// request is checked once, when it arrives; a live feed stays open for hours, so without
// this a cookie signed out meanwhile would keep its feed. It matches how long an answer
// is reused (freshFor), so an open feed ends about as soon as a new request is refused.
const recheckEvery = freshFor

// watch returns r with a context that ends once the sender's sign-in is no longer good
// for need: signed out, expired, or the privilege taken away. It asks the same lookup
// every request goes through, the owner included, so the owner's last yes is still
// reused while osmosis-auth cannot answer. Every walled route gets this from the Mux;
// a handler that stays open only has to stop when its request's context ends.
//
// Nothing runs for a request that finishes before the first recheck is due. done must
// be called when the handler returns.
func (s *settings) watch(r *http.Request, need string) (watched *http.Request, done func()) {
	c, err := r.Cookie(CookieName)
	if err != nil || s.recheck <= 0 {
		return r, func() {}
	}
	cookie := c.Value
	ctx, cancel := context.WithCancel(r.Context())
	timer := time.AfterFunc(s.recheck, func() {
		tick := time.NewTicker(s.recheck)
		defer tick.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			if !s.allowed(cookie, need) {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	return r.WithContext(ctx), func() {
		timer.Stop()
		cancel()
	}
}

// allowed says whether cookie still signs in someone who holds need.
func (s *settings) allowed(cookie, need string) bool {
	user, exp, ok := parseCookie(cookie, s.now().Unix())
	if !ok {
		return false
	}
	p, ok := s.lookup.principal(cookie, user, exp)
	return ok && p.Has(need)
}
