// Package authz decides who may use which of Deploy's routes.
//
// Every route is registered through a Mux (mux.go), which makes each one declare a
// privilege or say it is public; a test (guard_test.go) fails the build if anything
// in the module registers a route, builds a ServeMux or starts a server any other way.
//
// Who is asking comes from the shared osmosis_sso cookie (this file). The owner's
// cookie is checked here and gives every privilege, with no network call, so the
// owner can never be locked out. Anyone else's privileges come from osmosis-auth
// (lookup.go), cached briefly.
package authz

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"strings"
)

// CookieName is the shared single-sign-on cookie on every site under the domain, minted by osmosis-auth.
//
//	value = base64url( "<user>:<exp>:<sig>" )   (padded; split on the last two colons)
//	v1, owner only:  sig = hex HMAC-SHA256(key = SSO_SIGNING_KEY, msg = "<user>:<exp>")
//	v2, everyone else: k2 = HMAC-SHA256(key = SSO_SIGNING_KEY, msg = "osmosis-sso-users-v2")
//	                   sig = hex HMAC-SHA256(key = k2, msg = "<user>:<exp>")
//
// Which form is checked depends on the name alone: a v1 signature on anyone but the
// owner, or a v2 signature on the owner, is invalid. Services that only know v1 so
// reject every v2 cookie, so a service that was never upgraded stays owner-only.
const CookieName = "osmosis_sso"

// userKeyLabel derives the v2 key from the signing key.
const userKeyLabel = "osmosis-sso-users-v2"

func hmacHex(key []byte, msg string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// userKey is k2, the key every non-owner cookie is signed with.
func userKey(signingKey string) []byte {
	m := hmac.New(sha256.New, []byte(signingKey))
	m.Write([]byte(userKeyLabel))
	return m.Sum(nil)
}

// signature is the signature a cookie for user must carry: v1 for the owner, v2 for anyone else.
func signature(signingKey, owner, user, payload string) string {
	if user == owner {
		return hmacHex([]byte(signingKey), payload)
	}
	return hmacHex(userKey(signingKey), payload)
}

// Mint makes a cookie value for user that expires at exp (epoch seconds): v1 when
// user is the owner, v2 otherwise. Deploy never signs anyone in; this is for tests
// and for tools that need a cookie the way osmosis-auth makes them.
func Mint(signingKey, owner, user string, exp int64) string {
	payload := user + ":" + strconv.FormatInt(exp, 10)
	raw := payload + ":" + signature(signingKey, owner, user, payload)
	return base64.URLEncoding.EncodeToString([]byte(raw))
}

// Validate checks a cookie value at time now (epoch seconds). It returns who it is
// for, whether that is the owner, and when it expires; ok is false for anything
// malformed, wrongly signed (including a v1 signature on a non-owner and a v2
// signature on the owner), or expired.
func Validate(signingKey, owner, cookie string, now int64) (user string, isOwner bool, exp int64, ok bool) {
	if signingKey == "" || owner == "" || cookie == "" {
		return "", false, 0, false
	}
	rawb, err := base64.URLEncoding.DecodeString(cookie)
	if err != nil {
		return "", false, 0, false
	}
	raw := string(rawb)
	i2 := strings.LastIndex(raw, ":")
	if i2 < 0 {
		return "", false, 0, false
	}
	i1 := strings.LastIndex(raw[:i2], ":")
	if i1 < 0 {
		return "", false, 0, false
	}
	user, payload, sig := raw[:i1], raw[:i2], raw[i2+1:]
	if user == "" {
		return "", false, 0, false
	}
	if subtle.ConstantTimeCompare([]byte(sig), []byte(signature(signingKey, owner, user, payload))) != 1 {
		return "", false, 0, false
	}
	exp, err = strconv.ParseInt(raw[i1+1:i2], 10, 64)
	if err != nil || exp <= now {
		return "", false, 0, false
	}
	return user, user == owner, exp, true
}
