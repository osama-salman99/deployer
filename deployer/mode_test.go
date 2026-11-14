package deployer

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// watching runs a test as the app that is not in charge.
func watching(t *testing.T) {
	t.Helper()
	prev := active
	active = func() bool { return false }
	t.Cleanup(func() { active = prev })
}

func TestTheSwitchFileNamesWhoDeploys(t *testing.T) {
	dir := t.TempDir()
	prev := switchPath
	switchPath = filepath.Join(dir, "deployer")
	t.Cleanup(func() { switchPath = prev })

	if InCharge() != "health" {
		t.Fatalf("no switch file: %q is in charge, want health (the old way)", InCharge())
	}
	for content, want := range map[string]string{"deploy\n": "deploy", "deploy": "deploy", "health": "health", "": "health", "Deploy": "health"} {
		os.WriteFile(switchPath, []byte(content), 0o644)
		if got := InCharge(); got != want {
			t.Errorf("switch file %q: %q in charge, want %q", content, got, want)
		}
	}
}

func TestWatchingChangesNothing(t *testing.T) {
	watching(t)
	dir := t.TempDir()

	prevOnce := deployOnce
	installed := false
	deployOnce = func(s Service, tag string) error { installed = true; return nil }
	t.Cleanup(func() { deployOnce = prevOnce })

	prevNotify := notify
	t.Cleanup(func() { notify = prevNotify })
	notify = prevNotify // the real one: it must not reach ntfy while watching

	s := Service{Name: "svc", Kind: KindJar, Target: filepath.Join(dir, "app.jar"), Enabled: true}
	if err := Deploy(s, "v9-abc"); err != nil {
		t.Fatalf("Deploy while watching: %v", err)
	}
	if installed {
		t.Fatal("Deploy installed a release while Health is in charge")
	}
	markFailed(s, "v9-abc", os.ErrInvalid)
	recordFailure(s, "v9-abc")
	if _, err := os.Stat(failedTagPath(s)); !os.IsNotExist(err) {
		t.Fatal("a failure record was written while watching")
	}
	write(t, failedTagPath(s), "v8-old 1 0")
	clearFailure(s)
	if _, err := os.Stat(failedTagPath(s)); err != nil {
		t.Fatal("a failure record was cleared while watching")
	}

	prevCfg, prevPath := cfg, configPath
	configPath = filepath.Join(dir, "deploy-config.json")
	t.Cleanup(func() { cfg, configPath = prevCfg, prevPath })
	if err := Put(Config{}); err == nil {
		t.Fatal("Put saved the config while watching")
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatal("the config file was written while watching")
	}
	Load() // no file: seeds defaults in memory, must not write them
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatal("Load wrote the default config while watching")
	}

	prevMetrics := metricsFile
	metricsFile = filepath.Join(dir, "metrics.jsonl")
	t.Cleanup(func() { metricsFile = prevMetrics })
	appendMetric(PushMetric{Service: "svc", Run: 1})
	if _, err := os.Stat(metricsFile); !os.IsNotExist(err) {
		t.Fatal("a push metric was written while watching")
	}

	leaveWake(filepath.Join(dir, "wake"), "osama-salman99/svc")
	if _, err := os.Stat(filepath.Join(dir, "wake")); !os.IsNotExist(err) {
		t.Fatal("a build-runner wake file was left while watching")
	}

	for _, path := range []string{"/api/redeploy/svc", "/api/decommission/svc"} {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		if path == "/api/redeploy/svc" {
			HandleRedeploy(w, r)
		} else {
			HandleDecommission(w, r)
		}
		if w.Code != http.StatusConflict {
			t.Errorf("%s while watching answered %d, want 409", path, w.Code)
		}
	}
}

func TestTheConfigIsPickedUpWhenHealthSavesIt(t *testing.T) {
	watching(t)
	dir := t.TempDir()
	prevCfg, prevPath := cfg, configPath
	configPath = filepath.Join(dir, "deploy-config.json")
	t.Cleanup(func() { cfg, configPath = prevCfg, prevPath })

	write(t, configPath, `{"services":[{"name":"a"}]}`)
	Load()
	if len(Get().Services) != 1 {
		t.Fatalf("loaded %d services, want 1", len(Get().Services))
	}
	time.Sleep(10 * time.Millisecond)
	write(t, configPath, `{"services":[{"name":"a"},{"name":"b"}]}`)
	reloadIfChanged()
	if len(Get().Services) != 2 {
		t.Fatalf("after Health saved: %d services, want 2", len(Get().Services))
	}
	write(t, configPath, `{"services":[`)
	reloadIfChanged()
	if len(Get().Services) != 2 {
		t.Fatal("a half-written config replaced the good one in memory")
	}
}

func TestOnlyOneAppHoldsTheDeployLock(t *testing.T) {
	release, ok := hostLock(time.Second)
	if !ok {
		t.Fatal("could not take a free lock")
	}
	if _, ok := hostLock(300 * time.Millisecond); ok {
		t.Fatal("took the lock while it was held")
	}
	release()
	again, ok := hostLock(time.Second)
	if !ok {
		t.Fatal("could not take the lock after it was released")
	}
	again()
}
