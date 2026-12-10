package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Turning zero-downtime deploys on for an app with no second copy would make every
// one of its deploys fail, so the save is refused; an app that has one is fine, a
// static site needs none, and a setting that was already on never blocks a save.
func TestZeroDowntimeIsRefusedWhereNoSecondCopyExists(t *testing.T) {
	dir := t.TempDir()
	prev := unitDir
	unitDir = dir
	t.Cleanup(func() { unitDir = prev })
	if err := os.WriteFile(filepath.Join(dir, "weather@.service"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	weather := Service{Name: "weather", Kind: KindJar, Unit: "weather@.service", Upstream: "127.0.0.1:9020", Slots: true}
	health := Service{Name: "vps-health", Kind: KindBinary, Unit: "vps-health.service", Slots: true}
	site := Service{Name: "osmosis-index", Kind: KindTarball, Slots: true, Upstream: "x"}
	self := Service{Name: "deploy", Kind: KindBinary, Unit: selfUnit, Slots: true}

	none := Config{}
	if err := checkCopies(&none, &Config{Services: []Service{weather}}); err != nil {
		t.Fatalf("an app with a second copy was refused: %v", err)
	}
	if err := checkCopies(&none, &Config{Services: []Service{health}}); err == nil || !strings.Contains(err.Error(), "No second copy") {
		t.Fatalf("an app without a second copy was let through: %v", err)
	}
	if err := checkCopies(&none, &Config{Services: []Service{self}}); err == nil {
		t.Fatal("Deploy itself was let through")
	}
	noAddr := weather
	noAddr.Upstream = ""
	if err := checkCopies(&none, &Config{Services: []Service{noAddr}}); err == nil {
		t.Fatal("a missing first-copy address was let through")
	}
	c := Config{Services: []Service{site}}
	if err := checkCopies(&none, &c); err != nil || c.Services[0].Slots || c.Services[0].Upstream != "" {
		t.Fatalf("a static site's flag was not dropped: %v %+v", err, c.Services[0])
	}
	old := Config{Services: []Service{health}}
	if err := checkCopies(&old, &Config{Services: []Service{health}}); err != nil {
		t.Fatalf("a setting already on blocked the save: %v", err)
	}

	if st, _ := Copies(weather); st != "ready" {
		t.Fatalf("weather: %q", st)
	}
	if st, why := Copies(Service{Name: "session-controller", Unit: "session-controller.service"}); st != "" || !strings.Contains(why, "sessions") {
		t.Fatalf("session-controller: %q %q", st, why)
	}
}
