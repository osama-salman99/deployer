package engine

import (
	"sync"
	"sync/atomic"
	"time"
)

// What every app runs and whether it answers. Asking systemd and every health address is
// slow next to reading a few files, so it is sampled in the background, every 15 s (5 s while a
// page follows it live) and right after each deploy and settings change, and pages read the
// last sample. Deploys never use it: verify asks the app itself.

const sampleEvery = 15 * time.Second

// While a page is open on the live view, an app going down or coming back shows within 5 s.
const sampleWatched = 5 * time.Second

var watched atomic.Bool

// SetWatched says whether a page is following the overview live.
func SetWatched(on bool) {
	watched.Store(on)
	if on {
		Sample()
	}
}

type probe struct {
	unit    string // systemd's word: active, inactive, failed, ...; "n/a" with no unit
	healthy bool
	latest  latestRel
	at      time.Time
}

var (
	sampleMu sync.RWMutex
	samples  = map[string]probe{}
	kick     = make(chan struct{}, 1)
)

// Sample asks for a fresh sample soon, without waiting for it.
func Sample() {
	select {
	case kick <- struct{}{}:
	default:
	}
}

// Sampler keeps the samples fresh, forever.
func Sampler() {
	for {
		sampleOnce()
		select {
		case <-kick:
			time.Sleep(300 * time.Millisecond) // let a burst of kicks settle into one sample
		case <-time.After(sampleInterval()):
		}
	}
}

func sampleInterval() time.Duration {
	if watched.Load() {
		return sampleWatched
	}
	return sampleEvery
}

func sampleOnce() {
	services := Get().Services
	var units []string
	for _, s := range services {
		if s.Unit != "" {
			units = append(units, s.Unit)
		}
	}
	states := unitStates(units) // one systemctl for all of them
	out := make(map[string]probe, len(services))
	var omu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range services {
		wg.Add(1)
		go func(s Service) {
			defer wg.Done()
			p := probe{unit: "n/a", at: time.Now(), latest: latestFor(s.Repo)}
			if s.Unit != "" {
				p.unit = states[s.Unit]
				if p.unit == "" {
					p.unit = "unknown"
				}
			}
			if s.HealthURL != "" {
				p.healthy = statusHealthy(s.HealthURL)
			}
			omu.Lock()
			out[s.Name] = p
			omu.Unlock()
		}(s)
	}
	wg.Wait()
	sampleMu.Lock()
	samples = out
	sampleMu.Unlock()
}

func sampled(name string) (probe, bool) {
	sampleMu.RLock()
	defer sampleMu.RUnlock()
	p, ok := samples[name]
	return p, ok
}

// ---------- Health's view: /state?status=1 ----------

// StatusRow is one app's line in /state?status=1. Health reads these fields by name.
type StatusRow struct {
	Name       string `json:"name"`
	Repo       string `json:"repo"`
	Tag        string `json:"tag"`
	Enabled    bool   `json:"enabled"`
	State      string `json:"state"`            // active / inactive / n/a
	Healthy    bool   `json:"healthy"`          // the health address answered
	HasHealth  bool   `json:"has_health"`       // there is one to ask
	DeployedAt string `json:"deployed_at"`      // RFC 3339, "" if never
	Latest     string `json:"latest"`           // newest published release
	UpToDate   bool   `json:"up_to_date"`       // running it
	LatestErr  string `json:"latest_err"`       // why the newest is unknown
	Deploying  bool   `json:"deploying"`        // being installed now
	DeployTag  string `json:"deploy_tag"`       // what is going in
	Failed     bool   `json:"failed"`           // the newest release failed (may still be retrying)
	FailedTag  string `json:"failed_tag"`       //
	FailedPerm bool   `json:"failed_permanent"` // its auto-retries are spent
	FailedTry  int    `json:"failed_attempts"`  // full cycles failed
	Held       string `json:"held"`             // paused at this release
	Copies     string `json:"copies"`           // always / ready / "" (can't)
	CopiesWhy  string `json:"copies_why,omitempty"`
}

// StatusRows is every app's row, from the last sample and the marks on disk.
func StatusRows() []StatusRow {
	services := Get().Services
	out := make([]StatusRow, 0, len(services))
	for _, s := range services {
		p, ok := sampled(s.Name)
		if !ok {
			p = probe{unit: "unknown", latest: latestFor(s.Repo)}
			if s.Unit == "" {
				p.unit = "n/a"
			}
		}
		tag := deployedTag(s)
		rec, hasFail := readFailure(s)
		onLatest := hasFail && rec.Tag == p.latest.Tag && rec.Tag != tag
		r := StatusRow{
			Name: s.Name, Repo: s.Repo, Tag: tag, Enabled: s.Enabled, State: p.unit,
			Healthy: p.healthy, HasHealth: s.HealthURL != "", DeployedAt: deployedAt(s),
			Latest: p.latest.Tag, UpToDate: tag != "" && p.latest.Tag != "" && tag == p.latest.Tag,
			LatestErr: p.latest.Err, FailedTag: rec.Tag, Failed: onLatest,
			FailedPerm: onLatest && rec.permanent(), FailedTry: rec.Attempts, Held: heldTag(s),
		}
		if st, ok := storedService(s.Name); ok {
			r.Copies, r.CopiesWhy = Copies(st)
		}
		// Read last, so a deploy that started meanwhile covers the readings above.
		if d, ok := Deploying(s.Name); ok {
			r.Deploying, r.DeployTag = true, d.Tag
		}
		out = append(out, r)
	}
	return out
}
