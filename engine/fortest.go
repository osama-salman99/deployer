package engine

import "path/filepath"

// ForTest is for other packages' tests: it puts every file Deploy writes under dir, makes
// this app the one in charge (or not), and returns what puts it all back.
func ForTest(dir string, inCharge bool) (restore func()) {
	prevCfg, prevPath, prevActive := Stored(), configPath, active
	prevRuns, prevMetrics, prevLock, prevSave := runsFile, metricsFile, lockPath, OnSave
	configPath = filepath.Join(dir, "deploy-config.json")
	runsFile = filepath.Join(dir, "runs.jsonl")
	metricsFile = filepath.Join(dir, "metrics.jsonl")
	lockPath = filepath.Join(dir, "lock")
	active = func() bool { return inCharge }
	OnSave = nil
	return func() {
		mu.Lock()
		cfg = prevCfg
		mu.Unlock()
		configPath, active, runsFile, metricsFile, lockPath, OnSave = prevPath, prevActive, prevRuns, prevMetrics, prevLock, prevSave
	}
}

// SetConfigForTest replaces the config in memory and on disk.
func SetConfigForTest(c Config) error { return Put(c) }
