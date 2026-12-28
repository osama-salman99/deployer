package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/osama-salman99/deployer/site"
)

// readPolicy is what a page here may load and run, told to the browser with every page (Content-Security-Policy).
// Only the scripts written in Deploy's own pages, each named by its fingerprint, Deploy's own files and the shared
// scripts on the bare domain run. Text that somehow got into a page (an app's name, a line of a build) is shown,
// never run. Pictures may come from every site here: an app's logo is Health's copy, or else the app's own. And the
// shared opening script tells one of the site's apps how long each opening took.
func readPolicy(static fs.FS) string {
	prints := map[string]bool{}
	names, _ := fs.Glob(static, "static/*.html")
	for _, name := range names {
		page, err := fs.ReadFile(static, name)
		if err != nil {
			continue
		}
		for _, script := range inlineScripts(page) {
			prints[fingerprint(script)] = true
		}
	}
	all := make([]string, 0, len(prints))
	for p := range prints {
		all = append(all, p)
	}
	sort.Strings(all)
	root, every := site.URL("", ""), "https://*."+site.Domain()
	return "default-src 'none'; script-src " + strings.Join(append([]string{"'self'", root}, all...), " ") +
		"; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data: " + root + " " + every +
		"; connect-src 'self' " + root + " " + every + "; manifest-src 'self'; worker-src 'self'; form-action 'self' " + root + " " + every +
		"; base-uri 'none'; frame-ancestors 'self' " + root
}

func (st *Site) setPolicy(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", st.policy)
}

// A comment (which may speak of scripts), or a script with what stands in it.
var scriptTag = regexp.MustCompile(`(?is)<!--.*?-->|<script\b([^>]*)>(.*?)</script\s*>`)
var scriptFile = regexp.MustCompile(`(?i)(^|\s)src\s*=`)

func inlineScripts(page []byte) []string {
	var out []string
	for _, m := range scriptTag.FindAllSubmatch(bytes.ReplaceAll(page, []byte("\r\n"), []byte("\n")), -1) {
		if len(m[2]) > 0 && !scriptFile.Match(m[1]) {
			out = append(out, string(m[2]))
		}
	}
	return out
}

func fingerprint(script string) string {
	sum := sha256.Sum256([]byte(script))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}
