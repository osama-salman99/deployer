package authz

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/osama-salman99/deployer/site"
)

// The only place in Deploy that registers routes, builds a ServeMux or starts an HTTP
// server. Everything else goes through a Mux, so every route says who may use it.

// RouteInfo is one registered route and what it needs.
type RouteInfo struct {
	Pattern string
	Public  bool   // anyone, signed in or not
	Read    string // what GET and HEAD need
	Write   string // what every other method needs
}

// Mux is an http.ServeMux whose every route declares a privilege or is public.
type Mux struct {
	mux    *http.ServeMux
	routes []RouteInfo

	// NoAccessPage writes the 403 page a browser gets when the visitor is signed in
	// but holds none of Deploy's privileges. Nil writes a plain-text page.
	NoAccessPage func(w http.ResponseWriter, r *http.Request, signOutURL string)
}

// NewMux returns an empty Mux. Paths no route matches answer 404, as a ServeMux does.
func NewMux() *Mux { return &Mux{mux: http.NewServeMux()} }

// Public registers a route anyone may use, signed in or not.
func (m *Mux) Public(pattern string, h http.HandlerFunc) {
	m.add(RouteInfo{Pattern: pattern, Public: true}, h)
}

// Route registers a route that needs privilege for every method.
func (m *Mux) Route(pattern, privilege string, h http.HandlerFunc) {
	m.add(RouteInfo{Pattern: pattern, Read: privilege, Write: privilege}, h)
}

// RouteRW registers a route whose GET and HEAD need read and whose every other method needs write.
func (m *Mux) RouteRW(pattern, read, write string, h http.HandlerFunc) {
	m.add(RouteInfo{Pattern: pattern, Read: read, Write: write}, h)
}

// Routes lists every registered route, in registration order.
func (m *Mux) Routes() []RouteInfo { return append([]RouteInfo(nil), m.routes...) }

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) { m.mux.ServeHTTP(w, r) }

func (m *Mux) add(info RouteInfo, h http.HandlerFunc) {
	if !info.Public && (!ValidPrivilege(info.Read) || !ValidPrivilege(info.Write)) {
		// Still registered, so the path does not fall through to a wider route: every
		// request to it is refused, and the route-table test fails the release.
		log.Printf("authz: route %s declares no valid privilege; every request to it is refused", info.Pattern)
	}
	m.routes = append(m.routes, info)
	m.mux.HandleFunc(info.Pattern, func(w http.ResponseWriter, r *http.Request) { m.serve(info, h, w, r) })
}

func (m *Mux) serve(info RouteInfo, h http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	if info.Public {
		h(w, r)
		return
	}
	need := info.Write
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		need = info.Read
	}
	if !ValidPrivilege(need) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	p, ok := current().principal(r)
	if !ok {
		// Not signed in: exactly what Health did before privileges existed. Never stored, so
		// once signed in the phone asks again instead of replaying the way to the sign-in.
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, AuthURL(r), http.StatusSeeOther)
		return
	}
	if p.Has(need) {
		// A response that stays open (a live feed) ends once its sign-in is no longer good.
		r, done := current().watch(r, need)
		defer done()
		h(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !p.HasAny(need) {
		// Signed in but nothing here is theirs. Never back to the login: that would loop.
		m.noAccess(w, r)
		return
	}
	// Some of Deploy but not this.
	if wantsHTML(r) {
		http.Error(w, "Not allowed.", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "not allowed"})
}

func (m *Mux) noAccess(w http.ResponseWriter, r *http.Request) {
	if !wantsHTML(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "no access"})
		return
	}
	signOut := site.URL("auth", "/logout?next=") + url.QueryEscape(thisURL(r))
	if m.NoAccessPage != nil {
		m.NoAccessPage(w, r, signOut)
		return
	}
	http.Error(w, "No access. Ask the owner for access.", http.StatusForbidden)
}

func wantsHTML(r *http.Request) bool { return strings.Contains(r.Header.Get("Accept"), "text/html") }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// IsTLS reports whether the original client request was HTTPS. Caddy terminates TLS and
// forwards over plain HTTP, so trust its header.
func IsTLS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// thisURL is the page asked for, on Deploy's own configured address. Never the Host the
// request named: that is the visitor's to choose, and the sign-in would carry them to it.
// Without a configured domain (a bare local run) it falls back to the request's host.
func thisURL(r *http.Request) string {
	if site.Domain() != "" {
		return site.URL("deploy", r.URL.RequestURI())
	}
	scheme := "https"
	if !IsTLS(r) {
		scheme = "http"
	}
	return scheme + "://" + r.Host + r.URL.RequestURI()
}

// AuthURL is the central sign-in, carrying ?next back to the current page.
func AuthURL(r *http.Request) string {
	return site.URL("auth", "/?next=") + url.QueryEscape(thisURL(r))
}

// Serve serves m on ln, as http.Serve does.
func Serve(ln net.Listener, m *Mux) error {
	// No WriteTimeout: a slow download of a big page must not be cut off. Headers and idle
	// connections are bounded, so a stalled visitor cannot hold connections open for ever.
	return (&http.Server{Handler: m, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}).Serve(ln)
}

// NewServer is an http.Server for addr serving m; set its timeouts before starting it.
func NewServer(addr string, m *Mux) *http.Server {
	return &http.Server{Addr: addr, Handler: m}
}

// settings is where to ask who holds a cookie.
type settings struct {
	lookup  *lookup
	now     func() time.Time
	recheck time.Duration // how often an open response is asked about again (recheck.go)
}

var (
	mu  sync.RWMutex
	cfg = fromEnv()
)

// fromEnv reads AUTH_ME_URL, which few will ever set: osmosis-auth's loopback door by default.
func fromEnv() *settings {
	me := os.Getenv("AUTH_ME_URL")
	if me == "" {
		me = "http://127.0.0.1:8209/api/me"
	}
	return &settings{lookup: newLookup(me), now: time.Now, recheck: recheckEvery}
}

func current() *settings {
	mu.RLock()
	defer mu.RUnlock()
	return cfg
}

// SetForTest points the cookie check at a stand-in for osmosis-auth's /api/me, with an
// empty cache, and returns what puts the real one back.
func SetForTest(meURL string) (restore func()) {
	return SetForTestEvery(meURL, 0)
}

// SetForTestEvery is SetForTest with open responses asked about again every `every`
// instead of every 15 seconds, and answers reused no longer than that; 0 keeps both.
func SetForTestEvery(meURL string, every time.Duration) (restore func()) {
	s := &settings{lookup: newLookup(meURL), now: time.Now, recheck: recheckEvery}
	if every > 0 {
		s.recheck, s.lookup.fresh = every, every
	}
	mu.Lock()
	old := cfg
	cfg = s
	mu.Unlock()
	return func() {
		mu.Lock()
		cfg = old
		mu.Unlock()
	}
}

// principal is who sent r, if anyone, as osmosis-auth says. A cookie that does not
// parse or has expired is nobody, without asking.
func (s *settings) principal(r *http.Request) (Principal, bool) {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return Principal{}, false
	}
	user, exp, ok := parseCookie(c.Value, s.now().Unix())
	if !ok {
		return Principal{}, false
	}
	return s.lookup.principal(c.Value, user, exp)
}
