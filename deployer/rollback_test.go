package deployer

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func jsonInto(s string, out any) error { return json.Unmarshal([]byte(s), out) }

type fakeFile struct{ name, status, patch string }

// stubGitHubDiff answers the compare call with files, and file reads with bodies.
func stubGitHubDiff(t *testing.T, files []fakeFile, bodies map[string]string) {
	t.Helper()
	prevC, prevF := ghCompare, ghContent
	ghCompare = func(repo, from, to string, out any) error {
		var b strings.Builder
		b.WriteString(`{"files":[`)
		for i, f := range files {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"filename":%q,"status":%q,"patch":%q}`, f.name, f.status, f.patch)
		}
		b.WriteString("]}")
		return jsonInto(b.String(), out)
	}
	ghContent = func(repo, path, ref string) (string, error) {
		if body, ok := bodies[path+"@"+ref]; ok {
			return body, nil
		}
		if body, ok := bodies[path]; ok {
			return body, nil
		}
		return "", errors.New("not found")
	}
	layoutCache.Range(func(k, _ any) bool { layoutCache.Delete(k); return true })
	t.Cleanup(func() { ghCompare, ghContent = prevC, prevF })
}

func writeMetrics(t *testing.T, lines ...string) {
	t.Helper()
	prev := metricsFile
	metricsFile = filepath.Join(t.TempDir(), "metrics.jsonl")
	t.Cleanup(func() { metricsFile = prev })
	write(t, metricsFile, strings.Join(lines, "\n")+"\n")
}

func TestRollbackGoesToTheReleaseLiveBeforeTheRunningOne(t *testing.T) {
	writeMetrics(t,
		`{"service":"svc","tag":"v48-aaa","outcome":"live","run":1}`,
		`{"service":"svc","tag":"v49-bbb","outcome":"live","run":2}`,
		`{"service":"svc","tag":"v50-ccc","outcome":"build_failed","run":3}`,
		`{"service":"other","tag":"v50-ddd","outcome":"live","run":4}`,
		`{"service":"svc","tag":"v51-eee","outcome":"live","run":5}`,
		`{"service":"svc","tag":"v52-fff","outcome":"live","run":6}`,
	)
	s := Service{Name: "svc"}
	if got := previousTag(s, "v51-eee"); got != "v49-bbb" {
		t.Fatalf("running v51: back to %q, want v49-bbb (v50 never went live, v52 is newer)", got)
	}
	if got := previousTag(s, "v48-aaa"); got != "" {
		t.Fatalf("running the oldest: back to %q, want nothing", got)
	}
}

func TestRollbackRefusesWhenTheDataLayoutChanged(t *testing.T) {
	entity := "package a;\n@Entity\npublic class Item {\n  Long id;\n}\n"
	cases := []struct {
		why    string
		files  []fakeFile
		bodies map[string]string
		want   bool
	}{
		{"page and controller only", []fakeFile{
			{"src/main/resources/static/index.html", "modified", "-<b>old</b>\n+<b>new</b>"},
			{"src/main/java/a/ItemController.java", "modified", "@@ -1 +1 @@\n-return a;\n+return b;"},
		}, map[string]string{"src/main/java/a/ItemController.java": "@RestController class ItemController {}"}, false},
		{"a new column annotation", []fakeFile{
			{"src/main/java/a/Item.java", "modified", "+  @Column(nullable = false)\n+  String note;"},
		}, nil, true},
		{"a plain field added to an entity", []fakeFile{
			{"src/main/java/a/Item.java", "modified", "@@ -3 +3 @@\n+  String note;"},
		}, map[string]string{"src/main/java/a/Item.java": entity}, true},
		{"a migration file", []fakeFile{{"src/main/resources/db/migration/V2__note.sql", "added", "+ALTER TABLE item ADD note text;"}}, nil, true},
		{"a big entity file", []fakeFile{{"src/main/java/a/Item.java", "modified", ""}}, map[string]string{"src/main/java/a/Item.java": entity}, true},
		{"a big file with the same tables", []fakeFile{{"server.py", "modified", ""}},
			map[string]string{"server.py": "db.execute('CREATE TABLE s (id)')\nprint(1)"}, false},
		{"a big file with a new table", []fakeFile{{"server.py", "modified", ""}},
			map[string]string{"server.py@v1-a": "print(1)", "server.py@v2-b": "db.execute('CREATE TABLE s (id)')"}, true},
		{"a moved file with no change", []fakeFile{{"src/main/java/b/Item.java", "renamed", ""}}, nil, false},
		{"a Go struct", []fakeFile{{"main.go", "modified", "+\tx := 1"}}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.why, func(t *testing.T) {
			stubGitHubDiff(t, c.files, c.bodies)
			got, err := layoutChanged("o/x", "v1-a", "v2-b")
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("layout changed = %v, want %v", got, c.want)
			}
		})
	}
}

// A rollback service with a running release, a record of the one before, and a config.
func rollbackSetup(t *testing.T) Service {
	t.Helper()
	stubNotify(t)
	s := tempJarService(t)
	s.Repo, s.Enabled = "o/"+s.Name, true
	write(t, deployedTagPath(s), "v51-eee")
	writeMetrics(t,
		`{"service":"`+s.Name+`","tag":"v50-ccc","outcome":"live","run":1}`,
		`{"service":"`+s.Name+`","tag":"v51-eee","outcome":"live","run":2}`)
	mu.Lock()
	prev := cfg
	cfg = Config{WebhookSecret: "sec", Services: []Service{s}}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); cfg = prev; mu.Unlock() })
	return s
}

func post(h http.HandlerFunc, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestRollbackHoldsTheAppUntilSomeoneInstalls(t *testing.T) {
	s := rollbackSetup(t)
	stubGitHubDiff(t, []fakeFile{{"src/main/resources/static/index.html", "modified", "+x"}}, nil)
	installed := make(chan string, 4)
	stubDeployOnce(t, func(n int) error { return nil })
	prevOnce := deployOnce
	deployOnce = func(s Service, tag string) error { installed <- tag; return prevOnce(s, tag) }

	if w := post(HandleRollback, "/api/rollback/"+s.Name); w.Code != http.StatusAccepted {
		t.Fatalf("rollback: %d %s", w.Code, w.Body)
	}
	if got := <-installed; got != "v50-ccc" {
		t.Fatalf("rollback installed %q, want v50-ccc", got)
	}
	waitFor(t, "the rollback to finish", func() bool { _, busy := Deploying(s.Name); return !busy && deployedTag(s) == "v50-ccc" })
	if heldTag(s) != "v50-ccc" {
		t.Fatalf("after a rollback the app is held at %q, want v50-ccc", heldTag(s))
	}

	// A new release arriving by webhook waits.
	body := `{"action":"published","release":{"tag_name":"v52-fff"},"repository":{"full_name":"` + s.Repo + `"}}`
	mac := hmac.New(sha256.New, []byte("sec"))
	mac.Write([]byte(body))
	r := httptest.NewRequest(http.MethodPost, "/hooks/github", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", "release")
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	HandleWebhook(httptest.NewRecorder(), r)
	time.Sleep(50 * time.Millisecond)
	select {
	case tag := <-installed:
		t.Fatalf("a held app installed %s from a webhook", tag)
	default:
	}

	// Installing the newest by hand lifts the hold.
	prevFetch := fetchRelease
	fetchRelease = func(repo, tag string) (ghRelease, error) { return ghRelease{TagName: "v52-fff"}, nil }
	t.Cleanup(func() { fetchRelease = prevFetch })
	if w := post(HandleRedeploy, "/api/redeploy/"+s.Name); w.Code != http.StatusAccepted {
		t.Fatalf("install: %d", w.Code)
	}
	if heldTag(s) != "" {
		t.Fatal("installing the newest by hand left the hold on")
	}
	if got := <-installed; got != "v52-fff" {
		t.Fatalf("resume installed %q, want v52-fff", got)
	}
	waitFor(t, "the install to finish", func() bool { _, busy := Deploying(s.Name); return !busy })
}

func TestRollbackRefusedLeavesEverythingAsItWas(t *testing.T) {
	s := rollbackSetup(t)
	stubGitHubDiff(t, []fakeFile{{"src/main/java/a/Item.java", "modified", "+  @Column\n+  String note;"}}, nil)
	calls := stubDeployOnce(t, func(n int) error { return nil })
	w := post(HandleRollback, "/api/rollback/"+s.Name)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "data layout changed") {
		t.Fatalf("rollback over a layout change: %d %q, want 409 saying why", w.Code, w.Body)
	}
	time.Sleep(50 * time.Millisecond)
	if *calls != 0 || heldTag(s) != "" || deployedTag(s) != "v51-eee" {
		t.Fatalf("a refused rollback changed things: %d installs, hold %q, running %q", *calls, heldTag(s), deployedTag(s))
	}
}

func TestAFailedRollbackDropsTheHold(t *testing.T) {
	s := rollbackSetup(t)
	stubGitHubDiff(t, nil, nil)
	stubDeployOnce(t, func(n int) error { return errors.New("does not start") })
	if w := post(HandleRollback, "/api/rollback/"+s.Name); w.Code != http.StatusAccepted {
		t.Fatalf("rollback: %d", w.Code)
	}
	waitFor(t, "the hold to go", func() bool {
		_, err := os.Stat(holdTagPath(s))
		_, busy := Deploying(s.Name)
		return os.IsNotExist(err) && !busy
	})
	if deployedTag(s) != "v51-eee" {
		t.Fatalf("after a failed rollback the record says %q, want v51-eee still", deployedTag(s))
	}
}
