package engine

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"sync"
)

// Rolling back puts an earlier release that went live back on, and holds the app there:
// new releases wait (the poller, the webhook and Reinstall skip them) until someone taps
// Resume, which lifts the hold. Pausing holds the app at what it runs now, the same way.
//
// A rollback is refused when the code between the two releases changed how the app stores
// its data (an entity, a table, a migration): the older code may not run against the newer
// layout, or may miss what the newer one wrote. When the check cannot tell, it refuses: a
// refused rollback costs nothing, a wrong one can lose data. A failed rollback leaves the
// running release on (each try puts it back) and drops the hold.

// liveTags is every release of an app that went live, from the push record.
func liveTags(app string) map[string]bool {
	out := map[string]bool{}
	metricsMu.Lock()
	defer metricsMu.Unlock()
	f, err := os.Open(metricsFile)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m PushMetric
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Service == app && m.Outcome == "live" && m.Tag != "" {
			out[m.Tag] = true
		}
	}
	return out
}

// previousTag is the newest release that went live before running.
func previousTag(s Service, running string) string {
	cur := tagNum(running)
	if cur < 0 {
		return ""
	}
	best, bestTag := -1, ""
	for t := range liveTags(s.Name) {
		if n := tagNum(t); n >= 0 && n < cur && n > best {
			best, bestTag = n, t
		}
	}
	return bestTag
}

// RollbackPlan says whether an app may go back to a release, and why not.
type RollbackPlan struct {
	To      string `json:"to,omitempty"`
	Version string `json:"version,omitempty"`
	OK      bool   `json:"ok"`
	Why     string `json:"why,omitempty"`
}

// Data-layout answers per (repo, from, to) never change, so they are kept.
var layoutCache sync.Map

// rollbackPlan checks going back to `to` ("" = the release live before the running one).
func rollbackPlan(s Service, to string) RollbackPlan {
	if isSelf(s) {
		return RollbackPlan{Why: "Deploy cannot roll itself back"}
	}
	running := deployedTag(s)
	if running == "" {
		return RollbackPlan{Why: "Nothing installed"}
	}
	if to == "" {
		to = previousTag(s, running)
		if to == "" {
			return RollbackPlan{Why: "No earlier release on record"}
		}
	}
	p := RollbackPlan{To: to, Version: versionOf(to)}
	switch {
	case to == running:
		p.Why = "It is running now"
		return p
	case tagNum(to) < 0 || tagNum(to) >= tagNum(running):
		p.Why = "Only an earlier release"
		return p
	case !liveTags(s.Name)[to]:
		p.Why = "It never went live"
		return p
	}
	key := s.Repo + "|" + to + "|" + running
	if v, ok := layoutCache.Load(key); ok {
		return v.(RollbackPlan)
	}
	changed, err := layoutChanged(s.Repo, to, running)
	if err != nil {
		log.Printf("deployer: rollback check for %s %s..%s: %v", s.Name, to, running, err)
		p.Why = "Could not check its changes"
		return p
	}
	p.OK = !changed
	if changed {
		p.Why = "Its data layout changed since " + versionOf(to)
	}
	layoutCache.Store(key, p)
	return p
}

// CheckRollback is rollbackPlan for the page.
func CheckRollback(name, to string) (RollbackPlan, error) {
	s, ok := Find(name)
	if !ok {
		return RollbackPlan{}, fmt.Errorf("%w: no app called %s", ErrUnknown, name)
	}
	return rollbackPlan(s, to), nil
}

// busy says why an app cannot be changed by hand right now, or "".
func busy(name string) string {
	if _, ok := Deploying(name); ok {
		return "A deploy is running"
	}
	return ""
}

// Rollback puts `to` back on and holds the app there.
func Rollback(name, to string) (RollbackPlan, error) {
	if !active() {
		return RollbackPlan{}, ErrWatching
	}
	s, ok := Find(name)
	if !ok {
		return RollbackPlan{}, fmt.Errorf("%w: no app called %s", ErrUnknown, name)
	}
	if why := busy(name); why != "" {
		return RollbackPlan{}, badInput("%s", why)
	}
	p := rollbackPlan(s, to)
	if !p.OK {
		return p, badInput("%s", p.Why)
	}
	if err := setHold(s, p.To); err != nil {
		return p, fmt.Errorf("cannot hold the app: %w", err)
	}
	log.Printf("deployer: rolling %s back to %s (held there)", s.Name, p.To)
	Enqueue(s, p.To, "rollback", func(err error) {
		if err != nil {
			log.Printf("deployer: rollback of %s to %s failed: %v", s.Name, p.To, err)
			if heldTag(s) == p.To {
				clearHold(s)
			}
		}
	})
	return p, nil
}

// Install puts the newest release on now and forgets a failure, since a person pressing it
// is saying "try it again". A held app (rolled back or paused) is the exception: there the
// button reads "Reinstall", so it puts the held release on again and the hold stays. It once
// installed the newest and lifted the hold, which undid a rollback 26 s after it was made.
// Resume is the one way to leave a hold.
func Install(name string) error {
	if !active() {
		return ErrWatching
	}
	s, ok := Find(name)
	if !ok {
		return fmt.Errorf("%w: no app called %s", ErrUnknown, name)
	}
	if h := heldTag(s); h != "" {
		log.Printf("deployer: %s reinstalling %s (still held there)", s.Name, h)
		Enqueue(s, h, "install", nil)
		return nil
	}
	clearFailure(s)
	Enqueue(s, "", "install", nil)
	return nil
}

