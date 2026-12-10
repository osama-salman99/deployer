package engine

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// slotFixture is a slotted service whose copy b answers health checks on srv.
func slotFixture(t *testing.T, healthy bool) (Service, *[]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	p, _ := strconv.Atoi(port)

	dir := t.TempDir()
	s := Service{Name: "photos", Unit: "photos@.service", Kind: KindJar,
		Target:        filepath.Join(dir, "app.jar"),
		HealthURL:     "http://127.0.0.1:" + strconv.Itoa(p-slotOffset) + "/actuator/health",
		Upstream:      "127.0.0.1:9030",
		HealthWaitSec: 1, Slots: true}

	var calls []string
	oldCtl, oldReload, oldDir, oldDrain := systemctl, reloadCaddy, slotsDir, drainWait
	oldActive, oldPoll, oldHandover := unitActive, healthPollEvery, handover
	systemctl = func(_ time.Duration, args ...string) error {
		calls = append(calls, strings.Join(args, " "))
		return nil
	}
	handover = func(s Service, action string) error {
		calls = append(calls, action+" "+s.Unit)
		return nil
	}
	reloadCaddy = func() error { calls = append(calls, "reload caddy"); return nil }
	slotsDir, drainWait = filepath.Join(dir, "caddy"), 0
	unitActive, healthPollEvery = func(string) string { return "active" }, 20*time.Millisecond
	t.Cleanup(func() {
		systemctl, reloadCaddy, slotsDir, drainWait = oldCtl, oldReload, oldDir, oldDrain
		unitActive, healthPollEvery, handover = oldActive, oldPoll, oldHandover
	})
	return s, &calls
}

