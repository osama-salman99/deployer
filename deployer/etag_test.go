package deployer

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Cloudflare strips the ETag from HTML it rewrites, so the page's 304 has to
// come from its date.
func TestPageAnswersAnUnchangedDateWith304(t *testing.T) {
	mod := time.Date(2026, 11, 15, 14, 0, 0, 400e6, time.UTC)
	get := func(since string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/", nil)
		if since != "" {
			req.Header.Set("If-Modified-Since", since)
		}
		rec := httptest.NewRecorder()
		WriteRevalidatedSince(rec, req, "text/html", []byte("<p>page</p>"), mod)
		return rec
	}
	first := get("")
	date := first.Header().Get("Last-Modified")
	if first.Code != 200 || date == "" {
		t.Fatalf("first answer %d, Last-Modified %q", first.Code, date)
	}
	if again := get(date); again.Code != 304 || again.Body.Len() != 0 {
		t.Errorf("same date: %d with %d bytes, want an empty 304", again.Code, again.Body.Len())
	}
	if older := get(mod.Add(-time.Hour).Format(http.TimeFormat)); older.Code != 200 {
		t.Errorf("older copy: %d, want 200", older.Code)
	}
}
