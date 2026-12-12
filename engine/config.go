// Package engine is everything Deploy does besides serving pages: it keeps the list of apps,
// watches their builds on GitHub, queues each new release, installs it on this VPS, checks it
// comes up, and puts the previous version back when it does not.
//
// The files split by concern:
//   - config.go, marks.go: the apps and what is recorded on disk about each one
//   - github.go, ghlimit.go: GitHub, within its hourly request limit
//   - artifact.go, checksum.go, localartifact.go: getting a release's file and proving it is the right one
//   - install.go, slots.go, verify.go, selfcheck.go: putting it in place, starting it, checking it
//   - queue.go, deploy.go, runs.go, poller.go: what deploys when, one at a time, and the record of each
//   - status.go: what every app is running and whether it answers, sampled in the background
//   - builds.go, pipeline.go, metrics.go, week.go: pushes on their way, and the history of finished ones
//   - rollback.go, decommission.go, mode.go, copies.go: the rest
package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/osama-salman99/deployer/site"
)

// DataDir holds Deploy's own files: its config, its records and its binary. DEPLOY_DIR
// overrides the usual /opt/deploy.
var DataDir = envOr("DEPLOY_DIR", "/opt/deploy")

func envOr(k, dflt string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return dflt
}

// SelfRepo is the GitHub repo Deploy itself is released from (owner/name), set by main.
// The landing page's repo is taken to sit beside it.
var SelfRepo = ""

// configPath is a var only so tests can point it at a temp file. Health and the build
// runner's dispatcher read this file too, so its fields never change name.
var configPath = DataDir + "/deploy-config.json"

// How an app's release file is installed.
const (
	KindJar     = "jar"     // replace a file, restart the unit
	KindBinary  = "binary"  // the same, but the file is an executable
	KindTarball = "tarball" // unpack into a directory (the static site)
)

// Service is one app Deploy installs.
type Service struct {
	Name         string `json:"name"`
	Repo         string `json:"repo"`            // owner/name on GitHub
	Unit         string `json:"unit"`            // systemd unit; empty = nothing to restart
	Kind         string `json:"kind"`            // jar, binary or tarball
	Target       string `json:"target"`          // the file it runs, or the directory a tarball unpacks into
	AssetPattern string `json:"asset_pattern"`   // regex matched against the release's file names
	HealthURL    string `json:"health_url"`      // asked after a start; must answer below 500
	PublicURL    string `json:"public_url"`      // where a person opens it
	Label        string `json:"label,omitempty"` // the name the page shows; empty: made from Name
	// HealthWaitSec is how long the app gets to answer after a start before the deploy
	// calls it dead and puts the old version back. 0 = healthWait.
	HealthWaitSec int  `json:"health_wait_sec"`
	Enabled       bool `json:"enabled"`
	// Slots deploys with no downtime: two copies of a template unit, switched in Caddy once
	// the new one answers (slots.go). Upstream is copy a's address.
	Slots    bool   `json:"slots,omitempty"`
	Upstream string `json:"upstream,omitempty"`
	// Handover is for an app whose two copies must never act at once (say, only one may
	// talk to a device); the old copy lets go before the new one takes over.
	Handover bool `json:"handover,omitempty"`
}

// Config is the whole file.
type Config struct {
	GitHubToken     string    `json:"github_token"`
	WebhookSecret   string    `json:"webhook_secret"`
	WatchdogEnabled bool      `json:"watchdog_enabled"`
	Services        []Service `json:"services"`
}

const healthWait = 60 * time.Second

// healthWaitFor is how long s gets to answer after a start.
func healthWaitFor(s Service) time.Duration {
	if s.HealthWaitSec > 0 {
		return time.Duration(s.HealthWaitSec) * time.Second
	}
	return healthWait
}

var (
	mu  sync.RWMutex
	cfg Config
	// loadedStamp is the size and time of the file as last read or written here.
	loadedStamp string
)

