package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// What Deploy writes down about each app, in small files beside the file it runs. Their
// names and contents are read by Health, deploy-rescue and wait-deploy, so they never change:
//
//	.deployed-tag   the release running now (its time: when it went in)
//	.deploy-sec     how long that deploy took, start of install to live
//	.failed-tag     "<tag> <cycles failed> <next retry, unix; 0 = given up>"
//	.hold-tag       updates paused at this release (by a rollback or by hand)
//	.active-slot    which of two copies serves ("a" or "b")
//	.self-rollback  Deploy's own release that its self-check had to undo

// stateDir is where an app's marks live: beside its file, or inside a tarball's tree.
func stateDir(s Service) string {
	if s.Kind == KindTarball {
		return s.Target
	}
	return filepath.Dir(s.Target)
}

func deployedTagPath(s Service) string { return filepath.Join(stateDir(s), ".deployed-tag") }
func deploySecPath(s Service) string   { return filepath.Join(stateDir(s), ".deploy-sec") }
func failedTagPath(s Service) string   { return filepath.Join(stateDir(s), ".failed-tag") }
func holdTagPath(s Service) string     { return filepath.Join(stateDir(s), ".hold-tag") }

func readMark(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func deployedTag(s Service) string { return readMark(deployedTagPath(s)) }

// deployedAtTime is when the running release went in (the mark's time).
func deployedAtTime(s Service) time.Time {
	fi, err := os.Stat(deployedTagPath(s))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// deployedAt is deployedAtTime as RFC 3339, "" if never.
func deployedAt(s Service) string {
	t := deployedAtTime(s)
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func lastDeploySec(s Service) float64 {
	f, _ := strconv.ParseFloat(readMark(deploySecPath(s)), 64)
	return f
}

func heldTag(s Service) string { return readMark(holdTagPath(s)) }

func setHold(s Service, tag string) error {
	if !active() {
		return ErrWatching
	}
	return os.WriteFile(holdTagPath(s), []byte(tag), 0o644)
}

func clearHold(s Service) {
	if active() {
		_ = os.Remove(holdTagPath(s))
	}
}

// ---------- a release that did not come up ----------

// pollRetryBackoff is how long the poller waits before each new cycle of a release whose
// in-deploy tries all failed. A memory blip or a dependency down for a while clears on its
// own; only once these are spent too is it left for a person.
var pollRetryBackoff = []time.Duration{15 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour}

// failure is the record in .failed-tag.
type failure struct {
	Tag       string
	Attempts  int       // full deploy cycles that failed
	NextRetry time.Time // zero once the auto-retries are spent
}

func (f failure) permanent() bool { return f.Attempts > len(pollRetryBackoff) }

func readFailure(s Service) (failure, bool) {
	fields := strings.Fields(readMark(failedTagPath(s)))
	if len(fields) == 0 {
		return failure{}, false
	}
	rec := failure{Tag: fields[0]}
	if len(fields) >= 2 {
		rec.Attempts, _ = strconv.Atoi(fields[1])
	}
	if len(fields) >= 3 {
		if sec, err := strconv.ParseInt(fields[2], 10, 64); err == nil && sec > 0 {
			rec.NextRetry = time.Unix(sec, 0)
		}
	}
	return rec, true
}

func writeFailure(s Service, rec failure) {
	if !active() {
		return
	}
	var next int64
	if !rec.NextRetry.IsZero() {
		next = rec.NextRetry.Unix()
	}
	_ = os.WriteFile(failedTagPath(s), []byte(fmt.Sprintf("%s %d %d", rec.Tag, rec.Attempts, next)), 0o644)
}

func failedTag(s Service) string {
	rec, _ := readFailure(s)
	return rec.Tag
}

// recordFailure notes a first failure of tag (what the tests use).
func recordFailure(s Service, tag string) {
	writeFailure(s, failure{Tag: tag, Attempts: 1, NextRetry: time.Now().Add(pollRetryBackoff[0])})
}

// clearFailure forgets the failed release: a success does, and so does a person pressing Install.
func clearFailure(s Service) {
	if active() {
		_ = os.Remove(failedTagPath(s))
	}
}

// ---------- release tags ----------

// versionOf turns a fleet tag into the version the app reports: "v61-72b82dc" is "v61".
func versionOf(tag string) string {
	if i := strings.IndexByte(tag, '-'); i > 0 {
		return tag[:i]
	}
	return tag
}

// tagNum is a fleet tag's release number: "v78-1a2b3c4" is 78; -1 if none.
func tagNum(tag string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(versionOf(tag), "v"))
	if err != nil {
		return -1
	}
	return n
}

// safeTag keeps a release tag usable as a file name suffix.
func safeTag(tag string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			return r
		}
		return '-'
	}, tag)
}
