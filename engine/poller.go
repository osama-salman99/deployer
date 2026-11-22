package engine

import (
	"log"
	"net/http"
	"time"
)

// The poller catches releases whose webhook never came, and retries failed ones on their
// backoff. It only puts jobs in the queue, so it never waits on a deploy. It runs once at
// start, so a freshly started Deploy catches up at once (including anything that was still
// waiting in line when Deploy installed itself).

const pollInterval = 10 * time.Minute

// Poll runs the poller forever.
func Poll() {
	pollOnce()
	for range time.Tick(pollInterval) {
		pollOnce()
	}
}

// skipLogged remembers which given-up releases were already logged, so the journal does
// not repeat them every ten minutes.
var skipLogged = map[string]string{}

func pollOnce() {
	for _, s := range Get().Services {
		// Switched-off apps are looked up too: the page still shows how far behind they are.
		rel := latestFor(s.Repo)
		if rel.Err != "" && !githubPaused() {
			log.Printf("deployer: cannot read releases for %s: %s", s.Name, rel.Err)
		}
		if !s.Enabled || rel.Tag == "" || rel.Tag == deployedTag(s) || heldTag(s) != "" {
			continue
		}
		trigger := "poll"
		if rec, ok := readFailure(s); ok && rec.Tag == rel.Tag {
			if rec.permanent() {
				if skipLogged[s.Name] != rel.Tag {
					log.Printf("deployer: %s %s failed %d cycles — not retrying (install it by hand to force)", s.Name, rel.Tag, rec.Attempts)
					skipLogged[s.Name] = rel.Tag
				}
				continue
			}
			if time.Now().Before(rec.NextRetry) {
				continue
			}
			log.Printf("deployer: %s retrying failed %s (cycle %d)", s.Name, rel.Tag, rec.Attempts+1)
			trigger = "retry"
		} else {
			log.Printf("deployer: %s has %s, deployed %q", s.Name, rel.Tag, deployedTag(s))
		}
		Enqueue(s, rel.Tag, trigger, nil)
	}
}

// ---------- GitHub telling us ----------

// Released is a published release from the webhook. It answers what became of it, as the
// status for GitHub's delivery log.
func Released(repo, tag string) (int, string) {
	s, ok := findByRepo(repo)
	switch {
	case !ok:
		log.Printf("deployer: webhook for unknown repo %s", repo)
		return http.StatusNotFound, "unknown repo"
	case !s.Enabled:
		log.Printf("deployer: %s is disabled, ignoring release %s", s.Name, tag)
		return http.StatusOK, "switched off"
	}
	noteRelease(s.Repo, tag)
	if h := heldTag(s); h != "" {
		log.Printf("deployer: %s is held at %s after a rollback, release %s waits", s.Name, h, tag)
		return http.StatusOK, "updates paused"
	}
	Enqueue(s, tag, "release", nil)
	return http.StatusAccepted, "queued " + s.Name + " " + tag
}

// Pushed is a push, build or job event: the builds watcher looks at the repo now, and a
// queued build job for the VPS runner wakes it.
func Pushed(event, repo, ref, action string, deleted bool, labels []string) {
	if event == "workflow_job" {
		wakeBuildRunner(action, repo, labels)
	}
	if ref != "" && ref != "refs/heads/master" {
		return
	}
	s, ok := findByRepo(repo)
	if !ok || !s.Enabled {
		return
	}
	if event == "push" && ref == "refs/heads/master" && !deleted {
		wakeBuildRunnerOnPush(repo)
	}
	NudgeBuilds(s.Repo)
}

// WebhookSecret is the secret GitHub signs its deliveries with.
func WebhookSecret() string { return Stored().WebhookSecret }
