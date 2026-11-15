package deployer

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// WriteRevalidated sends body with an ETag made from its bytes, and a bare 304
// when the browser already holds that version: the page polls the push record
// every 30 s and it changes only when a push finishes.
func WriteRevalidated(w http.ResponseWriter, r *http.Request, contentType string, body []byte) {
	WriteRevalidatedSince(w, r, contentType, body, time.Time{})
}

// WriteRevalidatedSince is WriteRevalidated with a Last-Modified date as well (when
// mod is set). Cloudflare drops the ETag from HTML it rewrites but keeps the date,
// so for a page the date is what brings the 304.
func WriteRevalidatedSince(w http.ResponseWriter, r *http.Request, contentType string, body []byte, mod time.Time) {
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:8]) + `"`
	h := w.Header()
	h.Set("ETag", tag)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", contentType)
	if !mod.IsZero() {
		h.Set("Last-Modified", mod.UTC().Format(http.TimeFormat))
	}
	inm := r.Header.Get("If-None-Match")
	if (inm != "" && etagMatches(inm, tag)) || (inm == "" && notModifiedSince(r, mod)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(body)
}

// etagMatches is the weak comparison If-None-Match asks for: Cloudflare turns a
// strong tag into a weak one (W/) when it compresses the reply.
func etagMatches(header, tag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == tag || t == "*" {
			return true
		}
	}
	return false
}

// notModifiedSince: the browser's copy is dated at or after mod (to the second).
func notModifiedSince(r *http.Request, mod time.Time) bool {
	if mod.IsZero() {
		return false
	}
	t, err := http.ParseTime(r.Header.Get("If-Modified-Since"))
	return err == nil && !mod.Truncate(time.Second).After(t)
}
