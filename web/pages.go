package web

import (
	"bytes"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"strings"

	"github.com/osama-salman99/deployer/site"
)

// The page and its files.

// badge goes before </body> of every page: the shared version chip (red on a stale tab),
// the script that stops a list scrolling while it fits, and the shared sheets, all from
// the site's main domain.
func (st *Site) badge() []byte {
	const tmpl = `<div id="osmosis-ver">%s</div><script src="%s"></script><script src="%s" defer></script><script src="%s" defer></script>`
	return []byte(fmt.Sprintf(tmpl, st.Version, html.EscapeString(site.URL("", "/osmosis-badge.js")),
		html.EscapeString(site.URL("", "/osmosis-fit.js")), html.EscapeString(site.URL("", "/osmosis-sheet.js"))))
}

func (st *Site) withBadge(data []byte) []byte {
	// The stylesheet holds up the first frame, so it is asked for under this release's
	// address and kept for a year (releaseCache); a new release changes the address.
	if st.Version != "dev" {
		data = bytes.Replace(data, []byte(`href="/brand.css"`), []byte(`href="/brand.css?v=`+st.Version+`"`), 1)
		// The tab icon too: without a version it was fetched again on every opening.
		data = bytes.Replace(data, []byte(`href="/favicon.svg"`), []byte(`href="/favicon.svg?v=`+st.Version+`"`), 1)
		data = bytes.Replace(data, []byte(`href="/favicon.png"`), []byte(`href="/favicon.png?v=`+st.Version+`"`), 1)
	}
	i := bytes.LastIndex(data, []byte("</body>"))
	if i < 0 {
		return data
	}
	b := st.badge()
	out := make([]byte, 0, len(data)+len(b))
	out = append(out, data[:i]...)
	out = append(out, b...)
	return append(out, data[i:]...)
}

func (st *Site) servePage(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/", "/apps", "/activity", "/settings":
		st.serveHTML(w, r, "static/index.html", http.StatusOK)
	default:
		st.serveHTML(w, r, "static/404.html", http.StatusNotFound)
	}
}

func (st *Site) serveHTML(w http.ResponseWriter, r *http.Request, path string, status int) {
	data, err := fs.ReadFile(st.Static, path)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	st.setPolicy(w) // with a "not modified" too: the browser replaces what it knew with this answer's headers
	if status == http.StatusOK {
		// The page is built into the binary, so it changes only with a release, which
		// restarts this process: a reopen of the same release is a 304.
		WriteRevalidatedSince(w, r, "text/html; charset=utf-8", st.withBadge(data), st.started)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	w.Write(st.withBadge(data))
}

// serveNoAccess is the page for someone signed in who holds neither privilege.
func (st *Site) serveNoAccess(w http.ResponseWriter, r *http.Request, signOutURL string) {
	w.Header().Set("Cache-Control", "no-store")
	data, err := fs.ReadFile(st.Static, "static/noaccess.html")
	if err != nil {
		http.Error(w, "No access.", http.StatusForbidden)
		return
	}
	data = bytes.Replace(data, []byte("{{SIGN_OUT}}"), []byte(html.EscapeString(signOutURL)), 1)
	st.setPolicy(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	w.Write(st.withBadge(data))
}

func (st *Site) serveStatic(path, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(st.Static, path)
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", contentType)
		switch {
		case strings.HasSuffix(path, ".css"):
			w.Header().Set("Cache-Control", st.releaseCache(r))
		case strings.HasSuffix(path, ".json"):
			w.Header().Set("Cache-Control", "no-cache")
		default:
			// A picture asked for under this release's address is kept for a year. Any other address
			// is never stored: with no header Cloudflare kept the old logo for four hours after a release.
			if c := st.releaseCache(r); c == keepForAYear {
				w.Header().Set("Cache-Control", c)
			} else {
				w.Header().Set("Cache-Control", "no-store")
			}
		}
		w.Write(data)
	}
}

// keepForAYear is what a file asked for under the running release's address gets. Private,
// so only the phone keeps it: Cloudflare rewrites a shorter or shared header to four hours.
const keepForAYear = "private, max-age=31536000, immutable"

func (st *Site) releaseCache(r *http.Request) string {
	if st.Version != "dev" && r.URL.Query().Get("v") == st.Version {
		return keepForAYear
	}
	return "no-cache"
}
