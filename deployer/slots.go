package deployer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Zero-downtime deploys. A service with Slots set runs as one of two copies of a
// systemd template unit, "<name>@a" on its usual ports and "<name>@b" on the same
// ports plus slotOffset. A deploy starts the new release in the copy that is not
// serving, waits for it to be healthy, points Caddy at it, and only then stops
// the old copy, which finishes the requests it already has. A release that never
// comes up is simply never switched to: the old copy serves throughout.
//
// The config names the template ("media-app@.service") and slot a's addresses;
// Get hands everyone else the copy that is serving now, so the dashboard, the
// watchdog and the health checks all follow the switch without knowing about it.

// slotOffset is how far slot b's ports sit from slot a's. Services are spaced 10
// ports apart, so +5 never lands on a neighbour.
const slotOffset = 5

// Where the deployer keeps each slotted service's Caddy upstream. The Caddyfile
// imports "slots/<name>.caddy" inside every reverse_proxy or forward_auth block
// that reaches the service, so one file moves them all (the login service is
// reached both ways). That import stays the same: it has Caddy read the serving
// copy's port from "slots/<name>.port" on every request, so a switch is a single
// file write and Caddy is not reloaded for it. A reload restarts Caddy's servers,
// and a TLS handshake caught in that moment fails on any site, not only the one
// switching (one did during an 11-app deploy).
var slotsDir = "/etc/caddy/slots"

// How long the old copy keeps its port after Caddy has moved on, so requests
// Caddy sent it just before the switch are not cut off; Spring's own graceful
// shutdown then waits for whatever is still running.
var drainWait = 2 * time.Second

// Stubbed in tests: a real systemctl, and a Caddy reload that keeps the running
// config when the new one does not load.
var (
	systemctl = func(timeout time.Duration, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	reloadCaddy = func() error { return systemctl(30*time.Second, "reload", "caddy") }
	handover    = askHandover
)

var handoverClient = &http.Client{Timeout: 10 * time.Second}

// handoverURL is a copy's handover endpoint, beside its health check on the
// management port: .../actuator/health becomes .../actuator/handover.
func handoverURL(s Service) string {
	return strings.TrimSuffix(s.HealthURL, "/health") + "/handover"
}

// askHandover tells one copy to "release" the house or "take" it, and waits until it has.
func askHandover(s Service, action string) error {
	resp, err := handoverClient.Post(handoverURL(s), "application/json",
		strings.NewReader(`{"action":"`+action+`"}`))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", action, resp.StatusCode)
	}
	return nil
}

func activeSlotPath(s Service) string { return filepath.Join(stateDir(s), ".active-slot") }

// activeSlot is the copy serving now. With no record yet it is a.
func activeSlot(s Service) string {
	b, _ := os.ReadFile(activeSlotPath(s))
	if strings.TrimSpace(string(b)) == "b" {
		return "b"
	}
	return "a"
}

func otherSlot(slot string) string {
	if slot == "a" {
		return "b"
	}
	return "a"
}

// slotUnit turns the template, or either copy's unit, into the named copy's unit.
func slotUnit(unit, slot string) string {
	prefix, _, _ := strings.Cut(unit, "@")
	return prefix + "@" + slot + ".service"
}

// slotJar is the jar a copy runs, one per copy so the old one is never touched.
func slotJar(s Service, slot string) string {
	ext := filepath.Ext(s.Target)
	return strings.TrimSuffix(s.Target, ext) + "-" + slot + ext
}

// shiftPort moves the port of a host:port or a URL for the given copy.
func shiftPort(addr, slot string) string {
	if slot != "b" || addr == "" {
		return addr
	}
	if u, err := url.Parse(addr); err == nil && u.Host != "" {
		u.Host = shiftPort(u.Host, slot)
		return u.String()
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	p, err := strconv.Atoi(port)
	if err != nil {
		return addr
	}
	return net.JoinHostPort(host, strconv.Itoa(p+slotOffset))
}

// withSlot is the service as one of its copies: that copy's unit and addresses.
func withSlot(s Service, slot string) Service {
	s.Unit = slotUnit(s.Unit, slot)
	s.HealthURL = shiftPort(s.HealthURL, slot)
	s.Upstream = shiftPort(s.Upstream, slot)
	return s
}

// live resolves a slotted service to the copy serving now; others pass through.
func live(s Service) Service {
	if !s.Slots {
		return s
	}
	return withSlot(s, activeSlot(s))
}

// importBody is a service's Caddy import: the serving copy's port, looked up on
// every request.
func importBody(s Service) string {
	host, _, _ := net.SplitHostPort(s.Upstream)
	return fmt.Sprintf("# Written by the vps-health deployer: %s is served by the copy whose port is in %s.port,\n"+
		"# read on every request, so switching copies needs no Caddy reload. Edits are overwritten.\n"+
		"dynamic a %s {file.%s} {\n\tversions ipv4\n}\n",
		s.Name, s.Name, host, filepath.Join(slotsDir, s.Name+".port"))
}

func writeAtomic(p, body string) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// writePort points Caddy at one copy, from its next request on.
func writePort(s Service, slot string) error {
	if err := os.MkdirAll(slotsDir, 0o755); err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(shiftPort(s.Upstream, slot))
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(slotsDir, s.Name+".port"), port+"\n")
}

