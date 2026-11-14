package deployer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Only Health's own page may change anything, also from a browser that sends no Sec-Fetch-Site:
// then a foreign Origin is refused. Tools that send neither header still pass.
func TestSameOriginOnlyJudgesOriginWhenSecFetchSiteIsMissing(t *testing.T) {
	cases := []struct {
		sfs, origin string
		want        bool
	}{
		{"cross-site", "", false},
		{"same-site", "", false},
		{"", "https://evil.example", false},
		{"", "null", false},
		{"", "https://deploy.example.test.evil.example", false},
		{"", "https://cart.example.test", false},
		{"same-origin", "https://deploy.example.test", true},
		{"", "https://deploy.example.test", true},
		{"", "", true},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "https://deploy.example.test/api/x", nil)
		if c.sfs != "" {
			r.Header.Set("Sec-Fetch-Site", c.sfs)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		w := httptest.NewRecorder()
		if got := sameOriginOnly(w, r); got != c.want {
			t.Errorf("Sec-Fetch-Site=%q Origin=%q: allowed=%v, want %v", c.sfs, c.origin, got, c.want)
		}
	}
}
