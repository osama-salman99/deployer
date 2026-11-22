package engine

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/osama-salman99/deployer/ntfy"
)

// One deploy: try the release up to six times, putting the previous version back after
// each failed try, and only then call it failed. The journal lines here are read by
// wait-deploy ("deployed OK", "— retry", "— rolled back", "ROLLBACK FAILED"); keep them.

// retryDelays are the waits before each retry: 0, 3, 9, 27, 81 s. What they are for is
// transient: a JVM that could not start while another was warming up, a GitHub blip.
var retryDelays = []time.Duration{0, 3 * time.Second, 9 * time.Second, 27 * time.Second, 81 * time.Second}

// Deploy installs tag (or the newest release, for "") now, outside the queue. The worker
// calls it through runJob; tests call it directly.
func Deploy(s Service, tag string) error {
	return deployJob(s, &Job{App: s.Name, Tag: tag, Trigger: "direct", QueuedAt: time.Now()})
}

func deployJob(s Service, j *Job) error {
	if !active() {
		observe("%s %s would deploy (now %q)", s.Name, j.Tag, deployedTag(s))
		return nil
	}
	run := startRun(j, s)
	tag := j.Tag
	if tag == "" {
		end := step("resolve", "Find newest")
		rel := refreshLatest(s.Repo)
		if rel.Tag == "" {
			err := fmt.Errorf("no release found for %s: %s", s.Repo, rel.Err)
			end(err, "")
			run.finish("failed", err)
			return err
		}
		end(nil, versionOf(rel.Tag))
		tag = rel.Tag
		run.setTag(tag)
	}
	log.Printf("deployer: %s -> %s", s.Name, tag)
	start := time.Now()
	defer endDeploy(s.Name)

	var err error
	for attempt := 0; attempt <= len(retryDelays); attempt++ {
		if attempt > 0 {
			delay := retryDelays[attempt-1]
			if delay > 0 {
				log.Printf("deployer: %s %s failed (%v) — retry %d/%d in %s", s.Name, tag, err, attempt, len(retryDelays), delay)
				time.Sleep(delay)
			} else {
				log.Printf("deployer: %s %s failed (%v) — retry %d/%d now", s.Name, tag, err, attempt, len(retryDelays))
			}
		}
		run.setAttempt(attempt + 1)
		beginDeploy(s.Name, tag)
		if err = deployOnce(s, tag); err == nil {
			_ = os.WriteFile(deployedTagPath(s), []byte(tag), 0o644)
			_ = os.WriteFile(deploySecPath(s), []byte(strconv.FormatFloat(time.Since(start).Seconds(), 'f', 1, 64)), 0o644)
			clearFailure(s)
			noteRelease(s.Repo, tag)
			pruneBackups(s)
			if attempt > 0 {
				log.Printf("deployer: %s %s deployed OK on retry %d", s.Name, tag, attempt)
			} else {
				log.Printf("deployer: %s %s deployed OK", s.Name, tag)
			}
			run.finish("live", nil)
			return nil
		}
		// GitHub's hourly limit is used up: another try now fails the same way, and
		// counting it would write a good release off. The poller deploys it after the reset.
		if githubPaused() {
			log.Printf("deployer: %s %s waits for GitHub (%v)", s.Name, tag, err)
			run.finish("waiting", err)
			return err
		}
	}
	markFailed(s, tag, err)
	run.finish("failed", err)
	return err
}

// deployOnce is one try: get the file, prove it, put it in place, start it, check it. On a
// failure after the swap it puts the previous version back, so the next try (and the app's
// users) see a working app, and leaves the verdict to deployJob. A var so tests can stand in.
var deployOnce = func(s Service, tag string) error {
	if !s.Slots {
		selfHeal(s) // an earlier run left no file: the unit is restart-looping right now
	}
	// Onto the target's own disk, not the memory-backed /tmp, except for the static site
	// whose state folder is the served web root.
	dlDir := ""
	if s.Kind != KindTarball {
		dlDir = stateDir(s)
	}
	end := step("fetch", "Get release")
	asset, rel, tmp, local, err := fetchArtifact(s, tag, dlDir)
	if err != nil {
		end(err, "")
		return err
	}
	note := "downloaded"
	if local {
		note = "built here"
	}
	end(nil, note)
	defer os.Remove(tmp)

	end = step("check", "Check file")
	if err := checkArtifact(s, tag, rel, asset, tmp); err != nil {
		end(err, "")
		return err
	}
	end(nil, "")

	if s.Slots {
		return switchSlots(s, tmp, tag)
	}

	end = step("install", "Put in place")
	backup, err := install(s, tmp, tag)
	if err != nil {
		if backup != "" {
			os.RemoveAll(backup)
		}
		err = fmt.Errorf("install: %w", err)
		end(err, "")
		return err
	}
	end(nil, "")

	if isSelf(s) {
		startSelfCheck(s, tag, backup) // a process cannot watch its own restart
	}
	if s.Unit != "" {
		end = step("start", "Start")
		if err := restart(s); err != nil {
			err = fmt.Errorf("restart: %w", err)
			end(err, "")
			rollbackAttempt(s, tag, backup, "restart failed")
			return err
		}
		if isSelf(s) {
			end(nil, "checks itself")
			return nil
		}
		end(nil, "")
	}

	if s.Unit != "" || s.HealthURL != "" {
		end = step("health", "Wait for answer")
		if err := verify(s, tag); err != nil {
			err = fmt.Errorf("verify: %w", err)
			end(err, "")
			rollbackAttempt(s, tag, backup, "unhealthy")
			return err
		}
		end(nil, "")
	}
	return nil
}

