package deployer

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// GitHub allows 5,000 API requests an hour for the whole account, shared with
// everything else using the same token (a build runner, a gh command line). Once it is used up GitHub
// answers 403 (or 429) until the hour resets, and asking again only fails again.
// So the first answer that says so pauses every GitHub call here until the reset
// time it names, says so once in the log and on the page, and resumes on its own.

// ghLimitError is what a GitHub call returns while the pause holds. It never
// reaches the network.
type ghLimitError struct{ until time.Time }

func (e *ghLimitError) Error() string {
	return fmt.Sprintf("GitHub request limit reached, resumes %s UTC", e.until.UTC().Format("15:04:05"))
}

type ghGate struct {
	mu    sync.Mutex
	until time.Time
	timer *time.Timer
	now   func() time.Time
	// counted is how many requests GitHub counted against the limit this hour,
	// free how many came back 304 unchanged (which it does not count).
	counted, free int
	hourStart     time.Time
}

var ghLimit = &ghGate{now: time.Now}

// onGitHubResume runs when a pause ends, so whatever waited for GitHub goes at once
// instead of on its next tick.
var onGitHubResume = func() {
	for _, s := range Get().Services {
		if s.Enabled {
			NudgeBuilds(s.Repo)
		}
	}
	go pollOnce()
}

// GitHubPausedUntil is when GitHub calls resume, or the zero time if they are not paused.
func GitHubPausedUntil() time.Time {
	ghLimit.mu.Lock()
	defer ghLimit.mu.Unlock()
	if ghLimit.until.IsZero() || !ghLimit.now().Before(ghLimit.until) {
		return time.Time{}
	}
	return ghLimit.until
}

func githubPaused() bool { return !GitHubPausedUntil().IsZero() }

// limitReset reads when a refused request may be tried again: Retry-After first
// (seconds, used for GitHub's short-term limits), then X-RateLimit-Reset (the hour's
// reset, Unix seconds) when X-RateLimit-Remaining says nothing is left. ok is false
// for an ordinary 403, such as a missing permission.
func limitReset(resp *http.Response, now time.Time) (time.Time, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if sec, err := strconv.Atoi(ra); err == nil && sec >= 0 {
			return now.Add(time.Duration(sec) * time.Second), true
		}
	}
	if resp.Header.Get("X-RateLimit-Remaining") != "0" {
		return time.Time{}, false
	}
	if sec, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		if t := time.Unix(sec, 0); t.After(now) {
			return t, true
		}
	}
	return now.Add(time.Minute), true // used up, but no usable reset time: try again in a minute
}

func (g *ghGate) observe(resp *http.Response) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if now.Sub(g.hourStart) >= time.Hour {
		if g.counted+g.free > 0 {
			log.Printf("deployer: GitHub requests in the last hour: %d counted, %d unchanged (not counted)", g.counted, g.free)
		}
		g.counted, g.free, g.hourStart = 0, 0, now
	}
	if resp.StatusCode == http.StatusNotModified {
		g.free++
	} else {
		g.counted++
	}

	until, ok := limitReset(resp, now)
	if !ok || !until.After(g.until) {
		return
	}
	if g.until.IsZero() || !now.Before(g.until) {
		log.Printf("deployer: GitHub request limit reached (%s); pausing GitHub calls until %s UTC",
			resp.Status, until.UTC().Format("15:04:05"))
	}
	g.until = until
	if g.timer != nil {
		g.timer.Stop()
	}
	g.timer = time.AfterFunc(until.Sub(now)+time.Second, g.resume)
}

func (g *ghGate) resume() {
	g.mu.Lock()
	if g.until.IsZero() || g.now().Before(g.until) {
		g.mu.Unlock()
		return
	}
	g.until, g.timer = time.Time{}, nil
	g.mu.Unlock()
	log.Printf("deployer: GitHub calls resumed")
	onGitHubResume()
}

// ghTransport puts the pause in front of every request the GitHub clients make.
// They talk only to GitHub (an asset download's redirect to its file store never
// carries the limit headers), so every answer is read.
type ghTransport struct{ base http.RoundTripper }

func (t ghTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if until := GitHubPausedUntil(); !until.IsZero() {
		return nil, &ghLimitError{until}
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err == nil {
		ghLimit.observe(resp)
	}
	return resp, err
}
