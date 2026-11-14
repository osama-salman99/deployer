package deployer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Signing out expires the shared cookie on the whole domain and goes back to the sign-in.
func TestLogoutClearsTheSharedCookie(t *testing.T) {
	r := httptest.NewRequest("GET", "https://deploy.example.test/logout", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	HandleLogout(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "https://auth.example.test/" {
		t.Fatalf("%d to %q", w.Code, w.Header().Get("Location"))
	}
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Name != "osmosis_sso" || c[0].Domain != "example.test" || c[0].MaxAge >= 0 || !c[0].Secure || !c[0].HttpOnly {
		t.Fatalf("cookie set: %+v", c)
	}
}
