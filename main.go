// Deploy ships every example.test app: GitHub releases in, installed and checked on the
// VPS, rolled back if they do not come up. It used to live inside Health; see
// deployer/mode.go for how the two share the work while it moves over.
package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/osama-salman99/deployer/authz"
	"github.com/osama-salman99/deployer/deployer"
	"github.com/osama-salman99/deployer/ntfy"
)

//go:embed static
var staticFS embed.FS

// Build version, set at link time via -ldflags "-X main.version=v<run>". Served
// uncached at /version and baked into every page's bottom-left badge.
var version = "dev"

const (
	siteAddr  = "127.0.0.1:8202" // Caddy proxies deploy.example.test here
	localAddr = "127.0.0.1:8203" // the VPS only: Health and the scripts read Deploy here
)

// inboxURL is Health's local inbox for alerts; a var so tests can stand in for it.
var inboxURL = "http://127.0.0.1:8201/notify"

func main() {
	deployer.Load()
	deployer.CheckSelfRollback()
	deployer.OnSave = func(c deployer.Config) { deployer.SetBuildWatchdog(c.WatchdogEnabled) }
	go deployer.SetBuildWatchdog(deployer.Get().WatchdogEnabled)
	log.Printf("deploy %s starting; %s is in charge of deploys", version, deployer.InCharge())

	// Open the port before anything polls, so a deploy of this app finds it answering
	// as soon as it is up.
	ln, err := net.Listen("tcp", siteAddr)
	if err != nil {
		log.Fatal(err)
	}

	go deployer.WatchConfig(15 * time.Second)
	go deployer.Poll()
	go deployer.PollBuilds()

	// Alerts reach the phone as Health's notifications; a tap opens Deploy.
	ntfy.Push = sendToHealth
	go startLocal()

	log.Printf("deploy listening on %s", siteAddr)
	log.Fatal(authz.Serve(ln, newMux()))
}

// newMux is every route of the site and who may use it. Each one either needs a
// privilege or is public (authz's guard test fails the build otherwise):
//   - view: the pages and the reads; any other method on them needs edit.
//   - edit: every change, and reading the config, which holds the GitHub token and
//     the webhook secret.
//   - public: /version, the icons and manifest, the signed GitHub webhook, /logout.
//
// Both privileges are the owner's alone.
func newMux() *authz.Mux {
	mux := authz.NewMux()
	mux.NoAccessPage = serveNoAccess
	view := func(pattern string, h http.HandlerFunc) { mux.RouteRW(pattern, authz.View, authz.Edit, h) }
	edit := func(pattern string, h http.HandlerFunc) { mux.Route(pattern, authz.Edit, h) }

	// The app is one page with three tabs; each tab has its own address so a link
	// (an alert, Health's Retry) opens the right one.
	view("/", servePage)
	view("/apps", servePage)
	view("/settings", servePage)

	mux.Public("/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, "{\"version\":%q}", version)
	})
	for name, ct := range map[string]string{
		"favicon.svg": "image/svg+xml", "favicon.png": "image/png", "apple-touch-icon.png": "image/png",
		"startup-dark.png": "image/png", "brand.css": "text/css; charset=utf-8",
		"manifest.json": "application/manifest+json", "icon-192.png": "image/png",
		"icon-512.png": "image/png", "icon-maskable-512.png": "image/png",
	} {
		mux.Public("/"+name, serveStatic("static/"+name, ct))
	}

	mux.Public("/hooks/github", deployer.HandleWebhook)
	mux.Public("/logout", deployer.HandleLogout)

	view("/api/status", deployer.HandleStatus)
	view("/api/pipelines", deployer.HandlePipelines)
	view("/api/deploy-metrics", deployer.HandleDeployMetrics)
	view("/api/week", deployer.HandleWeek)
	view("/api/mode", handleMode)
	edit("/api/config", deployer.HandleConfig)
	edit("/api/redeploy/", deployer.HandleRedeploy)
	view("/api/rollback-plan/", deployer.HandleRollbackPlan)
	edit("/api/rollback/", deployer.HandleRollback)
	edit("/api/decommission/", deployer.HandleDecommission)
	return mux
}

// handleMode says who deploys right now, for the banner while Deploy only watches.
func handleMode(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	// When GitHub's hourly limit paused Deploy's GitHub calls, the page shows until when.
	var ghPausedUntil int64
	if t := deployer.GitHubPausedUntil(); !t.IsZero() {
		ghPausedUntil = t.Unix()
	}
	json.NewEncoder(w).Encode(map[string]any{"in_charge": deployer.InCharge(), "active": deployer.Active(),
		"github_paused_until": ghPausedUntil})
}

// ---------- the VPS-only listener ----------

// startLocal serves what Health and the host's scripts read from Deploy, on a loopback
// port Caddy does not proxy.
func startLocal() {
	srv := authz.NewServer(localAddr, newLocalMux())
	srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout = 5*time.Second, 10*time.Second, 30*time.Second
	log.Printf("local listener on %s", localAddr)
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("local listener stopped: %v", err)
	}
}

