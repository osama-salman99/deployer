package deployer

import (
	"os"
	"path/filepath"
	"testing"
)

// Every test but the ones about watching runs as the app in charge, with the
// cross-app lock in a temporary folder.
func TestMain(m *testing.M) {
	active = func() bool { return true }
	dir, _ := os.MkdirTemp("", "deploy-lock")
	lockPath = filepath.Join(dir, "lock")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
