// Deploy ships every app on the server: a GitHub release in, installed and checked on this
// server, the previous version put back when it does not come up. The work is in package
// engine, the site in package web; this file only starts them.
package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/osama-salman99/deployer/authz"
	"github.com/osama-salman99/deployer/engine"
	"github.com/osama-salman99/deployer/ntfy"
	"github.com/osama-salman99/deployer/web"
)

//go:embed static
var staticFS embed.FS

// version and repo are set at link time (-ldflags "-X main.version=v<n> -X main.repo=<owner/name>");
// repo is the GitHub repo Deploy itself is released from (DEPLOY_REPO overrides it).
var (
	version = "dev"
	repo    = ""
)

const (
	siteAddr  = "127.0.0.1:8202" // Caddy proxies deploy.<domain> here
	localAddr = "127.0.0.1:8203" // this server only: Health and the scripts read Deploy here
)

// inboxURL is Health's local inbox for alerts; a var so tests can stand in for it.
var inboxURL = "http://127.0.0.1:8201/notify"

func main() {
	var missing []string
	for _, k := range []string{"BASE_DOMAIN", "ADMIN_USERNAME", "SSO_SIGNING_KEY"} {
		if os.Getenv(k) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		log.Fatalf("deploy needs these settings: %s", strings.Join(missing, ", "))
	}
	engine.Version = version
	engine.SelfRepo = repo
	if r := os.Getenv("DEPLOY_REPO"); r != "" {
		engine.SelfRepo = r
	}
	engine.Load()
	engine.CheckSelfRollback()
	engine.OnSave = func(c engine.Config) { engine.SetBuildWatchdog(c.WatchdogEnabled) }
	go engine.SetBuildWatchdog(engine.Get().WatchdogEnabled)
	log.Printf("deploy %s starting; %s is in charge of deploys", version, engine.InCharge())

	// Open the port before anything else, so Deploy's own self-check finds it answering
	// the moment it is up.
	ln, err := net.Listen("tcp", siteAddr)
	if err != nil {
		log.Fatal(err)
	}

	// Alerts reach the phone as Health's notifications; a tap opens Deploy.
	ntfy.Push = sendToHealth

	go engine.WatchConfig(15 * time.Second)
	go engine.Sampler()
	go engine.Work()
	go engine.Poll()
	go engine.PollBuilds()

	site := web.New(staticFS, version)
	go startLocal(site)
	log.Printf("deploy listening on %s", siteAddr)
	log.Fatal(authz.Serve(ln, site.Mux()))
}

func startLocal(site *web.Site) {
	srv := authz.NewServer(localAddr, site.LocalMux())
	srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout = 5*time.Second, 10*time.Second, 30*time.Second
	log.Printf("local listener on %s", localAddr)
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("local listener stopped: %v", err)
	}
}

var inboxClient = &http.Client{Timeout: 5 * time.Second}

// sendToHealth hands an alert to Health's local inbox. False means no phone took it (or
// Health is down), and ntfy carries it instead.
func sendToHealth(title, message, link string) bool {
	body, _ := json.Marshal(map[string]string{"title": title, "message": message, "url": link})
	resp, err := inboxClient.Post(inboxURL, "application/json", bytes.NewReader(body))
	if err != nil {
		log.Printf("alert: Health's inbox: %v (falling back to ntfy)", err)
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
