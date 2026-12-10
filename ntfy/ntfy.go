// Package ntfy is the one place Deploy's ntfy alerts are sent from.
//
// It exists because three near-identical copies of this POST used to live in the
// canary, watchdog and deployer packages, and none of them folded the Title
// header to ASCII. ntfy delivers a non-ASCII Title via a path that silently
// DROPS the entire message. No call site trips it today because every current
// Title is a static ASCII string, but the first time anyone interpolates a unit
// name, tag or arrow into a Title, that alert would have vanished with no error.
// Folding in one shared Send makes the whole class of bug structurally
// impossible and is covered by ntfy_test.go.
package ntfy

import (
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/osama-salman99/deployer/site"
)

// URL is the ntfy topic alerts post to when no phone took them, from NTFY_URL (e.g.
// https://<the ntfy server>/<a topic name nobody would guess>). Empty: no ntfy, the alert is only logged.
// A var so a test can point Send at an httptest server.
var URL = os.Getenv("NTFY_URL")

// client has a deadline so a hung ntfy POST can't stall a caller's loop (the
// watchdog ticker, the deploy path). A var so a test can swap it if needed.
var client = &http.Client{Timeout: 10 * time.Second}

// Push, when set (main sets it to Health's local inbox), is tried first: the alert
// goes straight to the Health home-screen app, silently, and ntfy is only used when
// no phone took it (Health down, none signed up yet, or Apple's push service
// unreachable).
var Push func(title, message, link string) bool

// Send delivers an alert: to the phone through Push when it can, else it POSTs
// message to ntfy with the given Title/Tags/Priority. logPrefix names the source
// package so an error line is still attributable after unification. Errors are
// logged, never fatal — a dropped alert must not take down the caller.
func Send(logPrefix, title, message, tag, priority string) {
	SendLink(logPrefix, title, message, tag, priority, Home())
}

// Home is where a tap on an alert opens: Deploy itself, by its full address, since
// the alert reaches the phone through Health's app.
func Home() string { return site.URL("deploy", "/") }

// SendLink is Send with the page a tap on the alert opens, for an alert whose
// fix lives on another page (a full https address on the domain).
func SendLink(logPrefix, title, message, tag, priority, link string) {
	if Push != nil && Push(title, message, link) {
		return
	}
	if URL == "" {
		log.Printf("%s: alert not sent (no phone took it and NTFY_URL is not set): %s", logPrefix, asciiHeader(title))
		return
	}
	req, err := http.NewRequest("POST", URL, strings.NewReader(message))
	if err != nil {
		log.Printf("%s: ntfy request error: %v", logPrefix, err)
		return
	}
	req.Header.Set("Title", asciiHeader(title))
	req.Header.Set("Tags", tag)
	if strings.HasPrefix(link, "https://") {
		req.Header.Set("Click", link)
	}
	req.Header.Set("Priority", priority)
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("%s: ntfy send error: %v", logPrefix, err)
		return
	}
	resp.Body.Close()
}

// asciiHeader folds title to pure ASCII so ntfy can't silently drop the push.
// It maps the typographic characters that actually show up in alert text
// (dashes, arrows, smart quotes, ellipsis, non-breaking space) to ASCII, drops
// anything still non-ASCII (matching the Java NtfyClient's "unmappable ->
// removed" behavior), and collapses the whitespace those removals can leave.
func asciiHeader(title string) string {
	title = headerFolder.Replace(title)
	var b strings.Builder
	b.Grow(len(title))
	for _, r := range title {
		if r < 128 {
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

var headerFolder = strings.NewReplacer(
	"—", "-", "–", "-", "―", "-", "‑", "-", // em / en / horizontal-bar / non-breaking hyphen
	"→", "->", "←", "<-",
	"“", "\"", "”", "\"", "‘", "'", "’", "'",
	"…", "...",
	" ", " ", // non-breaking space
)
