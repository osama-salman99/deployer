package engine

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The record of every deploy: when it was asked for, each step it took with its times, and
// how it ended, with the reason in plain words when it failed. The page draws a running
// deploy's steps live from it and shows why a failed one failed without a log. Finished
// runs are kept in a file (the last runsKeep), so a restart does not forget them.

var runsFile = "/opt/deploy/deploy-runs.jsonl"

const runsKeep = 500

// Step is one step of one attempt. Times are Unix milliseconds; End 0 = still running.
type Step struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	Attempt int    `json:"attempt"`
	Start   int64  `json:"start"`
	End     int64  `json:"end"`
	OK      bool   `json:"ok"`
	Note    string `json:"note,omitempty"`
}

// Run is one deploy from start to end, all its attempts included.
type Run struct {
	ID        int64  `json:"id"`
	App       string `json:"app"`
	Tag       string `json:"tag"`
	Version   string `json:"version"`
	Trigger   string `json:"trigger"`
	QueuedAt  int64  `json:"queued_at"`
	StartedAt int64  `json:"started_at"`
	EndedAt   int64  `json:"ended_at"`
	// Outcome is running, live, failed, waiting (on GitHub's limit) or skipped.
	Outcome string `json:"outcome"`
	Attempt int    `json:"attempt"` // the attempt running now, or the last one
	Why     string `json:"why,omitempty"`
	Error   string `json:"error,omitempty"`
	Steps   []Step `json:"steps"`
}

var (
	runsMu   sync.Mutex
	current  *Run              // the run the worker is on
	finished map[string][]*Run // by app, oldest first, at most runsPerApp
	runsN    int
)

const runsPerApp = 20

func ms(t time.Time) int64 { return t.UnixMilli() }

func startRun(j *Job, s Service) *Run {
	r := &Run{ID: j.ID, App: s.Name, Tag: j.Tag, Version: versionOf(j.Tag), Trigger: j.Trigger,
		QueuedAt: ms(j.QueuedAt), StartedAt: ms(time.Now()), Outcome: "running", Steps: []Step{}}
	runsMu.Lock()
	current = r
	runsMu.Unlock()
	return r
}

func (r *Run) setTag(tag string) {
	runsMu.Lock()
	r.Tag, r.Version = tag, versionOf(tag)
	runsMu.Unlock()
}

func (r *Run) setAttempt(n int) {
	runsMu.Lock()
	r.Attempt = n
	runsMu.Unlock()
}

// step starts a step on the current run and returns what ends it. With no run (a test
// calling a part directly) it does nothing.
func step(name, label string) func(err error, note string) {
	runsMu.Lock()
	r := current
	if r == nil {
		runsMu.Unlock()
		return func(error, string) {}
	}
	r.Steps = append(r.Steps, Step{Name: name, Label: label, Attempt: r.Attempt, Start: ms(time.Now())})
	i := len(r.Steps) - 1
	runsMu.Unlock()
	return func(err error, note string) {
		runsMu.Lock()
		defer runsMu.Unlock()
		st := &r.Steps[i]
		st.End, st.OK = ms(time.Now()), err == nil
		if err != nil && note == "" {
			note = plainReason(err)
		}
		st.Note = note
	}
}

func (r *Run) finish(outcome string, err error) {
	runsMu.Lock()
	r.EndedAt, r.Outcome = ms(time.Now()), outcome
	if err != nil {
		r.Error, r.Why = err.Error(), plainReason(err)
	}
	if current == r {
		current = nil
	}
	loadRunsLocked()
	keepRun(r)
	runsMu.Unlock()
	if active() && outcome != "skipped" {
		appendRun(r)
	}
}

func keepRun(r *Run) {
	l := append(finished[r.App], r)
	if len(l) > runsPerApp {
		l = l[len(l)-runsPerApp:]
	}
	finished[r.App] = l
}

// loadRunsLocked reads the file once. Called with runsMu held.
func loadRunsLocked() {
	if finished != nil {
		return
	}
	finished = map[string][]*Run{}
	f, err := os.Open(runsFile)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r Run
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.App != "" {
			keepRun(&r)
			runsN++
		}
	}
}

