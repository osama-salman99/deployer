package site

import "testing"

func TestURL(t *testing.T) {
	t.Setenv("BASE_DOMAIN", "example.test")
	if got := URL("auth", "/"); got != "https://auth.example.test/" {
		t.Errorf("URL(auth) = %s", got)
	}
	if got := URL("", "/osmosis-fit.js"); got != "https://example.test/osmosis-fit.js" {
		t.Errorf("URL(root) = %s", got)
	}
}