// Pause holds an app at the release it runs now: new releases wait until Resume.
func Pause(name string) error {
	if !active() {
		return ErrWatching
	}
	s, ok := Find(name)
	if !ok {
		return fmt.Errorf("%w: no app called %s", ErrUnknown, name)
	}
	tag := deployedTag(s)
	if tag == "" {
		return badInput("Nothing installed")
	}
	if err := setHold(s, tag); err != nil {
		return err
	}
	log.Printf("deployer: %s updates paused at %s", s.Name, tag)
	Sample()
	return nil
}

// Resume lifts a hold and, when a newer release waits, puts it in line.
func Resume(name string) error {
	if !active() {
		return ErrWatching
	}
	s, ok := Find(name)
	if !ok {
		return fmt.Errorf("%w: no app called %s", ErrUnknown, name)
	}
	clearHold(s)
	log.Printf("deployer: %s updates resumed", s.Name)
	if rel := refreshLatest(s.Repo); rel.Tag != "" && rel.Tag != deployedTag(s) && s.Enabled {
		if rec, ok := readFailure(s); !ok || rec.Tag != rel.Tag {
			Enqueue(s, rel.Tag, "resume", nil)
		}
	}
	Sample()
	return nil
}

var (
	// A file that is itself about the database: migrations, SQL, a schema.
	layoutFile = regexp.MustCompile(`(?i)(^|/)(db/migration|migrations?|changelog)/|\.sql$|(^|/)schema\.[a-z]+$`)
	// A changed line that touches tables or how a class is stored.
	layoutLine = regexp.MustCompile(`(?i)\b(create|alter|drop)\s+(table|index|column)\b|\badd\s+column\b|@(Entity|Table|Column|JoinColumn|JoinTable|Id|ManyToOne|OneToMany|OneToOne|ManyToMany|ElementCollection|Embedded|Embeddable|Enumerated|Lob|MappedSuperclass|Convert)\b`)
	// Files Hibernate maps without any annotation on the changed line (a plain new field).
	entityFile = regexp.MustCompile(`@(Entity|Embeddable|MappedSuperclass)\b`)
	codeFile   = regexp.MustCompile(`\.(java|kt|go|py|sql|ya?ml|properties)$`)
)

// layoutChanged reads the code between two releases and says whether any of it changed
// how the app stores data. When it cannot tell (too many files, a file too big for a
// diff), it says yes: a refused rollback costs nothing, a wrong one can lose data.
func layoutChanged(repo, from, to string) (bool, error) {
	var cmp struct {
		Files []struct {
			Filename string `json:"filename"`
			Status   string `json:"status"`
			Patch    string `json:"patch"`
		} `json:"files"`
	}
	if err := ghCompare(repo, from, to, &cmp); err != nil {
		return false, err
	}
	if len(cmp.Files) >= 300 { // GitHub's cap: the list is cut, so the rest is unknown
		return true, nil
	}
	fetched := 0
	for _, f := range cmp.Files {
		if layoutFile.MatchString(f.Filename) {
			return true, nil
		}
		if !codeFile.MatchString(f.Filename) {
			continue
		}
		if f.Patch == "" {
			if f.Status == "renamed" {
				continue // moved without a change
			}
			// Too big for GitHub to show a diff: compare the two versions' table and
			// entity lines directly.
			if fetched += 2; fetched > 40 {
				return true, nil
			}
			ch, err := bigFileLayoutChanged(repo, f.Filename, f.Status, from, to)
			if err != nil || ch {
				return ch, err
			}
			continue
		}
		var changed []string
		for _, l := range strings.Split(f.Patch, "\n") {
			if (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")) && !strings.HasPrefix(l, "+++") && !strings.HasPrefix(l, "---") {
				changed = append(changed, l)
			}
		}
		if layoutLine.MatchString(strings.Join(changed, "\n")) {
			return true, nil
		}
		if len(changed) == 0 || !strings.HasSuffix(f.Filename, ".java") && !strings.HasSuffix(f.Filename, ".kt") {
			continue
		}
		// A plain field added to or removed from an entity is a column too.
		if fetched++; fetched > 40 {
			return true, nil
		}
		ref := to
		if f.Status == "removed" {
			ref = from
		}
		body, err := ghContent(repo, f.Filename, ref)
		if err != nil {
			return false, err
		}
		if entityFile.MatchString(body) {
			return true, nil
		}
	}
	return false, nil
}

// bigFileLayoutChanged reads a file at both releases and says whether the lines that
// shape the data differ. An entity file is a change whatever its lines say, since a
// plain field is a column too.
func bigFileLayoutChanged(repo, path, status, from, to string) (bool, error) {
	read := func(ref string) (string, error) {
		if (status == "added" && ref == from) || (status == "removed" && ref == to) {
			return "", nil
		}
		return ghContent(repo, path, ref)
	}
	a, err := read(from)
	if err != nil {
		return false, err
	}
	b, err := read(to)
	if err != nil {
		return false, err
	}
	java := strings.HasSuffix(path, ".java") || strings.HasSuffix(path, ".kt")
	if java && (entityFile.MatchString(a) || entityFile.MatchString(b)) {
		return true, nil
	}
	shape := func(body string) string {
		var keep []string
		for _, l := range strings.Split(body, "\n") {
			if layoutLine.MatchString(l) {
				keep = append(keep, strings.TrimSpace(l))
			}
		}
		return strings.Join(keep, "\n")
	}
	return shape(a) != shape(b), nil
}
