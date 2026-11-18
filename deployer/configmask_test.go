package deployer

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// The settings page must never receive the GitHub token or the webhook secret:
// anything the browser holds can end up in a saved page, a screenshot or a
// session's copy of the API. Saving the page back unchanged must keep both.
func TestConfigNeverSendsSecretsAndKeepsThemOnSave(t *testing.T) {
	prevPath := configPath
	configPath = filepath.Join(t.TempDir(), "deploy-config.json")
	t.Cleanup(func() { configPath = prevPath })
	prevActive := active
	active = func() bool { return true }
	t.Cleanup(func() { active = prevActive })
	prevSave := OnSave
	OnSave = nil
	t.Cleanup(func() { OnSave = prevSave })

	const tok, sec = "ghp_realTokenValue1234567890", "realWebhookSecretValue0987"
	if err := Put(Config{GitHubToken: tok, WebhookSecret: sec, Services: []Service{{Name: "x"}}}); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	HandleConfig(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	body, _ := io.ReadAll(w.Body)
	if strings.Contains(string(body), tok) || strings.Contains(string(body), sec) {
		t.Fatalf("GET /api/config sent a secret to the browser")
	}
	if !strings.Contains(string(body), `"github_token":"`+secretMask+`"`) {
		t.Fatalf("a set token should read as the mask, so the page still shows it is set: %s", body)
	}

	// The page saves what it was given (with the mask) — the real values must stay.
	req := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(string(body)))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w = httptest.NewRecorder()
	HandleConfig(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if c := Stored(); c.GitHubToken != tok || c.WebhookSecret != sec {
		t.Fatalf("saving the masked page replaced the secrets")
	}

	// A new value typed in replaces it; an emptied field clears it.
	req = httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"github_token":"ghp_new","webhook_secret":"","services":[{"name":"x"}]}`))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w = httptest.NewRecorder()
	HandleConfig(w, req)
	if c := Stored(); w.Code != http.StatusNoContent || c.GitHubToken != "ghp_new" || c.WebhookSecret != "" {
		t.Fatalf("a typed value was not saved: %d", w.Code)
	}
}
