package engine

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// Starting an app and proving it came up.

// systemctl runs one systemctl command with a deadline. A var so tests can stand in.
var systemctl = func(timeout time.Duration, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// selfRestartGrace is how long the worker waits after Deploy installed itself, for systemd
// to replace this process. It normally dies well inside it.
const selfRestartGrace = 30 * time.Second

// restart restarts the app's unit. Deploy restarting itself would kill this process
// mid-deploy, so that one is done detached, two seconds later.
func restart(s Service) error {
	if s.Unit == "" {
		return nil
	}
	if isSelf(s) {
		go func() {
			time.Sleep(2 * time.Second)
			// On success this process is replaced here and never returns.
			if err := systemctl(60*time.Second, "restart", s.Unit); err != nil {
				log.Printf("deployer: SELF-RESTART FAILED: %v", err)
				notify("Self-restart failed",
					fmt.Sprintf("Deploy could not restart itself after a deploy (%v) — still running the old binary", err),
					"self-restart", "urgent")
			}
		}()
		return nil
	}
	return systemctl(30*time.Second, "restart", s.Unit)
}

// How often verify looks, and how long an app with no health address must stay up.
var (
	healthPollEvery = 500 * time.Millisecond
	unitSettle      = 3 * time.Second
	unitActive      = isActive
)

// verify waits for the app to come up: its unit active and its health address answering
// below 500. The static site is checked by the version it serves; Deploy itself by its
// self-check (selfcheck.go).
func verify(s Service, tag string) error {
	if s.Kind == KindTarball && s.HealthURL != "" {
		return verifyStatic(s, tag)
	}
	if s.Unit == "" || isSelf(s) {
		return nil
	}
	wait := healthWaitFor(s)
	started := time.Now()
	for time.Since(started) < wait {
		time.Sleep(healthPollEvery)
		if unitActive(s.Unit) != "active" {
			continue
		}
		if s.HealthURL == "" {
			// A JVM that dies while starting is still "active" for its first seconds.
			if time.Since(started) >= unitSettle {
				return nil
			}
			continue
		}
		if httpOK(s.HealthURL) {
			return nil
		}
	}
	return fmt.Errorf("%s did not become healthy within %s", s.Name, wait)
}

func httpOK(u string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return false
	}
	resp, err := healthClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode < 500
}

// healthClient asks an app's health address and takes its first answer as it is: a
// redirect is never followed, so the check (run as root) only ever reaches the address
// the owner set, and a redirect counts as an answer below 500, as before.
var healthClient = &http.Client{CheckRedirect: noRedirects}

func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// isActive is systemd's state for one unit, "" when the ask failed or timed out.
func isActive(unit string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemctl", "is-active", unit).Output()
	return strings.TrimSpace(string(out))
}

// unitStates asks systemd about many units in one call. Never one process per app: a burst
// of them inside a small memory cap gets some killed, and their empty answer reads as an outage.
var unitStates = func(units []string) map[string]string {
	m := make(map[string]string, len(units))
	if len(units) == 0 {
		return m
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemctl", append([]string{"is-active"}, units...)...).Output()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i, u := range units {
		st := ""
		if i < len(lines) {
			st = strings.TrimSpace(lines[i])
		}
		if st == "" {
			st = "unknown"
		}
		m[u] = st
	}
	return m
}

// ---------- the static site ----------

var (
	staticTries = 5
	staticGap   = time.Second
)

// verifyStatic asks this VPS's own Caddy (never Cloudflare, whose cache may hold the old
// file) for the site's version file, and wants the version just installed.
func verifyStatic(s Service, tag string) error {
	want := versionOf(tag)
	var last error
	for i := 0; i < staticTries; i++ {
		if i > 0 {
			time.Sleep(staticGap)
		}
		got, err := servedVersion(s.HealthURL)
		if err == nil && got == want {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("serving %q, expected %q", got, want)
		}
		last = err
	}
	return fmt.Errorf("%s health check %s: %w", s.Name, s.HealthURL, last)
}

func servedVersion(rawURL string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := originClient(rawURL).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc); err != nil {
		return "", fmt.Errorf("not a version document: %w", err)
	}
	return doc.Version, nil
}

// originClient reaches a public https address at this VPS's Caddy instead of through DNS.
// Caddy's Cloudflare origin certificate is signed by no public root, so it is not checked:
// acceptable only because the connection never leaves the VPS.
func originClient(rawURL string) *http.Client {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || isLoopback(u.Hostname()) {
		return healthClient
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return &http.Client{CheckRedirect: noRedirects, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		},
		TLSClientConfig: &tls.Config{ServerName: u.Hostname(), InsecureSkipVerify: true},
	}}
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
