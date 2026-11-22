package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/osama-salman99/deployer/engine"
)

func signed(event, body, secret string) *http.Request {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	r := httptest.NewRequest(http.MethodPost, "/hooks/github", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", event)
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return r
}

func TestTheWebhookTrustsOnlyItsSignature(t *testing.T) {
	defer engine.ForTest(t.TempDir(), true)()
	call := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleWebhook(w, r)
		return w
	}
	if w := call(signed("ping", `{}`, "sec")); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no secret set: %d, want 503", w.Code)
	}
	if err := engine.SetConfigForTest(engine.Config{WebhookSecret: "sec"}); err != nil {
		t.Fatal(err)
	}
	if w := call(signed("ping", `{}`, "wrong")); w.Code != http.StatusUnauthorized {
		t.Fatalf("a bad signature: %d, want 401", w.Code)
	}
	if w := call(signed("ping", `{}`, "sec")); w.Code != http.StatusOK || w.Body.String() != "pong" {
		t.Fatalf("ping: %d %q", w.Code, w.Body.String())
	}
	body := `{"action":"published","release":{"tag_name":"v2-abc"},"repository":{"full_name":"o/nobody"}}`
	if w := call(signed("release", body, "sec")); w.Code != http.StatusNotFound {
		t.Fatalf("a release of an unknown repo: %d, want 404", w.Code)
	}
}
