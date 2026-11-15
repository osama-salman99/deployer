package deployer

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
)

// WriteRevalidated sends body with an ETag made from its bytes, and a bare 304
// when the browser already holds that version: the page polls the push record
// every 30 s and it changes only when a push finishes.
func WriteRevalidated(w http.ResponseWriter, r *http.Request, contentType string, body []byte) {
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:8]) + `"`
	h := w.Header()
	h.Set("ETag", tag)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", contentType)
	if etagMatches(r.Header.Get("If-None-Match"), tag) {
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
