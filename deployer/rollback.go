package deployer

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Rolling back puts the release that went live before the running one back on, and
// holds the app there: the poller and the webhook leave its new releases waiting until
// someone installs one (Install or Redeploy), which lifts the hold. Everything else
// (the watchdog, health checks, the fleet feed) treats it as the live app it is.
//
// It refuses when the code between the two releases changed how the app stores its data
// (a database entity, a table, a migration): the older code may not run against the newer
// layout, or may miss what the newer one wrote. A failed rollback leaves the running
// release on (deployOnce puts it back) and drops the hold.

// holdTagPath records the release an app was rolled back to.
func holdTagPath(s Service) string { return filepath.Join(stateDir(s), ".hold-tag") }

func heldTag(s Service) string {
	b, err := os.ReadFile(holdTagPath(s))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func clearHold(s Service) {
	if !active() {
		return
	}
	_ = os.Remove(holdTagPath(s))
}

// tagNum reads the release number from a fleet tag: "v78-1a2b3c4" is 78; -1 if none.
func tagNum(tag string) int {
	t := strings.TrimPrefix(tag, "v")
	if i := strings.IndexByte(t, '-'); i >= 0 {
		t = t[:i]
	}
	n, err := strconv.Atoi(t)
	if err != nil {
		return -1
	}
	return n
}

// previousTag is the newest release of the app that went live before the running one,
// from Deploy's own record of pushes.
func previousTag(s Service, running string) string {
	cur := tagNum(running)
	if cur < 0 {
		return ""
	}
	best, bestTag := -1, ""
	metricsMu.Lock()
	defer metricsMu.Unlock()
	f, err := os.Open(metricsFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m PushMetric
		if json.Unmarshal(sc.Bytes(), &m) != nil || m.Service != s.Name || m.Outcome != "live" || m.Tag == "" {
			continue
		}
		if n := tagNum(m.Tag); n >= 0 && n < cur && n > best {
			best, bestTag = n, m.Tag
		}
	}
	return bestTag
}

// RollbackPlan says where a rollback would go and whether it may.
type RollbackPlan struct {
	To  string `json:"to,omitempty"`
	OK  bool   `json:"ok"`
	Why string `json:"why,omitempty"`
}

// Data-layout answers per (repo, from, to) never change, so they are kept.
var layoutCache sync.Map

func rollbackPlan(s Service) RollbackPlan {
	if isSelf(s) {
		return RollbackPlan{Why: "Deploy cannot roll itself back"}
	}
	running := deployedTag(s)
	if running == "" {
		return RollbackPlan{Why: "Nothing installed"}
	}
	to := previousTag(s, running)
	if to == "" {
		return RollbackPlan{Why: "No earlier release on record"}
	}
	key := s.Repo + "|" + to + "|" + running
	if v, ok := layoutCache.Load(key); ok {
		return v.(RollbackPlan)
	}
	changed, err := layoutChanged(s.Repo, to, running)
	if err != nil {
		log.Printf("deployer: rollback check for %s %s..%s: %v", s.Name, to, running, err)
		return RollbackPlan{To: to, Why: "Could not check its changes"}
	}
	p := RollbackPlan{To: to, OK: !changed}
	if changed {
		p.Why = "Its data layout changed since " + strings.SplitN(to, "-", 2)[0]
	}
	layoutCache.Store(key, p)
	return p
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

// ghCompare and ghContent are vars so a test can answer for GitHub.
var ghCompare = func(repo, from, to string, out any) error {
	_, _, err := ghGet(fmt.Sprintf("https://api.github.com/repos/%s/compare/%s...%s", repo, url.PathEscape(from), url.PathEscape(to)), "", out)
	return err
}

var ghContent = func(repo, path, ref string) (string, error) {
	var c struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	u := fmt.Sprintf("https://api.github.com/repos/%s/contents/%s?ref=%s", repo, strings.ReplaceAll(url.PathEscape(path), "%2F", "/"), url.QueryEscape(ref))
	if _, _, err := ghGet(u, "", &c); err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(c.Content, "\n", ""))
	return string(b), err
}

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

// HandleRollbackPlan answers GET /api/rollback-plan/<app>: where a rollback would go, and
// why not when it may not.
func HandleRollbackPlan(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/api/rollback-plan/")
	for _, s := range Get().Services {
		if s.Name == name {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(rollbackPlan(s))
			return
		}
	}
	http.Error(w, "unknown service", http.StatusNotFound)
}

// HandleRollback answers POST /api/rollback/<app>: puts the previous release back on and
// holds the app there.
func HandleRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Same as redeploy: the target rides in the path, so refuse anything not same-origin.
	if !sameOriginOnly(w, r) {
		return
	}
	if !refuseWhileWatching(w) {
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/rollback/")
	for _, s := range Get().Services {
		if s.Name != name {
			continue
		}
		if _, busy := Deploying(s.Name); busy {
			http.Error(w, "a deploy is running", http.StatusConflict)
			return
		}
		p := rollbackPlan(s)
		if !p.OK {
			http.Error(w, p.Why, http.StatusConflict)
			return
		}
		if err := os.WriteFile(holdTagPath(s), []byte(p.To), 0o644); err != nil {
			http.Error(w, "cannot hold the app: "+err.Error(), http.StatusInternalServerError)
			return
		}
		log.Printf("deployer: rolling %s back to %s (held there)", s.Name, p.To)
		go func(s Service, to string) {
			if err := Deploy(s, to); err != nil {
				log.Printf("deployer: rollback of %s to %s failed: %v", s.Name, to, err)
				clearHold(s)
			}
		}(s, p.To)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(p)
		return
	}
	http.Error(w, "unknown service", http.StatusNotFound)
}
