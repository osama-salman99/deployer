// Package authz decides who may use which of Deploy's routes.
//
// Every route is registered through a Mux (mux.go), which makes each one declare a
// privilege or say it is public; a test (guard_test.go) fails the build if anything
// in the module registers a route, builds a ServeMux or starts a server any other way.
//
// Who is asking comes from the shared osmosis_sso cookie. Deploy holds no key to check
// it: it asks osmosis-auth, the only service that does (lookup.go), and keeps the answer
// briefly. So a new signing key restarts osmosis-auth alone.
package authz

import (
	"encoding/base64"
	"strconv"
	"strings"
)

// CookieName is the shared single-sign-on cookie on every site under the domain, minted by osmosis-auth.
//
//	value = base64url( "<user>:<exp>:<sig>" )   (padded; split on the last two colons)
//
// Only osmosis-auth can tell whether sig is right. Deploy reads the name and the
// expiry (epoch seconds) alone, to refuse a cookie that cannot be valid without asking,
// and to keep no answer past the cookie's own end.
const CookieName = "osmosis_sso"

// parseCookie reads who a cookie names and when it expires, without checking its
// signature. ok is false for anything malformed or expired at now (epoch seconds).
func parseCookie(cookie string, now int64) (user string, exp int64, ok bool) {
	if cookie == "" {
		return "", 0, false
	}
	rawb, err := base64.URLEncoding.DecodeString(cookie)
	if err != nil {
		return "", 0, false
	}
	raw := string(rawb)
	i2 := strings.LastIndex(raw, ":")
	if i2 < 0 {
		return "", 0, false
	}
	i1 := strings.LastIndex(raw[:i2], ":")
	if i1 < 0 {
		return "", 0, false
	}
	user, sig := raw[:i1], raw[i2+1:]
	if user == "" || sig == "" {
		return "", 0, false
	}
	exp, err = strconv.ParseInt(raw[i1+1:i2], 10, 64)
	if err != nil || exp <= now {
		return "", 0, false
	}
	return user, exp, true
}

// TestCookie makes a cookie value shaped like osmosis-auth's for user, expiring at exp
// (epoch seconds), with a signature Deploy never checks. It is for tests, where a fake
// osmosis-auth decides who the cookie signs in.
func TestCookie(user string, exp int64) string {
	raw := user + ":" + strconv.FormatInt(exp, 10) + ":not-checked-here"
	return base64.URLEncoding.EncodeToString([]byte(raw))
}