// ensureImport writes the service's import when it is missing or out of date (a
// service new to two copies) and reloads Caddy for it, the only reload a switch
// can cause. A refused reload puts the old import back: Caddy kept the config it
// was running, and the file must say the same, or the next switch would skip the
// reload and never reach Caddy.
func ensureImport(s Service) error {
	p := filepath.Join(slotsDir, s.Name+".caddy")
	prev, readErr := os.ReadFile(p)
	if readErr == nil && string(prev) == importBody(s) {
		return nil
	}
	if err := os.MkdirAll(slotsDir, 0o755); err != nil {
		return err
	}
	if err := writeAtomic(p, importBody(s)); err != nil {
		return err
	}
	if err := reloadCaddy(); err != nil {
		if readErr == nil {
			err = errors.Join(err, writeAtomic(p, string(prev)))
		} else {
			err = errors.Join(err, os.Remove(p))
		}
		return err
	}
	return nil
}

// switchSlots installs tmp into the copy that is not serving, brings it up, moves
// traffic to it and stops the old one. Until Caddy has switched, a failure only
// ever stops the new copy: the old one is never touched before that point.
func switchSlots(s Service, tmp, tag string) error {
	// Work from the saved settings: s may already be resolved to copy b, and its
	// addresses shifted again would point nowhere.
	if b, ok := storedService(s.Name); ok {
		s = b
	}
	old := activeSlot(s)
	next := otherSlot(old)
	n := withSlot(s, next)

	jar := slotJar(s, next)
	if err := copyFile(tmp, jar+".new", artifactMode(s)); err != nil {
		os.Remove(jar + ".new")
		return fmt.Errorf("install: %w", err)
	}
	if err := os.Rename(jar+".new", jar); err != nil {
		return fmt.Errorf("install: %w", err)
	}

	abandon := func(why string, err error) error {
		if serr := systemctl(90*time.Second, "stop", n.Unit); serr != nil {
			log.Printf("deployer: %s: could not stop the unused copy %s: %v", s.Name, next, serr)
		}
		log.Printf("deployer: %s %s %s — copy %s still serving", s.Name, tag, why, old)
		return fmt.Errorf("%s: %w", why, err)
	}

	// restart, not start: a copy left running by an earlier attempt must load this jar.
	if err := systemctl(30*time.Second, "restart", n.Unit); err != nil {
		return abandon("start failed", err)
	}
	if err := verify(n, tag); err != nil {
		return abandon("unhealthy", err)
	}

	// The old copy lets go before the new one takes over, so the two never act at
	// once. Until Caddy has switched, any failure hands it back. Should that fail
	// too, the old copy takes it back itself once the new one has stopped.
	o := withSlot(s, old)
	handBack := func() {
		if !s.Handover {
			return
		}
		if err := handover(n, "release"); err != nil {
			log.Printf("deployer: %s: copy %s did not let go: %v", s.Name, next, err)
		}
		if err := handover(o, "take"); err != nil {
			log.Printf("deployer: %s: copy %s did not take back over: %v", s.Name, old, err)
		}
	}
	if s.Handover {
		if err := handover(o, "release"); err != nil {
			// A copy that does not answer cannot be acting either; the new one goes ahead.
			log.Printf("deployer: %s: copy %s did not let go (%v); handing over anyway", s.Name, old, err)
		}
		if err := handover(n, "take"); err != nil {
			handBack()
			return abandon("handover", err)
		}
	}

	if err := writePort(s, next); err != nil {
		handBack()
		return abandon("caddy upstream", err)
	}
	if err := ensureImport(s); err != nil {
		// Caddy kept its running config, so it still points at the old copy;
		// put the port back to match before giving up.
		if werr := writePort(s, old); werr != nil {
			log.Printf("deployer: %s: could not restore the caddy upstream: %v", s.Name, werr)
		}
		handBack()
		return abandon("caddy reload", err)
	}

	// Switched. From here on the new copy is the service, so record that first:
	// the watchdog and the dashboard follow the record, and must never see the
	// old copy stopping as an outage.
	if err := os.WriteFile(activeSlotPath(s), []byte(next), 0o644); err != nil {
		log.Printf("deployer: %s: could not record copy %s as serving: %v", s.Name, next, err)
	}
	// Only the serving copy starts at boot.
	if err := systemctl(30*time.Second, "enable", n.Unit); err != nil {
		log.Printf("deployer: %s: %v", s.Name, err)
	}
	oldUnit := slotUnit(s.Unit, old)
	if err := systemctl(30*time.Second, "disable", oldUnit); err != nil {
		log.Printf("deployer: %s: %v", s.Name, err)
	}
	time.Sleep(drainWait)
	if err := systemctl(90*time.Second, "stop", oldUnit); err != nil {
		log.Printf("deployer: %s: could not stop the old copy %s: %v", s.Name, old, err)
	}
	log.Printf("deployer: %s %s now served by copy %s", s.Name, tag, next)
	return nil
}

// storedService is a service as saved, before live resolves it to a copy.
func storedService(name string) (Service, bool) {
	mu.RLock()
	defer mu.RUnlock()
	for _, s := range cfg.Services {
		if s.Name == name {
			return s, true
		}
	}
	return Service{}, false
}