// checkArtifact proves the file is the one the release published: its SHA-256 must equal
// the "<file>.sha256" beside it. Every repo publishes one, so a release without one, or a
// file that does not match, is not installed.
func checkArtifact(s Service, tag string, rel ghRelease, asset ghAsset, tmp string) error {
	st, want, got, err := verifyChecksum(rel, asset, tmp)
	switch {
	case err != nil:
		log.Printf("deployer: %s %s checksum unverified: %v", s.Name, tag, err)
		return fmt.Errorf("checksum unreadable: %w", err)
	case st == checksumAbsent:
		log.Printf("deployer: %s %s has no checksum file", s.Name, tag)
		return errors.New("the release has no checksum file (no checksum)")
	case st == checksumMismatch:
		log.Printf("deployer: %s %s CHECKSUM MISMATCH expected=%s got=%s", s.Name, tag, want, got)
		notify("Artifact checksum mismatch",
			fmt.Sprintf("%s %s: expected %s but the downloaded file hashes to %s. Not installed.", s.Name, tag, want, got),
			tag, "urgent")
		return fmt.Errorf("checksum mismatch: expected %s got %s", want, got)
	}
	log.Printf("deployer: %s %s checksum OK", s.Name, tag)
	return nil
}

// rollbackAttempt puts back what a failed try replaced. A rollback that works is quiet (the
// deploy as a whole is judged later); one that fails always pages: the app may have no
// working file right now.
func rollbackAttempt(s Service, tag, backup, why string) {
	end := step("rollback", "Put old back")
	if err := rollback(s, backup); err != nil {
		end(err, "failed")
		log.Printf("deployer: ROLLBACK FAILED for %s: %v", s.Name, err)
		notify("ROLLBACK FAILED",
			fmt.Sprintf("%s %s: %s, and the rollback failed (%v). Check the app now.", s.Name, tag, why, err),
			"rotating_light", "max")
		return
	}
	end(nil, "")
	log.Printf("deployer: %s %s %s — rolled back", s.Name, tag, why)
}

// markFailed records a failed cycle and decides what comes next: another cycle on the
// widening backoff, or, once those are spent, a person. It pages on the first failure and
// on the give-up, and stays quiet in between.
func markFailed(s Service, tag string, err error) {
	attempts := 1
	if prev, ok := readFailure(s); ok && prev.Tag == tag {
		attempts = prev.Attempts + 1
	}
	tries := len(retryDelays) + 1
	why := plainReason(err)
	if attempts > len(pollRetryBackoff) {
		writeFailure(s, failure{Tag: tag, Attempts: attempts})
		log.Printf("deployer: %s %s failed %d cycles — giving up (install it by hand to force)", s.Name, tag, attempts)
		notify("Deploy failed",
			fmt.Sprintf("%s %s failed %d times over hours (%s). It won't try again on its own: tap Install in Deploy. The previous version is running.", s.Name, versionOf(tag), attempts, why),
			"rotating_light", "max")
		return
	}
	next := time.Now().Add(pollRetryBackoff[attempts-1])
	writeFailure(s, failure{Tag: tag, Attempts: attempts, NextRetry: next})
	if attempts == 1 {
		log.Printf("deployer: %s %s failed after %d attempts — auto-retrying, next in %s", s.Name, tag, tries, pollRetryBackoff[0])
		notify("Deploy failed",
			fmt.Sprintf("%s %s failed after %d tries (%s). It tries again on its own; the previous version is running.", s.Name, versionOf(tag), tries, why),
			"rotating_light", "high")
		return
	}
	log.Printf("deployer: %s %s still failing (cycle %d) — next retry in %s", s.Name, tag, attempts, pollRetryBackoff[attempts-1])
}

// notify sends an alert (to Health's inbox, else ntfy). A var so tests can read what a
// failure says. While Health is in charge it only logs.
var notify = func(title, message, tag, priority string) {
	if !active() {
		observe("would alert %q", title)
		return
	}
	ntfy.Send("deployer", title, message, tag, priority)
}
