package deployer

import (
	"context"
	"log"
	"os/exec"
	"strings"
	"time"
)

// buildUnit is the CI build-failure watchdog: a separate unit that reproduces a
// broken master build and pushes a fix. The config page's toggle switches it.
const buildUnit = "build-watchdog.service"

// SetBuildWatchdog makes the unit match the toggle on the config page. While Health
// is in charge it is Health that keeps the unit in line, so this only says what it
// would do.
func SetBuildWatchdog(enabled bool) {
	if enabled == buildWatchdogRunning() {
		return
	}
	verb := "disable"
	if enabled {
		verb = "enable"
	}
	if !active() {
		observe("would %s %s", verb, buildUnit)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// --now also starts/stops it, so the toggle takes effect at once.
	out, err := exec.CommandContext(ctx, "systemctl", verb, "--now", buildUnit).CombinedOutput()
	if err != nil {
		log.Printf("deployer: could not %s %s: %v: %s", verb, buildUnit, err, strings.TrimSpace(string(out)))
		return
	}
	log.Printf("deployer: %sd %s", verb, buildUnit)
}

func buildWatchdogRunning() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemctl", "is-active", buildUnit).Output()
	return strings.TrimSpace(string(out)) == "active"
}