func newJar(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "new.jar")
	if err := os.WriteFile(p, []byte("PK new release"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// Everyone else sees the copy that is serving: its unit and its ports.
func TestLiveFollowsTheServingCopy(t *testing.T) {
	s, _ := slotFixture(t, true)
	s.HealthURL = "http://localhost:9031/actuator/health"
	if got := live(s); got.Unit != "photos@a.service" || got.HealthURL != s.HealthURL || got.Upstream != "127.0.0.1:9030" {
		t.Fatalf("with no record copy a should serve, got %+v", got)
	}
	os.WriteFile(activeSlotPath(s), []byte("b"), 0o644)
	if got := live(s); got.Unit != "photos@b.service" || got.HealthURL != "http://localhost:9036/actuator/health" || got.Upstream != "127.0.0.1:9035" {
		t.Fatalf("copy b should serve on ports +5, got %+v", got)
	}
}

// A healthy release gets traffic, and only then is the old copy stopped.
func TestSwitchSlotsMovesTrafficOnceHealthy(t *testing.T) {
	s, calls := slotFixture(t, true)
	if err := switchSlots(s, newJar(t), "v2"); err != nil {
		t.Fatal(err)
	}
	want := []string{"restart photos@b.service", "reload caddy", "enable photos@b.service",
		"disable photos@a.service", "stop photos@a.service"}
	if strings.Join(*calls, ", ") != strings.Join(want, ", ") {
		t.Fatalf("calls %q, want %q", *calls, want)
	}
	if activeSlot(s) != "b" {
		t.Error("copy b should now be recorded as serving")
	}
	if port, _ := os.ReadFile(filepath.Join(slotsDir, "photos.port")); string(port) != "9035\n" {
		t.Errorf("caddy port = %q, want copy b's", port)
	}
	imp, _ := os.ReadFile(filepath.Join(slotsDir, "photos.caddy"))
	if want := "dynamic a 127.0.0.1 {file." + filepath.Join(slotsDir, "photos.port") + "}"; !strings.Contains(string(imp), want) {
		t.Errorf("caddy import = %q, want it to read the port file", imp)
	}
	if b, _ := os.ReadFile(slotJar(s, "b")); string(b) != "PK new release" {
		t.Errorf("copy b runs %q, want the new jar", b)
	}
}

// Once the import is in place, a switch only rewrites the port: Caddy is not reloaded.
func TestSwitchSlotsDoesNotReloadCaddyOnceSetUp(t *testing.T) {
	s, calls := slotFixture(t, true)
	if err := ensureImport(s); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	if err := switchSlots(s, newJar(t), "v2"); err != nil {
		t.Fatal(err)
	}
	for _, c := range *calls {
		if c == "reload caddy" {
			t.Fatalf("calls %q, want no reload", *calls)
		}
	}
	if port, _ := os.ReadFile(filepath.Join(slotsDir, "photos.port")); string(port) != "9035\n" {
		t.Errorf("caddy port = %q, want copy b's", port)
	}
}

// A release that never gets healthy is never switched to, and the old copy is left alone.
func TestSwitchSlotsLeavesTheOldCopyServingWhenUnhealthy(t *testing.T) {
	s, calls := slotFixture(t, false)
	if err := switchSlots(s, newJar(t), "v2"); err == nil {
		t.Fatal("an unhealthy release must fail the deploy")
	}
	if got := strings.Join(*calls, ", "); got != "restart photos@b.service, stop photos@b.service" {
		t.Fatalf("calls %q, want only the new copy started and stopped", got)
	}
	if activeSlot(s) != "a" {
		t.Error("copy a must still be recorded as serving")
	}
	for _, f := range []string{"photos.caddy", "photos.port"} {
		if _, err := os.Stat(filepath.Join(slotsDir, f)); err == nil {
			t.Errorf("caddy must not have been pointed anywhere, but %s exists", f)
		}
	}
}

// If Caddy will not take the new import, it keeps serving the old copy, and so must the files.
func TestSwitchSlotsUndoesTheUpstreamWhenCaddyRefuses(t *testing.T) {
	s, calls := slotFixture(t, true)
	reloadCaddy = func() error { *calls = append(*calls, "reload caddy"); return errors.New("bad config") }
	if err := switchSlots(s, newJar(t), "v2"); err == nil {
		t.Fatal("a refused reload must fail the deploy")
	}
	port, _ := os.ReadFile(filepath.Join(slotsDir, "photos.port"))
	if string(port) != "9030\n" || activeSlot(s) != "a" {
		t.Fatalf("port %q / slot %s, want copy a kept", port, activeSlot(s))
	}
	if _, err := os.Stat(filepath.Join(slotsDir, "photos.caddy")); err == nil {
		t.Error("the refused import must be taken away, so the next switch tries the reload again")
	}
	if last := (*calls)[len(*calls)-1]; last != "stop photos@b.service" {
		t.Errorf("last call %q, want the new copy stopped", last)
	}
}

// When copy b serves, the next deploy goes back to copy a on its own ports, not b's ports shifted twice.
func TestSwitchSlotsBackToA(t *testing.T) {
	s, calls := slotFixture(t, true)
	mu.Lock()
	prev := cfg
	cfg = Config{Services: []Service{s}}
	mu.Unlock()
	defer func() { mu.Lock(); cfg = prev; mu.Unlock() }()
	os.WriteFile(activeSlotPath(s), []byte("b"), 0o644)
	// Copy a's health URL is the fixture's server minus five; point copy a at the server instead.
	mu.Lock()
	cfg.Services[0].HealthURL = shiftPort(s.HealthURL, "b")
	mu.Unlock()

	if err := switchSlots(live(Get().Services[0]), newJar(t), "v3"); err != nil {
		t.Fatal(err)
	}
	if (*calls)[0] != "restart photos@a.service" || activeSlot(s) != "a" {
		t.Fatalf("calls %q, want copy a started and recorded", *calls)
	}
	if port, _ := os.ReadFile(filepath.Join(slotsDir, "photos.port")); string(port) != "9030\n" {
		t.Errorf("caddy port = %q, want copy a's", port)
	}
}

// A service whose copies must not both act hands over between them, before Caddy moves.
func TestSwitchSlotsHandsOverBeforeTrafficMoves(t *testing.T) {
	s, calls := slotFixture(t, true)
	s.Handover = true
	if err := switchSlots(s, newJar(t), "v2"); err != nil {
		t.Fatal(err)
	}
	want := []string{"restart photos@b.service", "release photos@a.service", "take photos@b.service",
		"reload caddy", "enable photos@b.service", "disable photos@a.service", "stop photos@a.service"}
	if strings.Join(*calls, ", ") != strings.Join(want, ", ") {
		t.Fatalf("calls %q, want %q", *calls, want)
	}
}

// A new copy that will not take over gives the house back to the old one, which keeps serving.
func TestSwitchSlotsHandsBackWhenTheNewCopyWillNotTakeOver(t *testing.T) {
	s, calls := slotFixture(t, true)
	s.Handover = true
	handover = func(sv Service, action string) error {
		*calls = append(*calls, action+" "+sv.Unit)
		if action == "take" && sv.Unit == "photos@b.service" {
			return errors.New("HTTP 500")
		}
		return nil
	}
	if err := switchSlots(s, newJar(t), "v2"); err == nil {
		t.Fatal("a refused take-over must fail the deploy")
	}
	want := []string{"restart photos@b.service", "release photos@a.service", "take photos@b.service",
		"release photos@b.service", "take photos@a.service", "stop photos@b.service"}
	if strings.Join(*calls, ", ") != strings.Join(want, ", ") {
		t.Fatalf("calls %q, want %q", *calls, want)
	}
	if activeSlot(s) != "a" {
		t.Error("copy a must still be recorded as serving")
	}
}

// If Caddy refuses after the handover, the house goes back to the copy Caddy still sends traffic to.
func TestSwitchSlotsHandsBackWhenCaddyRefuses(t *testing.T) {
	s, calls := slotFixture(t, true)
	s.Handover = true
	reloadCaddy = func() error { *calls = append(*calls, "reload caddy"); return errors.New("bad config") }
	if err := switchSlots(s, newJar(t), "v2"); err == nil {
		t.Fatal("a refused reload must fail the deploy")
	}
	want := []string{"restart photos@b.service", "release photos@a.service", "take photos@b.service",
		"reload caddy", "release photos@b.service", "take photos@a.service", "stop photos@b.service"}
	if strings.Join(*calls, ", ") != strings.Join(want, ", ") {
		t.Fatalf("calls %q, want %q", *calls, want)
	}
}

// The handover call goes to the copy's management port, beside its health check.
func TestAskHandoverPostsTheAction(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Content-Type") + " " + string(b)
	}))
	defer srv.Close()
	if err := askHandover(Service{HealthURL: srv.URL + "/actuator/health"}, "take"); err != nil {
		t.Fatal(err)
	}
	if want := `POST /actuator/handover application/json {"action":"take"}`; got != want {
		t.Fatalf("sent %q, want %q", got, want)
	}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) })
	if err := askHandover(Service{HealthURL: srv.URL + "/actuator/health"}, "take"); err == nil {
		t.Fatal("a refused handover must be an error")
	}
}

// A program (Health) runs as two copies too: the copy it switches to must be runnable,
// or every deploy fails with "Permission denied" while the old copy keeps serving.
func TestSwitchSlotsInstallsARunnableBinary(t *testing.T) {
	s, _ := slotFixture(t, true)
	s.Name, s.Unit, s.Kind = "vps-health", "vps-health@.service", KindBinary
	s.Target = filepath.Join(filepath.Dir(s.Target), "vps-health")
	if err := switchSlots(s, newJar(t), "v2"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(filepath.Dir(s.Target), "vps-health-b"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("copy b's program is %v, want it runnable", fi.Mode().Perm())
	}
}
