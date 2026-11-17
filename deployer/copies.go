package deployer

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// Zero-downtime deploys are the default: a new app is set up as two copies of a
// systemd template unit (see slots.go), and the switch starts on. These say which
// apps can have it, and refuse turning it on where the second copy does not exist,
// since every deploy of such an app would then fail to start a copy that is not there.

// unitDir is where systemd's unit files live; tests point it elsewhere.
var unitDir = "/etc/systemd/system"

// oneCopy is the apps that can only ever run as one copy, and why.
var oneCopy = map[string]string{
	"deploy":             "It runs every deploy, so it can't swap itself out mid-deploy",
	"session-controller": "It holds your live Claude sessions, which a second copy can't share",
}

// Copies says whether s can deploy with no downtime: "always" (its files swap in
// one step, nothing restarts), "ready" (a second copy is set up), or "" with why not.
func Copies(s Service) (state, why string) {
	if s.Kind == KindTarball {
		return "always", ""
	}
	if w, ok := oneCopy[s.Name]; ok || s.Unit == selfUnit {
		if !ok {
			w = oneCopy["deploy"]
		}
		return "", w
	}
	if s.Unit != "" {
		if _, err := os.Stat(filepath.Join(unitDir, slotUnit(s.Unit, ""))); err == nil {
			return "ready", ""
		}
	}
	return "", "No second copy is set up for it on the VPS yet"
}

// checkCopies refuses a config that turns zero-downtime deploys on for an app that
// cannot have them, or leaves out the address its first copy serves on. An app
// that was already on is left alone, so an old setting never blocks other changes.
// A static site needs no switch at all, so its flag is simply dropped.
func checkCopies(prev, next *Config) error {
	was := map[string]bool{}
	for _, s := range prev.Services {
		was[s.Name] = s.Slots
	}
	for i := range next.Services {
		s := &next.Services[i]
		if !s.Slots {
			continue
		}
		if s.Kind == KindTarball {
			s.Slots, s.Handover, s.Upstream = false, false, ""
			continue
		}
		if was[s.Name] {
			continue
		}
		if st, why := Copies(*s); st != "ready" {
			return fmt.Errorf("%s can't have zero-downtime deploys: %s", s.Name, why)
		}
		if _, _, err := net.SplitHostPort(s.Upstream); err != nil {
			return fmt.Errorf("%s needs the address its first copy serves on, like 127.0.0.1:8310", s.Name)
		}
	}
	return nil
}
