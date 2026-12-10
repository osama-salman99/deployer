package authz

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

// The shared contract's vectors: osmosis-auth, auth-core and session-controller check
// the same strings, so a cookie made by one is judged the same by all of them.
const (
	vKey     = "test-signing-key-0123456789"
	vOwner   = "owner"
	vExp     = int64(4102444800)
	vK2      = "3fa94106fbb9c67e7a02634c8c6cffc406a5341e2fb710f24facf8e2c8d4a53c"
	vOwnerV1 = "b3duZXI6NDEwMjQ0NDgwMDo0N2RlODcxNDA1MmFlN2VmMzgxMWQ1M2YwMWQ1ZmRmMWMyNGE1ZDc0MThjZjBmYmEzYWFjMTMyNjg5NjFjNzNh"
	vAliceV2 = "YWxpY2U6NDEwMjQ0NDgwMDoyOGY1NWQxMWYwODFlNmIzMGMzM2M1YzUwNDZlMjQ3NmRhNmE2MGQ3MGMyMTY5NjEwNzljYzgwOTU2MTc2NjU1"
	vAliceV1 = "YWxpY2U6NDEwMjQ0NDgwMDo1Zjk1MTU2YTY1YzEzNGZhNTUyMjdiZDk3NzUwMmIxZmM4MjljNTkyNDQ4YjhiNzJkMWM1MGZhMTQ3ODMyMjFm"
	vOwnerV2 = "b3duZXI6NDEwMjQ0NDgwMDowNzY0NzgwODRmMjdiM2IzZjE1MmM2YmVmZDM3ZTUwNWE0NWYzMmE5NDdhMGQ2NDFjYjY3Y2ZkMjFhYzhiZDI3"
)

func TestContractVectors(t *testing.T) {
	if got := hex.EncodeToString(userKey(vKey)); got != vK2 {
		t.Fatalf("k2 = %s, want %s", got, vK2)
	}
	if got := Mint(vKey, vOwner, "owner", vExp); got != vOwnerV1 {
		t.Errorf("owner cookie = %s, want %s", got, vOwnerV1)
	}
	if got := Mint(vKey, vOwner, "alice", vExp); got != vAliceV2 {
		t.Errorf("alice cookie = %s, want %s", got, vAliceV2)
	}

	user, owner, exp, ok := Validate(vKey, vOwner, vOwnerV1, 0)
	if !ok || user != "owner" || !owner || exp != vExp {
		t.Errorf("owner v1: got (%q, owner=%v, %d, %v), want the owner", user, owner, exp, ok)
	}
	user, owner, exp, ok = Validate(vKey, vOwner, vAliceV2, 0)
	if !ok || user != "alice" || owner || exp != vExp {
		t.Errorf("alice v2: got (%q, owner=%v, %d, %v), want alice, not the owner", user, owner, exp, ok)
	}
	if _, _, _, ok := Validate(vKey, vOwner, vAliceV1, 0); ok {
		t.Error("a v1 signature on a name that is not the owner's was accepted")
	}
	if _, _, _, ok := Validate(vKey, vOwner, vOwnerV2, 0); ok {
		t.Error("a v2 signature on the owner's name was accepted")
	}
}

// The cookie the services minted before privileges existed is still the owner's.
func TestOldOwnerCookieStillValid(t *testing.T) {
	const old = "b3duZXI6OTk5OTk5OTk5OTphMTdlOTZhZDBlZjg0YTcyYTUxZjQxZWY4ODI5MzY5M2EyMDhkOTI1ZWQzMTg0M2JiYzkzZTNkOGY1Y2NjNGM5"
	if got := Mint("testkey123", "owner", "owner", 9999999999); got != old {
		t.Fatalf("owner mint changed:\n got  %s\n want %s", got, old)
	}
	if _, owner, _, ok := Validate("testkey123", "owner", old, 0); !ok || !owner {
		t.Fatal("the pinned owner cookie no longer validates")
	}
}

func TestValidateRefusesTheRest(t *testing.T) {
	cases := map[string]struct {
		key, owner, cookie string
		now                int64
	}{
		"wrong key":           {"other-key", vOwner, vOwnerV1, 0},
		"expired":             {vKey, vOwner, vOwnerV1, vExp},
		"empty":               {vKey, vOwner, "", 0},
		"no key configured":   {"", vOwner, vOwnerV1, 0},
		"not base64":          {vKey, vOwner, "not-base64!!", 0},
		"unpadded base64":     {vKey, vOwner, vOwnerV1[:len(vOwnerV1)-1], 0},
		"different owner":     {vKey, "someone", vOwnerV1, 0},
		"empty user":          {vKey, vOwner, Mint(vKey, vOwner, "", vExp), 0},
		"non-numeric expiry":  {vKey, vOwner, mintRaw(vKey, "owner", "soon"), 0},
		"upper-case hex":      {vKey, vOwner, upperSig(vOwnerV1), 0},
		"one field only":      {vKey, vOwner, b64("owner"), 0},
		"two fields only":     {vKey, vOwner, b64("owner:4102444800"), 0},
		"alice as owner name": {vKey, "alice", vAliceV2, 0},
	}
	for name, c := range cases {
		if _, _, _, ok := Validate(c.key, c.owner, c.cookie, c.now); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A user name may itself hold a colon: the split is on the last two.
func TestUserNameWithColon(t *testing.T) {
	c := Mint(vKey, vOwner, "a:b", vExp)
	if user, owner, _, ok := Validate(vKey, vOwner, c, 0); !ok || user != "a:b" || owner {
		t.Fatalf("got (%q, %v, %v)", user, owner, ok)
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
		{guest, "notes:*", false},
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

// mintRaw signs "<user>:<exp>" for any exp text, as v1 would for the owner.
func mintRaw(key, user, exp string) string {
	payload := user + ":" + exp
	return b64(payload + ":" + hmacHex([]byte(key), payload))
}

// upperSig is the same cookie with its signature in upper-case hex.
func upperSig(cookie string) string {
	raw, _ := base64.URLEncoding.DecodeString(cookie)
	s := string(raw)
	i := strings.LastIndex(s, ":")
	return b64(s[:i+1] + strings.ToUpper(s[i+1:]))
}
