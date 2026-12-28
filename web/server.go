// Package web is Deploy's site: the page, its API, GitHub's webhook, and the local port
// Health and the VPS's scripts read.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/osama-salman99/deployer/authz"
	"github.com/osama-salman99/deployer/engine"
)

// Site holds what the handlers need: the page files and this build's version.
type Site struct {
	Static  fs.FS // holds static/
	Version string
	started time.Time
	policy  string // what a page may load and run (policy.go)
}

// New is the site for these files and version.
func New(static fs.FS, version string) *Site {
	return &Site{Static: static, Version: version, started: time.Now(), policy: readPolicy(static)}
}

// Mux is every route of the site and who may use it. Each one needs a privilege or is
// public; authz's guard and routes_test fail the build otherwise. Both privileges are the
// owner's alone.
//   - view: the pages and every read; any other method on them needs edit.
//   - edit: every change, and the settings (they say whether secrets are set).
//   - public: /version, the icons and manifest, the signed GitHub webhook, /logout.
func (st *Site) Mux() *authz.Mux {
	mux := authz.NewMux()
	mux.NoAccessPage = st.serveNoAccess
	view := func(pattern string, h http.HandlerFunc) { mux.RouteRW(pattern, authz.View, authz.Edit, h) }
	edit := func(pattern string, h http.HandlerFunc) { mux.Route(pattern, authz.Edit, h) }

	// One page with three tabs; each has its own address so a link opens the right one.
	view("/", st.servePage)
	view("/apps", st.servePage)
	view("/activity", st.servePage)
	view("/settings", st.servePage)

	mux.Public("/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, "{\"version\":%q}", st.Version)
	})
	for name, ct := range map[string]string{
		"favicon.svg": "image/svg+xml", "favicon.png": "image/png", "apple-touch-icon.png": "image/png",
		"startup-dark.png": "image/png", "brand.css": "text/css; charset=utf-8",
		"manifest.json": "application/manifest+json", "icon-192.png": "image/png",
		"icon-512.png": "image/png", "icon-maskable-512.png": "image/png",
	} {
		mux.Public("/"+name, st.serveStatic("static/"+name, ct))
	}
	mux.Public("/hooks/github", handleWebhook)
	mux.Public("/logout", handleLogout)

	view("/api/overview", handleOverview)
	view("/api/live", handleLive)
	view("/api/pushes", handlePushes)
	view("/api/week", handleWeek)
	view("/api/app/{name}", handleApp)
	view("/api/rollback-check/{name}", handleRollbackCheck)
	view("/api/app/{name}/commit/{sha}", handleCommit)
	edit("/api/app/{name}/{action}", handleAppAction)
	edit("/api/apps", handleAddApp)
	edit("/api/queue/{id}/cancel", handleCancel)
	edit("/api/settings", handleSettings)
	return mux
}

// LocalMux is the loopback port's routes. Public on purpose: only the VPS can reach the
// port, and each route also refuses anything that came through a proxy or a browser.
func (st *Site) LocalMux() *authz.Mux {
	mux := authz.NewMux()
	mux.Public("/ready", localOnly(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, "{\"version\":%q,\"in_charge\":%q}", st.Version, engine.InCharge())
	}))
	mux.Public("/state", localOnly(st.handleState))
	return mux
}

// handleState is what Health shows of deploys: who is in charge, what is deploying, every
// push in flight or just finished, and with ?status=1 each app's release state. No secrets.
func (st *Site) handleState(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"version":   st.Version,
		"in_charge": engine.InCharge(),
		"deploying": engine.DeployingAll(),
		"pipelines": engine.Pipelines(),
	}
	if r.URL.Query().Get("status") == "1" {
		out["status"] = engine.StatusRows()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func localOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Via", "Origin", "Sec-Fetch-Site"} {
			if _, ok := r.Header[name]; ok {
				http.Error(w, "local callers only", http.StatusForbidden)
				return
			}
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			http.Error(w, "local callers only", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

// ---------- answering ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// writeFresh sends a read with an ETag, so an unchanged answer is an empty 304.
func writeFresh(w http.ResponseWriter, r *http.Request, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "Could not write the answer", http.StatusInternalServerError)
		return
	}
	WriteRevalidated(w, r, "application/json", append(b, '\n'))
}

// fail answers an error as a sentence the page shows as it is.
func fail(w http.ResponseWriter, err error) {
	msg := err.Error()
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, engine.ErrBadInput):
		status, msg = http.StatusConflict, strings.TrimPrefix(msg, engine.ErrBadInput.Error()+": ")
	case errors.Is(err, engine.ErrUnknown):
		status, msg = http.StatusNotFound, "Not found"
	case errors.Is(err, engine.ErrWatching):
		status = http.StatusConflict
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, msg, status)
}

// mutating is the guard every change passes: POST or PUT only, from this site only, and
// only while Deploy is in charge.
func mutating(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	ok := false
	for _, m := range methods {
		ok = ok || r.Method == m
	}
	if !ok {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	if !sameOriginOnly(w, r) {
		return false
	}
	if !engine.Active() {
		fail(w, engine.ErrWatching)
		return false
	}
	return true
}

func onlyGet(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}
