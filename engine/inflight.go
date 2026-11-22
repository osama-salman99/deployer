package engine

import (
	"sync"
	"time"
)

// A deploy stops the app, swaps its file and starts it again, so for a few seconds systemd
// reports exactly what a crash reports. Health's alarm and watchdog tell the two apart by
// this: every running deploy publishes itself here (and in /state) for its whole length,
// retries and rollbacks included.
type InFlight struct {
	Tag   string    `json:"tag"`
	Since time.Time `json:"since"`
}

// A deploy that never finishes must not mute an app forever.
const inFlightTTL = 10 * time.Minute

var (
	inFlightMu sync.RWMutex
	inFlight   = map[string]InFlight{}
)

// Deploying is the deploy running for an app, if any.
func Deploying(name string) (InFlight, bool) {
	inFlightMu.RLock()
	defer inFlightMu.RUnlock()
	d, ok := inFlight[name]
	if !ok || time.Since(d.Since) > inFlightTTL {
		return InFlight{}, false
	}
	return d, true
}

// DeployingAll is every deploy running now, by app name.
func DeployingAll() map[string]InFlight {
	inFlightMu.RLock()
	defer inFlightMu.RUnlock()
	out := make(map[string]InFlight, len(inFlight))
	for name, d := range inFlight {
		if time.Since(d.Since) <= inFlightTTL {
			out[name] = d
		}
	}
	return out
}

// beginDeploy is called before every attempt, so a long run of retries never outlives the TTL.
func beginDeploy(name, tag string) {
	inFlightMu.Lock()
	defer inFlightMu.Unlock()
	inFlight[name] = InFlight{Tag: tag, Since: time.Now()}
}

func endDeploy(name string) {
	inFlightMu.Lock()
	defer inFlightMu.Unlock()
	delete(inFlight, name)
}
