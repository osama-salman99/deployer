package deployer

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---------- who deploys: Deploy or Health ----------
//
// The deployer used to live inside Health. While it moves out, both apps run the same
// code side by side, and one small file on the VPS says which of them is in charge:
// "deploy" or "health" (missing or anything else means Health, the old way). It is
// read at every decision, so flipping it hands over at once, with no restart, and
// flipping it back undoes that just as fast.
//
// The one not in charge only watches: it reads the config, the releases and the
// builds as usual, and writes a line to its log for every deploy it would have done
// ("observe: ..."), so the two can be compared before the switch. It writes nothing
// on the VPS and sends no alerts.

// switchPath is a var only so tests can point it elsewhere.
var switchPath = "/etc/osmosis/deployer"

// Me is the name this app goes by in the switch file.
const Me = "deploy"

// InCharge names the app that deploys right now.
func InCharge() string {
	b, err := os.ReadFile(switchPath)
	if err == nil && strings.TrimSpace(string(b)) == "deploy" {
		return "deploy"
	}
	return "health"
}

// active reports whether this app deploys right now. A var so tests can say yes.
var active = func() bool { return InCharge() == Me }

// Active is active for main and the pages.
func Active() bool { return active() }

// errWatching is what a change is refused with while the other app is in charge.
var errWatching = errors.New("Health is deploying right now; Deploy is only watching")

func observe(format string, args ...any) {
	log.Printf("observe: "+format, args...)
}

// ---------- one deploy at a time across both apps ----------

// lockPath is the lock both apps take around a deploy, so the two can never install
// at once even in the moment the switch flips. A var so tests can move it.
var lockPath = "/run/osmosis-deploy.lock"

// hostLock takes the cross-app deploy lock, waiting up to max for it. It returns the
// release function, or false if the wait ran out. Failing to open the lock file at all
// is logged and does not stop the deploy: the in-process gate still holds.
func hostLock(max time.Duration) (func(), bool) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		log.Printf("deployer: cannot open the deploy lock %s: %v", lockPath, err)
		return func() {}, true
	}
	deadline := time.Now().Add(max)
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// ---------- picking up the config when someone else changed it ----------

// loadedStamp is the size and time of the config file as last read or written here.
var loadedStamp string

func stampOf(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return ""
	}
	return fi.ModTime().UTC().Format(time.RFC3339Nano) + " " + strconv.FormatInt(fi.Size(), 10)
}

// WatchConfig re-reads the config whenever the file on disk changes under us: while
// Health is in charge it is Health that saves it, and the moment the switch flips this
// app must already hold what Health last wrote. A read is never saved back.
func WatchConfig(every time.Duration) {
	for range time.Tick(every) {
		reloadIfChanged()
	}
}

func reloadIfChanged() {
	mu.RLock()
	same := stampOf(configPath) == loadedStamp
	mu.RUnlock()
	if same {
		return
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		log.Printf("deployer: the config changed on disk but does not parse (%v); keeping the one in memory", err)
		return
	}
	mu.Lock()
	cfg = c
	backfillLocked()
	loadedStamp = stampOf(configPath)
	mu.Unlock()
	log.Printf("deployer: picked up the config from disk (%d services)", len(c.Services))
}
