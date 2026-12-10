package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/osama-salman99/deployer/engine"
)

func put(h http.HandlerFunc, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

// The page learns only whether a secret is set, never its value, and saving the page as it
// came back keeps the secrets.
func TestSettingsNeverSendSecretsAndKeepThemOnSave(t *testing.T) {
	defer engine.ForTest(t.TempDir(), true)()
	const tok, sec = "ghp_realTokenValue1234567890", "realWebhookSecretValue0987"
	if err := engine.SetConfigForTest(engine.Config{GitHubToken: tok, WebhookSecret: sec, Services: []engine.Service{{Name: "x"}}}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handleSettings(w, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	body := w.Body.String()
	if strings.Contains(body, tok) || strings.Contains(body, sec) {
		t.Fatal("GET /api/settings sent a secret to the browser")
	}
	if !strings.Contains(body, `"github_token":"`+engine.SecretMask+`"`) {
		t.Fatalf("a set token should read as the mask: %s", body)
	}
	if w := put(handleSettings, "/api/settings", body); w.Code != http.StatusNoContent {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if c := engine.Stored(); c.GitHubToken != tok || c.WebhookSecret != sec || len(c.Services) != 1 {
		t.Fatal("saving the masked page replaced the secrets or lost an app")
	}
	if w := put(handleSettings, "/api/settings", `{"github_token":"ghp_new","webhook_secret":""}`); w.Code != http.StatusNoContent {
		t.Fatalf("save: %d", w.Code)
	}
	if c := engine.Stored(); c.GitHubToken != "ghp_new" || c.WebhookSecret != "" {
		t.Fatal("a typed value was not saved, or an emptied one not cleared")
	}
	// A field left out keeps its value.
	if w := put(handleSettings, "/api/settings", `{"watchdog_enabled":true}`); w.Code != http.StatusNoContent || engine.Stored().GitHubToken != "ghp_new" {
		t.Fatalf("a save without the token cleared it: %d", w.Code)
	}
}

// An app's settings are checked before they are saved, and the refusal says what is wrong.
func TestAppSettingsAreCheckedBeforeSaving(t *testing.T) {
	defer engine.ForTest(t.TempDir(), true)()
	notes := engine.Service{Name: "notes", Repo: "o/notes", Kind: "jar", Target: "/opt/notes/app.jar", AssetPattern: `\.jar$`, Enabled: true}
	if err := engine.SetConfigForTest(engine.Config{Services: []engine.Service{notes}}); err != nil {
		t.Fatal(err)
	}
	call := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/app/notes/settings", strings.NewReader(body))
		r.SetPathValue("name", "notes")
		r.SetPathValue("action", "settings")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		handleAppAction(w, r)
		return w
	}
	if w := call(`{"repo":"o/notes","kind":"jar","target":"relative/app.jar","asset_pattern":"x"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "must start with /") {
		t.Fatalf("a relative path: %d %q, want a refusal saying why", w.Code, w.Body.String())
	}
	if w := call(`{"repo":"o/notes","kind":"jar","target":"/opt/notes/app.jar","asset_pattern":"\\.jar$","health_wait_sec":120,"enabled":true}`); w.Code != http.StatusAccepted {
		t.Fatalf("good settings: %d %q", w.Code, w.Body.String())
	}
	if s := engine.Stored().Services[0]; s.HealthWaitSec != 120 || s.Name != "notes" {
		t.Fatalf("saved %+v", s)
	}
}
