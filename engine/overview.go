package engine

import (
	"sort"
	"time"
)

// What the page shows, worked out here so the page only draws.

// AppView is one app on the page.
type AppView struct {
	Name       string  `json:"name"`
	Repo       string  `json:"repo"`
	PublicURL  string  `json:"public_url"`
	Label      string  `json:"label,omitempty"`
	Enabled    bool    `json:"enabled"`
	Tag        string  `json:"tag"`
	Version    string  `json:"version"`
	DeployedAt int64   `json:"deployed_at"`
	DeploySec  float64 `json:"deploy_sec"`
	Latest     string  `json:"latest"`
	Behind     bool    `json:"behind"` // a newer release is out and not paused
	LatestErr  string  `json:"latest_err,omitempty"`
	// State is one word for the app: live, deploying, queued, failed (given up), retrying,
	// paused, down (not answering), off.
	State       string         `json:"state"`
	Healthy     bool           `json:"healthy"`
	HasHealth   bool           `json:"has_health"`
	UnitState   string         `json:"unit_state"`
	Failed      *FailedView    `json:"failed"`
	Held        string         `json:"held"`
	HeldVersion string         `json:"held_version"`
	Waiting     string         `json:"waiting,omitempty"` // a newer release that a hold keeps off
	Copies      string         `json:"copies"`
	CopiesWhy   string         `json:"copies_why,omitempty"`
	Slot        string         `json:"slot,omitempty"`
	Deploying   *DeployingView `json:"deploying"`
	QueuePos    int            `json:"queue_pos"`
}

// FailedView is a release that did not come up.
type FailedView struct {
	Tag       string `json:"tag"`
	Version   string `json:"version"`
	Attempts  int    `json:"attempts"`
	Permanent bool   `json:"permanent"`
	NextRetry int64  `json:"next_retry"`
	Why       string `json:"why"`
}

// DeployingView is the deploy running for an app.
type DeployingView struct {
	Tag   string `json:"tag"`
	Since int64  `json:"since"` // ms
	Step  string `json:"step"`  // the step's label
}

func appView(s Service, line []Queued, cur *Run) AppView {
	p, _ := sampled(s.Name)
	tag := deployedTag(s)
	v := AppView{
		Name: s.Name, Repo: s.Repo, PublicURL: s.PublicURL, Label: s.Label, Enabled: s.Enabled, Tag: tag,
		Version: versionOf(tag), DeploySec: lastDeploySec(s), Latest: p.latest.Tag, LatestErr: p.latest.Err,
		Healthy: p.healthy, HasHealth: s.HealthURL != "", UnitState: p.unit, Held: heldTag(s),
		QueuePos: queuePos(line, s.Name),
	}
	if t := deployedAtTime(s); !t.IsZero() {
		v.DeployedAt = t.Unix()
	}
	v.HeldVersion = versionOf(v.Held)
	if st, ok := storedService(s.Name); ok {
		v.Copies, v.CopiesWhy = Copies(st)
		if st.Slots {
			v.Slot = activeSlot(st)
		}
	}
	if rec, ok := readFailure(s); ok && rec.Tag != tag && (v.Latest == "" || rec.Tag == v.Latest) {
		f := &FailedView{Tag: rec.Tag, Version: versionOf(rec.Tag), Attempts: rec.Attempts, Permanent: rec.permanent()}
		if !rec.NextRetry.IsZero() {
			f.NextRetry = rec.NextRetry.Unix()
		}
		if r, ok := lastRunFor(s.Name, rec.Tag); ok {
			f.Why = r.Why
		}
		v.Failed = f
	}
	if d, ok := Deploying(s.Name); ok {
		v.Deploying = &DeployingView{Tag: d.Tag, Since: d.Since.UnixMilli()}
		if cur != nil && cur.App == s.Name {
			v.Deploying.Since = cur.StartedAt
			for _, st := range cur.Steps {
				if st.End == 0 {
					v.Deploying.Step = st.Label
				}
			}
		}
	}
	newer := tag != "" && v.Latest != "" && v.Latest != tag && tagNum(v.Latest) > tagNum(tag)
	v.Behind = newer && v.Held == ""
	if newer && v.Held != "" {
		v.Waiting = versionOf(v.Latest)
	}
	switch {
	case !s.Enabled:
		v.State = "off"
	case v.Deploying != nil:
		v.State = "deploying"
	case v.QueuePos > 0:
		v.State = "queued"
	case v.Failed != nil && v.Failed.Permanent:
		v.State = "failed"
	case v.Failed != nil:
		v.State = "retrying"
	case v.Held != "":
		v.State = "paused"
	case p.at.IsZero():
		v.State = "live" // not sampled yet: say nothing alarming
	case s.Unit != "" && p.unit != "active", s.HealthURL != "" && !p.healthy:
		v.State = "down"
	default:
		v.State = "live"
	}
	return v
}

