package engine

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The real deployOnce against a fake GitHub: a release is installed only when its file
// matches the checksum the release published beside it.

func checksumService(t *testing.T) Service {
	t.Helper()
	dir := t.TempDir()
	s := Service{Name: "cart", Repo: "osama-salman99/cart", Kind: KindJar, Target: filepath.Join(dir, "app.jar"),
		AssetPattern: `cart-.*\.jar$`, Enabled: true}
	write(t, s.Target, "the running jar")
	return s
}

func TestAMatchingFileIsInstalled(t *testing.T) {
	w := newFetchWorld(t)
	w.uploaded()
	s := checksumService(t)
	if err := deployOnce(s, "v43-x"); err != nil {
		t.Fatalf("a release whose file matches its checksum: %v", err)
	}
	if got := read(t, s.Target); got != string(released) {
		t.Fatalf("installed %q", got)
	}
}

func TestAReleaseWithoutAChecksumIsNotInstalled(t *testing.T) {
	stubNotify(t)
	w := newFetchWorld(t)
	w.rel = ghRelease{TagName: "v43-x", Assets: []ghAsset{w.jarAsset()}} // no .sha256 beside it
	s := checksumService(t)
	err := deployOnce(s, "v43-x")
	if err == nil || plainReason(err) != "Release has no checksum" {
		t.Fatalf("a release with no checksum: %v (%q), want a refusal", err, plainReason(err))
	}
	if got := read(t, s.Target); got != "the running jar" {
		t.Fatalf("the running jar was replaced by an unchecked one: %q", got)
	}
}

func TestAFileThatDoesNotMatchIsNotInstalled(t *testing.T) {
	sent := stubNotify(t)
	w := newFetchWorld(t)
	w.uploaded()
	w.sumBody = strings.Repeat("ab", 32) // a checksum of something else
	s := checksumService(t)
	err := deployOnce(s, "v43-x")
	if err == nil || plainReason(err) != "File didn't match its checksum" {
		t.Fatalf("a mismatched file: %v (%q), want a refusal", err, plainReason(err))
	}
	if got := read(t, s.Target); got != "the running jar" {
		t.Fatalf("the running jar was replaced by a mismatched one: %q", got)
	}
	if len(*sent) != 1 || !strings.Contains((*sent)[0], "urgent") {
		t.Fatalf("a mismatch must page urgently once, got %v", *sent)
	}
}

// A deploy's record holds each step with its times, and a failed one says why in plain words.
func TestARunRecordsItsStepsAndWhy(t *testing.T) {
	stubNotify(t)
	w := newFetchWorld(t)
	w.uploaded()
	s := checksumService(t)
	s.Name = "steps-" + filepath.Base(filepath.Dir(s.Target))
	if err := Deploy(s, "v43-x"); err != nil {
		t.Fatal(err)
	}
	runs := RecentRuns(s.Name, 5)
	if len(runs) != 1 || runs[0].Outcome != "live" || runs[0].Version != "v43" {
		t.Fatalf("runs %+v, want one live v43", runs)
	}
	var names []string
	for _, st := range runs[0].Steps {
		if st.End < st.Start || !st.OK {
			t.Errorf("step %+v not finished well", st)
		}
		names = append(names, st.Name)
	}
	if got := strings.Join(names, ","); got != "fetch,check,install" {
		t.Fatalf("steps %s, want fetch,check,install (no unit: nothing to start)", got)
	}

	stubDeployOnce(t, func(int) error {
		end := step("health", "Wait for answer")
		err := errors.New("verify: cart did not become healthy within 1m30s")
		end(err, "")
		return err
	})
	if err := Deploy(s, "v44-y"); err == nil {
		t.Fatal("want a failure")
	}
	r := RecentRuns(s.Name, 1)[0]
	if r.Outcome != "failed" || r.Why != "Didn't answer within 90 s" || r.Attempt != len(retryDelays)+1 {
		t.Fatalf("failed run %+v", r)
	}
	if last := r.Steps[len(r.Steps)-1]; last.OK || last.Note != "Didn't answer within 90 s" || last.Attempt != r.Attempt {
		t.Fatalf("its last step %+v", last)
	}
}

func TestPlainReasons(t *testing.T) {
	for raw, want := range map[string]string{
		"verify: x did not become healthy within 1m0s": "Didn't answer within 60 s",
		"verify: x did not become healthy within 45s":  "Didn't answer within 45 s",
		"restart: systemctl restart x: exit status 1":  "Wouldn't start",
		"download: asset download: 502 Bad Gateway":    "Download failed",
		"locate asset: no asset matching":              "Release has no file to install",
		"something nobody planned for":                 "Didn't go live",
	} {
		if got := plainReason(errors.New(raw)); got != want {
			t.Errorf("%q reads %q, want %q", raw, got, want)
		}
	}
	if got := plainReason(&ghLimitError{until: time.Now()}); got != "GitHub limit reached" {
		t.Errorf("the GitHub limit reads %q", got)
	}
}
