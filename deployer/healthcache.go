package deployer

import (
	"net"
	"net/url"
	"sync"
	"time"
)

// The page's app list asks every app's health address at once and answers when the slowest has answered. On the
// VPS each app answers in a few milliseconds, but the Launcher's address goes out through Cloudflare and back
// (60-85 ms), so every opening of Deploy waited on it. An address off the VPS is therefore asked in the
// background: its last answer is used for up to remoteHealthMaxAge (Health reads the list once a minute, which
// keeps it fresh), and a newer one is asked for once it is remoteHealthFresh old. Deploys never use this: verify()
// asks the address itself every time.
var (
	remoteHealthFresh  = 10 * time.Second
	remoteHealthMaxAge = 2 * time.Minute
	healthProbe        = httpOK // a var so tests can stand in for the network
)

type remoteHealth struct {
	ok     bool
	at     time.Time
	asking bool
}

var (
	remoteMu  sync.Mutex
	remoteAns = map[string]*remoteHealth{}
)

// statusHealthy says whether a service's health address answers, for the status list (not for deploys).
func statusHealthy(u string) bool {
	if isLocalURL(u) {
		return healthProbe(u)
	}
	remoteMu.Lock()
	a := remoteAns[u]
	if a != nil && time.Since(a.at) < remoteHealthMaxAge {
		ok := a.ok
		if time.Since(a.at) >= remoteHealthFresh && !a.asking {
			a.asking = true
			go askRemote(u)
		}
		remoteMu.Unlock()
		return ok
	}
	remoteMu.Unlock()
	return askRemote(u)
}

// askRemote asks the address now and remembers the answer.
func askRemote(u string) bool {
	ok := healthProbe(u)
	remoteMu.Lock()
	remoteAns[u] = &remoteHealth{ok: ok, at: time.Now()}
	remoteMu.Unlock()
	return ok
}

// isLocalURL is true for an address on the VPS itself (localhost or a loopback IP).
func isLocalURL(u string) bool {
	p, err := url.Parse(u)
	if err != nil {
		return false
	}
	h := p.Hostname()
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