// PushView is one push on its way, as the page draws it: the Pipeline Health also reads,
// plus where it waits in line and the steps of its deploy.
type PushView struct {
	Pipeline
	QueuePos int    `json:"queue_pos"`
	Attempt  int    `json:"attempt"`
	Why      string `json:"why,omitempty"`
	Steps    []Step `json:"steps"`
}

// Overview is the page's whole first screen.
type Overview struct {
	Version           string     `json:"version"`
	InCharge          string     `json:"in_charge"`
	Active            bool       `json:"active"`
	GitHubPausedUntil int64      `json:"github_paused_until"`
	Apps              []AppView  `json:"apps"`
	Pushes            []PushView `json:"pushes"`
	Queue             []Queued   `json:"queue"`
}

// Version is this build's version, set by main.
var Version = "dev"

// TheOverview builds the page's first screen. It reads files and memory only.
func TheOverview() Overview {
	line := Line()
	var cur *Run
	if r, ok := CurrentRun(); ok {
		cur = &r
	}
	o := Overview{Version: Version, InCharge: InCharge(), Active: active(), Queue: line,
		Apps: []AppView{}, Pushes: []PushView{}}
	if t := GitHubPausedUntil(); !t.IsZero() {
		o.GitHubPausedUntil = t.Unix()
	}
	for _, s := range Get().Services {
		o.Apps = append(o.Apps, appView(s, line, cur))
	}
	sort.Slice(o.Apps, func(i, j int) bool { return o.Apps[i].Name < o.Apps[j].Name })
	for _, p := range Pipelines() {
		v := PushView{Pipeline: p, QueuePos: queuePos(line, p.Name), Steps: []Step{}}
		if p.Tag != "" {
			if r, ok := lastRunFor(p.Name, p.Tag); ok && (p.Stage == "deploying" || p.Stage == "deploy_failed" || p.Stage == "live") {
				v.Attempt, v.Why = r.Attempt, r.Why
				for _, st := range r.Steps {
					if st.Attempt == r.Attempt {
						v.Steps = append(v.Steps, st)
					}
				}
			}
		}
		if p.Stage == "waiting" && cur != nil && cur.App == p.Name && (p.Tag == "" || cur.Tag == p.Tag) {
			// The webhook came and its deploy just started, a moment before the mark says so.
			v.Attempt = cur.Attempt
		}
		o.Pushes = append(o.Pushes, v)
	}
	return o
}

// AppDetail is what the app sheet shows.
type AppDetail struct {
	App      AppView      `json:"app"`
	Releases []PushRecord `json:"releases"`
	Runs     []Run        `json:"runs"`
	Settings Service      `json:"settings"`
}

// TheApp is one app's sheet.
func TheApp(name string) (AppDetail, bool) {
	s, ok := Find(name)
	if !ok {
		return AppDetail{}, false
	}
	st, _ := storedService(name)
	line := Line()
	var cur *Run
	if r, ok := CurrentRun(); ok {
		cur = &r
	}
	d := AppDetail{App: appView(s, line, cur), Runs: RecentRuns(name, 10), Settings: st, Releases: []PushRecord{}}
	recs, _ := PushHistory(0, 0, 200, name)
	for _, r := range recs {
		if r.Outcome == "live" && r.Tag != "" && len(d.Releases) < 20 {
			d.Releases = append(d.Releases, r)
		}
	}
	return d, true
}

// PushRecord is a finished push from the record, with its version.
type PushRecord struct {
	PushMetric
	Version string `json:"version,omitempty"`
}

// PushHistory is the record's pushes, newest first: those finished before `before` (Unix
// seconds; 0 = now) and at or after `since`, at most limit, for one app or all. more says
// whether older ones exist.
func PushHistory(before, since int64, limit int, app string) (out []PushRecord, more bool) {
	all, err := readPushes()
	if err != nil {
		return []PushRecord{}, false
	}
	repos := map[string]string{}
	for _, s := range Get().Services {
		repos[s.Name] = s.Repo
	}
	out = []PushRecord{}
	for i := len(all) - 1; i >= 0; i-- {
		m := all[i]
		if (app != "" && m.Service != app) || (before > 0 && m.At >= before) || m.At < since {
			continue
		}
		if limit > 0 && len(out) >= limit {
			return out, true
		}
		m.Repo = repos[m.Service]
		out = append(out, PushRecord{PushMetric: m, Version: versionOf(m.Tag)})
	}
	return out, false
}

// TheWeek is the 7-day summary in loc.
func TheWeek(loc *time.Location) (Week, error) {
	pushes, err := readPushes()
	if err != nil {
		return Week{}, err
	}
	return weekOf(pushes, time.Now(), loc), nil
}
