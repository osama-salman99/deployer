package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// Every test but the ones about watching runs as the app in charge, with the cross-app
// lock and the run record in a temporary folder, and the queue's worker running.
func TestMain(m *testing.M) {
	active = func() bool { return true }
	dir, _ := os.MkdirTemp("", "deploy-test")
	lockPath = filepath.Join(dir, "lock")
	runsFile = filepath.Join(dir, "runs.jsonl")
	go Work()
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
