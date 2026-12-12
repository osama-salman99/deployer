package authz

import (
	"encoding/base64"
	"testing"
)

// Cookies as osmosis-auth makes them (the shared contract's vectors): Deploy reads the
// name and the expiry, and leaves the signature to osmosis-auth.
const (
	vExp     = int64(4102444800)
	vOwnerV1 = "b3duZXI6NDEwMjQ0NDgwMDo0N2RlODcxNDA1MmFlN2VmMzgxMWQ1M2YwMWQ1ZmRmMWMyNGE1ZDc0MThjZjBmYmEzYWFjMTMyNjg5NjFjNzNh"
	vAliceV2 = "YWxpY2U6NDEwMjQ0NDgwMDoyOGY1NWQxMWYwODFlNmIzMGMzM2M1YzUwNDZlMjQ3NmRhNmE2MGQ3MGMyMTY5NjEwNzljYzgwOTU2MTc2NjU1"
)

func TestParseCookieReadsNameAndExpiry(t *testing.T) {
	for cookie, want := range map[string]string{vOwnerV1: "owner", vAliceV2: "alice", TestCookie("a:b", vExp): "a:b"} {
		user, exp, ok := parseCookie(cookie, 0)
		if !ok || user != want || exp != vExp {
			t.Errorf("parse: got (%q, %d, %v), want (%q, %d, true)", user, exp, ok, want, vExp)
		}
	}
}

// Anything that cannot be a live cookie is refused before osmosis-auth is asked.
func TestParseCookieRefusesTheRest(t *testing.T) {
	cases := map[string]struct {
		cookie string
		now    int64
	}{
		"expired":            {vOwnerV1, vExp},
		"empty":              {"", 0},
		"not base64":         {"not-base64!!", 0},
		"unpadded base64":    {vOwnerV1[:len(vOwnerV1)-1], 0},
		"empty user":         {b64(":4102444800:sig"), 0},
		"empty signature":    {b64("owner:4102444800:"), 0},
		"non-numeric expiry": {b64("owner:soon:sig"), 0},
		"one field only":     {b64("owner"), 0},
		"two fields only":    {b64("owner:4102444800"), 0},
	}
	for name, c := range cases {
		if _, _, ok := parseCookie(c.cookie, c.now); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPrivilegeMatching(t *testing.T) {
	guest := Principal{User: "g", Privileges: []string{"home-control:lights", "deploy:view"}}
	cases := []struct {
		p    Principal
		need string
		want bool
	}{
		{guest, "deploy:view", true},
		{guest, "deploy:edit", false},
		{guest, "deploy:*", true},
		{guest, "cart:*", false},
		{guest, "home:*", false}, // a prefix of another app's prefix is not that app
		{Principal{Privileges: []string{"*"}}, "deploy:edit", true},
		{Principal{Owner: true}, "anything:new", true},
		{Principal{}, "deploy:view", false},
	}
	for _, c := range cases {
		if got := c.p.Has(c.need); got != c.want {
			t.Errorf("%v has %s = %v, want %v", c.p.Privileges, c.need, got, c.want)
		}
	}
	for p, want := range map[string]bool{"deploy:view": true, "deploy:*": true, "home-control:lights": true,
		"": false, "deploy": false, "deploy:": false, "Health:view": false, ":view": false, "*": false, "deploy:view:x": false} {
		if ValidPrivilege(p) != want {
			t.Errorf("ValidPrivilege(%q) = %v, want %v", p, !want, want)
		}
	}
}

func b64(s string) string { return base64.URLEncoding.EncodeToString([]byte(s)) }
