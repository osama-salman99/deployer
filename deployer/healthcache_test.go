package deployer

import (
	"sync/atomic"
	"testing"
	"time"
)

// An address off the VPS (the Launcher's, through Cloudflare) must not hold up the app list: after the first
// answer it comes from memory at once, and a fresh one is asked for in the background.
func TestStatusHealthyRemembersAddressesOffTheVPS(t *testing.T) {
	var calls atomic.Int32
	answer := atomic.Bool{}
	answer.Store(true)
	oldProbe, oldFresh, oldMax := healthProbe, remoteHealthFresh, remoteHealthMaxAge
	t.Cleanup(func() {
		healthProbe, remoteHealthFresh, remoteHealthMaxAge = oldProbe, oldFresh, oldMax
		remoteMu.Lock()
		remoteAns = map[string]*remoteHealth{}
		remoteMu.Unlock()
	})
	healthProbe = func(string) bool { calls.Add(1); time.Sleep(80 * time.Millisecond); return answer.Load() }
	remoteHealthFresh, remoteHealthMaxAge = 50*time.Millisecond, time.Hour

	const remote = "https://example.test/version.json"
	if !statusHealthy(remote) || calls.Load() != 1 {
		t.Fatalf("first ask: want one probe and true, got %d probes", calls.Load())
	}
	start := time.Now()
	if !statusHealthy(remote) {
		t.Fatal("second ask: want the remembered true")
	}
	if d := time.Since(start); d > 30*time.Millisecond {
		t.Fatalf("second ask waited %v on the network; it should come from memory", d)
	}
	if calls.Load() != 1 {
		t.Fatalf("a fresh answer was asked again: %d probes", calls.Load())
	}

	// Once the answer is older than remoteHealthFresh, the old one is still given at once and a new one asked
	// in the background; the next ask sees the new answer.
	time.Sleep(60 * time.Millisecond)
	answer.Store(false)
	start = time.Now()
	if !statusHealthy(remote) {
		t.Fatal("stale ask: want the remembered true while the new answer is on its way")
	}
	if d := time.Since(start); d > 30*time.Millisecond {
		t.Fatalf("stale ask waited %v", d)
	}
	deadline := time.Now().Add(2 * time.Second)
	for statusHealthy(remote) {
		if time.Now().After(deadline) {
			t.Fatal("the background answer never arrived")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Addresses on the VPS answer in milliseconds, so they are asked every time: a stopped app shows at once.
func TestStatusHealthyAsksLocalAddressesEveryTime(t *testing.T) {
	var calls atomic.Int32
	oldProbe := healthProbe
	t.Cleanup(func() { healthProbe = oldProbe })
	healthProbe = func(string) bool { calls.Add(1); return true }
	for _, u := range []string{"http://localhost:8281/actuator/health", "http://127.0.0.1:8202/version", "http://[::1]:8200/version"} {
		statusHealthy(u)
		statusHealthy(u)
	}
	if calls.Load() != 6 {
		t.Fatalf("want every local ask to probe (6), got %d", calls.Load())
	}
}

// After remoteHealthMaxAge an old answer is not trusted any more: the ask waits for a new one.
func TestStatusHealthyAsksAgainWhenTooOld(t *testing.T) {
	var calls atomic.Int32
	oldProbe, oldMax := healthProbe, remoteHealthMaxAge
	t.Cleanup(func() {
		healthProbe, remoteHealthMaxAge = oldProbe, oldMax
		remoteMu.Lock()
		remoteAns = map[string]*remoteHealth{}
		remoteMu.Unlock()
	})
	healthProbe = func(string) bool { return calls.Add(1) == 1 }
	remoteHealthMaxAge = 20 * time.Millisecond
	const remote = "https://example.com/version.json"
	if !statusHealthy(remote) {
		t.Fatal("first answer should be true")
	}
	time.Sleep(30 * time.Millisecond)
	if statusHealthy(remote) {
		t.Fatal("an answer older than the limit must be asked again (now false)")
	}
}
