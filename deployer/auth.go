package deployer

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/osama-salman99/deployer/authz"
)

// Who may use which route is decided in package authz, where every route is registered.
// What stays here: sign-out, and the same-origin check the mutating handlers make.

// sameOriginOnly refuses a browser cross-context request to a state-mutating route
// and reports whether the request may proceed. The SSO cookie is SameSite=Lax, which
// blocks true third-party requests but NOT same-site ones — and home.example.test is
// intentionally public and same-site with the admin surfaces, so a script or an XSS on
// any *.example.test page could fire a request here with the Lax cookie attached. A
// "simple" POST whose target rides in the URL path (e.g. /api/redeploy/<svc>, body
// ignored) triggers no CORS preflight, so Lax alone does not protect it. The config
// page's own fetches are Sec-Fetch-Site: same-origin and non-browser callers send no
// such header — both still pass; only a browser same-site/cross-site request is refused.
// An older browser that leaves Sec-Fetch-Site out still names its page in Origin, so a
// foreign (or "null") Origin is refused too.
// (Applied to mutating routes only, never to GET: same-site top-level navigations —
// clicking through to deploy.example.test from the launcher — are legitimate.)
func sameOriginOnly(w http.ResponseWriter, r *http.Request) bool {
	sfs := r.Header.Get("Sec-Fetch-Site")
	if (sfs != "" && sfs != "same-origin") || (sfs == "" && foreignOrigin(r)) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return false
	}
	return true
}

// foreignOrigin reports whether the request names a page on another host as its origin.
func foreignOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return true
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return !strings.EqualFold(u.Hostname(), host)
}

// SameOriginOnly is sameOriginOnly for other packages' mutating routes.
func SameOriginOnly(w http.ResponseWriter, r *http.Request) bool { return sameOriginOnly(w, r) }

// HandleLogout clears the shared cookie (global logout) and returns to the central login.
func HandleLogout(w http.ResponseWriter, r *http.Request) {
	clearSSO(w, r)
	http.Redirect(w, r, "https://auth.example.test/", http.StatusSeeOther)
}

// The shared single-sign-on cookie, minted by osmosis-auth and checked in package authz.
const ssoDomain = ".example.test"

// clearSSO expires the shared cookie on the parent domain (global logout).
func clearSSO(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     authz.CookieName,
		Value:    "",
		Domain:   ssoDomain,
		Path:     "/",
		HttpOnly: true,
		Secure:   authz.IsTLS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}