// appendRun adds a finished run to the file, and trims it to the last runsKeep now and then.
func appendRun(r *Run) {
	runsMu.Lock()
	defer runsMu.Unlock()
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	f, err := os.OpenFile(runsFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	f.Write(append(b, '\n'))
	f.Close()
	if runsN++; runsN > 2*runsKeep {
		trimRunsFile()
	}
}

func trimRunsFile() {
	data, err := os.ReadFile(runsFile)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) <= runsKeep {
		runsN = len(lines)
		return
	}
	lines = lines[len(lines)-runsKeep:]
	tmp := runsFile + ".tmp"
	if os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o644) == nil && os.Rename(tmp, runsFile) == nil {
		runsN = len(lines)
	}
}

func copyRun(r *Run) Run {
	c := *r
	c.Steps = append([]Step(nil), r.Steps...)
	return c
}

// CurrentRun is the deploy running now, if any.
func CurrentRun() (Run, bool) {
	runsMu.Lock()
	defer runsMu.Unlock()
	if current == nil {
		return Run{}, false
	}
	return copyRun(current), true
}

// RecentRuns is an app's last n finished runs, newest first.
func RecentRuns(app string, n int) []Run {
	runsMu.Lock()
	defer runsMu.Unlock()
	loadRunsLocked()
	l := finished[app]
	out := []Run{}
	for i := len(l) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, copyRun(l[i]))
	}
	return out
}

// liveRunFor is the newest finished run of app that put the release built from sha live.
func liveRunFor(app, sha string) Run {
	runsMu.Lock()
	defer runsMu.Unlock()
	loadRunsLocked()
	l := finished[app]
	for i := len(l) - 1; i >= 0; i-- {
		if l[i].Outcome == "live" && sha != "" && strings.HasSuffix(l[i].Tag, "-"+sha) {
			return copyRun(l[i])
		}
	}
	return Run{}
}

// lastRunFor is the newest run of app for tag, running or finished.
func lastRunFor(app, tag string) (Run, bool) {
	runsMu.Lock()
	defer runsMu.Unlock()
	if current != nil && current.App == app && current.Tag == tag {
		return copyRun(current), true
	}
	loadRunsLocked()
	l := finished[app]
	for i := len(l) - 1; i >= 0; i-- {
		if l[i].Tag == tag {
			return copyRun(l[i]), true
		}
	}
	return Run{}, false
}

// ---------- why, in plain words ----------

var healthyWithin = regexp.MustCompile(`did not become healthy within (\d+)m?(\d*)s?`)

// plainReason turns what went wrong into a few words a person can act on.
func plainReason(err error) string {
	if err == nil {
		return ""
	}
	var lim *ghLimitError
	if errors.As(err, &lim) {
		return "GitHub limit reached"
	}
	if errors.Is(err, errJarNotUploaded) {
		return "File not uploaded yet"
	}
	e := err.Error()
	switch {
	case healthyWithin.MatchString(e):
		return "Didn't answer within " + waitWords(e)
	case strings.Contains(e, "checksum mismatch"):
		return "File didn't match its checksum"
	case strings.Contains(e, "no checksum"):
		return "Release has no checksum"
	case strings.Contains(e, "checksum"):
		return "Couldn't read the checksum"
	case strings.Contains(e, "serving \""):
		return "Site still shows the old version"
	case strings.Contains(e, "did not answer within 90 s"):
		return "New version didn't answer"
	case strings.Contains(e, "no asset matching"), strings.Contains(e, "locate asset"):
		return "Release has no file to install"
	case strings.Contains(e, "no release found"):
		return "No release found"
	case strings.Contains(e, "download"):
		return "Download failed"
	case strings.Contains(e, "handover"):
		return "Old copy wouldn't hand over"
	case strings.Contains(e, "caddy"):
		return "Couldn't move traffic"
	case strings.Contains(e, "restart"), strings.Contains(e, "start failed"):
		return "Wouldn't start"
	case strings.Contains(e, "install"), strings.Contains(e, "swap"), strings.Contains(e, "backup"):
		return "Couldn't put the file in place"
	case strings.Contains(e, "health check"):
		return "Didn't answer"
	}
	return "Didn't go live"
}

// waitWords is the wait in a "did not become healthy within 1m30s" error, as "90 s".
func waitWords(e string) string {
	m := healthyWithin.FindStringSubmatch(e)
	if m == nil {
		return "the wait"
	}
	var a, b int
	fmt.Sscan(m[1], &a)
	if m[2] != "" {
		fmt.Sscan(m[2], &b)
		return fmt.Sprintf("%d s", a*60+b)
	}
	return fmt.Sprintf("%d s", a)
}
