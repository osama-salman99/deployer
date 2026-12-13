package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Signing out goes through the sign-in service's own sign-out, with the cookie still in place, so the
// sign-in service can end that sign-in on the server and not only in this browser.
func TestLogoutHandsTheCookieToTheSignInService(t *testing.T) {
	r := httptest.NewRequest("GET", "https://deploy.example.test/logout", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.AddCookie(&http.Cookie{Name: "osmosis_sso", Value: "abc"})
	w := httptest.NewRecorder()
	handleLogout(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "https://auth.example.test/logout" {
		t.Fatalf("%d to %q", w.Code, w.Header().Get("Location"))
	}
	if c := w.Result().Cookies(); len(c) != 0 {
		t.Fatalf("the cookie was cleared here, so the sign-in service never sees it: %+v", c)
	}
}