// newLocalMux is public on purpose: only the VPS itself can reach the port, and each
// route refuses anything that came through a proxy or a browser in case that changes.
func newLocalMux() *authz.Mux {
	mux := authz.NewMux()
	mux.Public("/ready", localOnly(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, "{\"version\":%q,\"in_charge\":%q}", version, deployer.InCharge())
	}))
	mux.Public("/state", localOnly(handleState))
	return mux
}

// handleState is what Health shows of deploys: who is in charge, what is deploying
// now, and every push in flight or failed. With ?status=1 it adds each app's release
// state (what runs, the newest release, a failed one), which costs a probe of every
// app, so Health asks for it once a minute rather than every second. No secrets.
func handleState(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	out := map[string]any{
		"version":   version,
		"in_charge": deployer.InCharge(),
		"deploying": deployer.DeployingAll(),
		"pipelines": deployer.Pipelines(),
	}
	if r.URL.Query().Get("status") == "1" {
		out["status"] = deployer.StatusRows()
	}
	json.NewEncoder(w).Encode(out)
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

// ---------- alerts ----------

var inboxClient = &http.Client{Timeout: 5 * time.Second}

// sendToHealth hands an alert to Health's local inbox, which shows it on the phone.
// False means no phone took it (or Health is down), and ntfy carries it instead.
func sendToHealth(title, message, link string) bool {
	body, _ := json.Marshal(map[string]string{"title": title, "message": message, "url": link})
	resp, err := inboxClient.Post(inboxURL, "application/json", bytes.NewReader(body))
	if err != nil {
		log.Printf("alert: Health's inbox: %v (falling back to ntfy)", err)
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// ---------- pages ----------

// versionBadge goes before </body> of every page: the fleet's version chip, which goes
// red on a stale tab, and the script that stops a list scrolling while it fits.
func versionBadge() []byte {
	const tmpl = `<div id="osmosis-ver">%s</div><script src="https://example.test/osmosis-badge.js"></script><script src="https://example.test/osmosis-fit.js" defer></script><script src="https://example.test/osmosis-sheet.js" defer></script>`
	return []byte(fmt.Sprintf(tmpl, version))
}

func withBadge(data []byte) []byte {
	// The stylesheet blocks the first frame, so the page asks for it under this release's address and the phone
	// keeps it for a year (releaseCache); a new release changes the address. The page itself is revalidated.
	if version != "dev" {
		data = bytes.Replace(data, []byte(`href="/brand.css"`), []byte(`href="/brand.css?v=`+version+`"`), 1)
	}
	i := bytes.LastIndex(data, []byte("</body>"))
	if i < 0 {
		return data
	}
	out := make([]byte, 0, len(data)+220)
	out = append(out, data[:i]...)
	out = append(out, versionBadge()...)
	return append(out, data[i:]...)
}

func servePage(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/", "/apps", "/settings":
	default:
		serveHTML(w, r, "static/404.html", http.StatusNotFound)
		return
	}
	serveHTML(w, r, "static/index.html", http.StatusOK)
}

// pageDate is the page's Last-Modified: the page is built into the binary, so it
// changes only with a new release, which restarts this process.
var pageDate = time.Now()

func serveHTML(w http.ResponseWriter, r *http.Request, path string, status int) {
	data, err := staticFS.ReadFile(path)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if status == http.StatusOK {
		// Unchanged since the last visit (same release): a 304 instead of the page.
		deployer.WriteRevalidatedSince(w, r, "text/html; charset=utf-8", withBadge(data), pageDate)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	w.Write(withBadge(data))
}

// serveNoAccess is the page for someone signed in who holds neither of Deploy's
// privileges: what this is, and a way to sign in as someone else.
func serveNoAccess(w http.ResponseWriter, r *http.Request, signOutURL string) {
	w.Header().Set("Cache-Control", "no-store")
	data, err := staticFS.ReadFile("static/noaccess.html")
	if err != nil {
		http.Error(w, "No access.", http.StatusForbidden)
		return
	}
	data = bytes.Replace(data, []byte("{{SIGN_OUT}}"), []byte(html.EscapeString(signOutURL)), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	w.Write(withBadge(data))
}

func serveStatic(path, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := staticFS.ReadFile(path)
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", contentType)
		if strings.HasSuffix(path, ".css") {
			w.Header().Set("Cache-Control", releaseCache(r))
		} else if strings.HasSuffix(path, ".json") {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Write(data)
	}
}

// keepForAYear is what a file asked for under the running release's address gets (as Health does): the phone
// keeps it and opens the app without asking again. Private, so only the phone keeps it: Cloudflare rewrites a
// shorter or shared header to four hours.
const keepForAYear = "private, max-age=31536000, immutable"

// releaseCache keeps only the running release's address (/brand.css?v=<release>); any other is revalidated.
func releaseCache(r *http.Request) string {
	if version != "dev" && r.URL.Query().Get("v") == version {
		return keepForAYear
	}
	return "no-cache"
}