// OnSave runs after the config changed, outside the lock (it may shell out).
var OnSave func(Config)

// Load reads the config, seeding defaults on a first run. A file that does not parse is
// kept as .corrupt (never overwritten: it holds the token and every app), an urgent alert
// goes out, and Deploy runs on defaults so it can still be reached.
func Load() {
	mu.Lock()
	defer mu.Unlock()
	data, err := os.ReadFile(configPath)
	if err != nil {
		log.Printf("deployer: no config at %s, seeding defaults", configPath)
		cfg = defaultConfig()
		saveLocked()
		return
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Printf("deployer: config at %s is corrupt (%v) — preserving as .corrupt, running with defaults", configPath, err)
		if active() {
			if rerr := os.Rename(configPath, configPath+".corrupt"); rerr != nil {
				log.Printf("deployer: could not preserve corrupt config: %v", rerr)
			}
		}
		notify("Deploy config corrupt",
			fmt.Sprintf("%s failed to parse (%v); preserved as .corrupt and running with DEFAULTS "+
				"(token/secret blank) — restore it by hand", configPath, err),
			"config", "urgent")
		cfg = defaultConfig()
		saveLocked()
		return
	}
	loadedStamp = stampOf(configPath)
	if backfillLocked() {
		log.Print("deployer: filled in missing public URLs")
		saveLocked()
	}
	log.Printf("deployer: loaded %d services", len(cfg.Services))
}

// Get is a copy of the config, each two-copy app resolved to the copy serving now.
func Get() Config {
	mu.RLock()
	defer mu.RUnlock()
	c := cfg
	c.Services = make([]Service, len(cfg.Services))
	for i, s := range cfg.Services {
		c.Services[i] = live(s)
	}
	return c
}

// Stored is the config as saved: what an editor sends back must be the template, not
// whichever copy happened to be serving.
func Stored() Config {
	mu.RLock()
	defer mu.RUnlock()
	c := cfg
	c.Services = append([]Service(nil), cfg.Services...)
	return c
}

// Put replaces the config and saves it. If it cannot be written the previous one stays in
// effect, so what runs always matches what is saved.
func Put(c Config) error {
	mu.Lock()
	prev := cfg
	cfg = c
	if err := saveLocked(); err != nil {
		cfg = prev
		mu.Unlock()
		return err
	}
	mu.Unlock()
	if OnSave != nil {
		OnSave(c)
	}
	Sample()
	return nil
}

// saveLocked writes the file whole: a temp file in the same folder, synced, renamed over
// it, so a crash mid-write never leaves half a config. 0600: it holds the token and secret.
func saveLocked() error {
	if !active() {
		return ErrWatching
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		return err
	}
	tmp := configPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, configPath)
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	loadedStamp = stampOf(configPath)
	return nil
}

// selfUnit is the systemd unit Deploy itself runs as.
const selfUnit = "deploy.service"

// selfAssetPattern picks the release file built for the processor this VPS has: Deploy
// installs itself, and a binary the VPS cannot run would take the deployer down with it.
func selfAssetPattern() string { return `^deploy-linux-` + runtime.GOARCH + `$` }

func defaultConfig() Config {
	owner := ""
	if i := strings.Index(SelfRepo, "/"); i > 0 {
		owner = SelfRepo[:i+1]
	}
	return Config{
		WatchdogEnabled: true,
		Services: []Service{
			{Name: "deploy", Repo: SelfRepo, Unit: selfUnit,
				Kind: KindBinary, Target: DataDir + "/deploy", AssetPattern: selfAssetPattern(),
				HealthURL: "http://127.0.0.1:8202/version", PublicURL: site.URL("deploy", ""), Enabled: true},
			{Name: "osmosis-index", Repo: owner + "osmosis-index", Unit: "",
				Kind: KindTarball, Target: "/var/www/osmosis", AssetPattern: `\.tar\.gz$`,
				HealthURL: site.URL("", "/version.json"), PublicURL: site.URL("", ""), Label: "Launcher", Enabled: true},
		},
	}
}

