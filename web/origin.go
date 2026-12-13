package web

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/osama-salman99/deployer/site"
)

// Who may use which route is decided in package authz, where every route is registered.
// What stays here: sign-out, and the same-origin check the mutating handlers make.

// sameOriginOnly refuses a browser cross-context request to a state-mutating route
// and reports whether the request may proceed. The SSO cookie is SameSite=Lax, which
// blocks true third-party requests but NOT same-site ones — and a public page on the same
// domain is same-site with the admin surfaces, so a script or an XSS on any page under
// the domain could fire a request here with the Lax cookie attached. A
// "simple" POST whose target rides in the URL path (e.g. /api/app/<name>/install, body
// ignored) triggers no CORS preflight, so Lax alone does not protect it. The config
// page's own fetches are Sec-Fetch-Site: same-origin and non-browser callers send no
// such header — both still pass; only a browser same-site/cross-site request is refused.
// An older browser that leaves Sec-Fetch-Site out still names its page in Origin, so a
// foreign (or "null") Origin is refused too.
// (Applied to mutating routes only, never to GET: same-site top-level navigations —
// clicking through to Deploy from the launcher — are legitimate.)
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

// handleLogout sends the browser to the sign-in service's own /logout, cookie and all. Clearing the
// cookie here would sign out only this browser: the sign-in service must see the cookie to cancel
// it, so a copy of it kept anywhere else stops working too.
func handleLogout(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, site.URL("auth", "/logout"), http.StatusSeeOther)
}