// backfillLocked fills in fields added after a config was written, from the defaults.
func backfillLocked() bool {
	changed := false
	for i, s := range cfg.Services {
		for _, d := range defaultConfig().Services {
			if d.Name != s.Name {
				continue
			}
			if s.PublicURL == "" && d.PublicURL != "" {
				cfg.Services[i].PublicURL, changed = d.PublicURL, true
			}
			if s.HealthWaitSec == 0 && d.HealthWaitSec != 0 {
				cfg.Services[i].HealthWaitSec, changed = d.HealthWaitSec, true
			}
		}
	}
	return changed
}

// Find is an app by name, resolved to its serving copy.
func Find(name string) (Service, bool) {
	mu.RLock()
	defer mu.RUnlock()
	for _, s := range cfg.Services {
		if s.Name == name {
			return live(s), true
		}
	}
	return Service{}, false
}

func findByRepo(repo string) (Service, bool) {
	mu.RLock()
	defer mu.RUnlock()
	for _, s := range cfg.Services {
		if strings.EqualFold(s.Repo, repo) {
			return live(s), true
		}
	}
	return Service{}, false
}

// storedService is an app as saved, before live resolves it to a copy.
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

// ---------- editing from the page ----------

// SecretMask stands in for a saved token or secret in what the page receives.
const SecretMask = "(saved, hidden)"

// Settings is the part of the config that is not one app.
type Settings struct {
	GitHubToken     string `json:"github_token"`
	WebhookSecret   string `json:"webhook_secret"`
	WatchdogEnabled bool   `json:"watchdog_enabled"`
}

// MaskedSettings is Settings with any saved secret replaced by SecretMask.
func MaskedSettings() Settings {
	c := Stored()
	st := Settings{WatchdogEnabled: c.WatchdogEnabled}
	if c.GitHubToken != "" {
		st.GitHubToken = SecretMask
	}
	if c.WebhookSecret != "" {
		st.WebhookSecret = SecretMask
	}
	return st
}

// PutSettings saves new settings. A field still holding SecretMask keeps the saved
// secret; an emptied one clears it.
func PutSettings(st Settings) error {
	c := Stored()
	if st.GitHubToken != SecretMask {
		c.GitHubToken = strings.TrimSpace(st.GitHubToken)
	}
	if st.WebhookSecret != SecretMask {
		c.WebhookSecret = strings.TrimSpace(st.WebhookSecret)
	}
	c.WatchdogEnabled = st.WatchdogEnabled
	if err := Put(c); err != nil {
		return err
	}
	log.Printf("deployer: settings updated")
	return nil
}

// ErrBadInput marks a refusal the page should show as it is (a 400, not a 500).
var ErrBadInput = errors.New("bad input")

func badInput(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadInput, fmt.Sprintf(format, a...))
}

// Every one of these ends up in a file another program reads (Caddy's import, systemd's unit
// name, a path on disk), so each is held to the shape it needs: a newline or a brace in a name
// would otherwise land in Caddy's config.
var (
	serviceName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	repoName    = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	unitName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*@?\.service$`)
)

// dotSegment: a repo whose owner or name is "." or "..", which GitHub never allows and
// which would step out of the folders the repo name is put into.
func dotSegment(repo string) bool {
	for _, part := range strings.Split(repo, "/") {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

// installRoots are where Deploy may put an app: its own folder under one of these,
// never the folder itself or anywhere else on the system (Deploy installs as root).
var installRoots = []string{"/opt/", "/var/www/"}

// installRoot: target (already clean and absolute) sits in a folder of its own under an install root.
func installRoot(target string) bool {
	for _, root := range installRoots {
		if rest, ok := strings.CutPrefix(target, root); ok && rest != "" {
			return true
		}
	}
	return false
}

func hasControl(v string) bool {
	return strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f || r == ' ' }) >= 0
}

// webAddress: an absolute http(s) address with a host; empty passes unless required.
func webAddress(v string, required bool) bool {
	if v == "" {
		return !required
	}
	if hasControl(v) {
		return false
	}
	u, err := url.Parse(v)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

// localUpstream: a copy listens on this machine only, host:port with a number for the port.
func localUpstream(v string) bool {
	host, port, err := net.SplitHostPort(v)
	if err != nil || (host != "127.0.0.1" && host != "localhost") {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n < 65536
}

// checkService says what is wrong with an app's settings, in a sentence for the page.
func checkService(s Service) error {
	switch {
	case !serviceName.MatchString(s.Name):
		return badInput("The name needs letters and dashes only")
	case !repoName.MatchString(s.Repo) || dotSegment(s.Repo):
		return badInput("The repo looks like owner/name")
	case s.Unit != "" && !unitName.MatchString(s.Unit):
		return badInput("The unit looks like name.service or name@.service")
	case s.Kind != KindJar && s.Kind != KindBinary && s.Kind != KindTarball:
		return badInput("The kind is jar, binary or tarball")
	case !filepath.IsAbs(s.Target) || filepath.Clean(s.Target) != s.Target || hasControl(s.Target):
		return badInput("The install path must start with / and have no .. in it")
	case !installRoot(s.Target):
		return badInput("The install path must be inside /opt/<app> or /var/www/<site>")
	case !webAddress(s.HealthURL, false):
		return badInput("The health check address must be an http or https address")
	case !webAddress(s.PublicURL, false):
		return badInput("The public address must be an http or https address")
	case s.Upstream != "" && !localUpstream(s.Upstream):
		return badInput("The copy address looks like 127.0.0.1:port")
	case s.AssetPattern == "":
		return badInput("Say which release file to install")
	case s.HealthWaitSec < 0 || s.HealthWaitSec > 900:
		return badInput("The wait is 0 to 900 seconds")
	}
	if _, err := compileAsset(s.AssetPattern); err != nil {
		return badInput("The release file pattern does not read: %v", err)
	}
	return nil
}

// PutService replaces one app's settings (its name stays).
func PutService(name string, s Service) error {
	s.Name = name
	if err := checkService(s); err != nil {
		return err
	}
	c := Stored()
	prev := Stored()
	found := false
	for i := range c.Services {
		if c.Services[i].Name == name {
			c.Services[i], found = s, true
		}
	}
	if !found {
		return fmt.Errorf("%w: no app called %s", ErrUnknown, name)
	}
	if err := checkCopies(&prev, &c); err != nil {
		return badInput("%s", err.Error())
	}
	if err := Put(c); err != nil {
		return err
	}
	log.Printf("deployer: %s settings updated", name)
	return nil
}

// AddService adds a new app.
func AddService(s Service) error {
	if err := checkService(s); err != nil {
		return err
	}
	c := Stored()
	prev := Stored()
	for _, x := range c.Services {
		if x.Name == s.Name {
			return badInput("There is already an app called %s", s.Name)
		}
	}
	c.Services = append(c.Services, s)
	if err := checkCopies(&prev, &c); err != nil {
		return badInput("%s", err.Error())
	}
	if err := Put(c); err != nil {
		return err
	}
	log.Printf("deployer: added %s", s.Name)
	return nil
}

// ErrUnknown is an app or queued deploy that does not exist (a 404).
var ErrUnknown = errors.New("unknown")

// ---------- picking up a config someone else saved ----------

func stampOf(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return ""
	}
	return fi.ModTime().UTC().Format(time.RFC3339Nano) + " " + fmt.Sprint(fi.Size())
}

// WatchConfig re-reads the file whenever it changes on disk: while Health is in charge it
// is Health that saves it, and the moment the switch flips this app must already hold what
// Health last wrote. A read is never saved back.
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
	Sample()
}
