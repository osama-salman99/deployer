package deployer

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strconv"
	"time"
)

// The Activity page's "Last 7 days": how many pushes went live or failed each day,
// the typical push and where its time went, and the same figures for the 7 days
// before, so each can say whether it got better. Days are the owner's days (the
// page sends its time zone), and the whole record is read: the page itself loads
// only the newest pushes, too few to reach back two weeks.

// WeekDay is one day's count of pushes.
type WeekDay struct {
	At     int64 `json:"at"` // the day's start
	Live   int   `json:"live"`
	Failed int   `json:"failed"`
}

// WeekStats is one 7-day stretch.
type WeekStats struct {
	Live    int     `json:"live"`
	Failed  int     `json:"failed"`
	Typical float64 `json:"typical"` // median push to live, seconds
	Slow    float64 `json:"slow"`    // nine in ten were live within this
	// Where a typical push's time went: each stage's share of the middle half of
	// pushes by total time (summing every push let a few that queued for minutes
	// make waiting look like half of every push), applied to the typical push.
	Runner float64 `json:"runner"` // waiting for a build server
	Build  float64 `json:"build"`
	Line   float64 `json:"line"` // built, waiting to be installed
	Deploy float64 `json:"deploy"`
}

// Week is what /api/week answers.
type Week struct {
	Days []WeekDay `json:"days"` // the last 7, oldest first; the last is today
	This WeekStats `json:"this"`
	Prev WeekStats `json:"prev"`
}

// weekOf works the figures out from the recorded pushes, as of now in loc.
func weekOf(pushes []PushMetric, now time.Time, loc *time.Location) Week {
	n := now.In(loc)
	today := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
	starts := make([]int64, 15) // 14 days and the end of today
	for i := 0; i <= 14; i++ {
		starts[i] = today.AddDate(0, 0, i-13).Unix()
	}
	var days [14]WeekDay
	for i := range days {
		days[i].At = starts[i]
	}
	var lives [2][]PushMetric
	for _, m := range pushes {
		if m.At < starts[0] || m.At >= starts[14] {
			continue
		}
		i := sort.Search(14, func(i int) bool { return starts[i+1] > m.At })
		half := i / 7
		if m.Outcome != "live" {
			days[i].Failed++
			continue
		}
		days[i].Live++
		if m.TotalSec > 0 {
			lives[half] = append(lives[half], m)
		}
	}
	stats := func(h int) WeekStats {
		var s WeekStats
		for _, d := range days[h*7 : h*7+7] {
			s.Live += d.Live
			s.Failed += d.Failed
		}
		l := lives[h]
		if len(l) == 0 {
			return s
		}
		sort.Slice(l, func(a, b int) bool { return l[a].TotalSec < l[b].TotalSec })
		s.Typical = l[len(l)/2].TotalSec
		s.Slow = l[min(len(l)-1, len(l)*9/10)].TotalSec
		cut := 0
		if len(l) >= 4 {
			cut = len(l) / 4
		}
		var q, b, ln, d float64
		for _, m := range l[cut : len(l)-cut] {
			q += m.QueueSec
			b += m.BuildSec
			d += m.DeploySec
			ln += max(0, m.TotalSec-m.QueueSec-m.BuildSec-m.DeploySec)
		}
		if all := q + b + ln + d; all > 0 {
			s.Runner, s.Build, s.Line, s.Deploy = q/all*s.Typical, b/all*s.Typical, ln/all*s.Typical, d/all*s.Typical
		}
		return s
	}
	return Week{Days: days[7:], This: stats(1), Prev: stats(0)}
}

// readPushes is the whole push record, oldest first, each push once.
func readPushes() ([]PushMetric, error) {
	metricsMu.Lock()
	defer metricsMu.Unlock()
	f, err := os.Open(metricsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []PushMetric
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m PushMetric
		if json.Unmarshal(sc.Bytes(), &m) == nil && !seen[metricKey(m.Service, m.Run)] {
			seen[metricKey(m.Service, m.Run)] = true
			out = append(out, m)
		}
	}
	return out, sc.Err()
}

// HandleWeek answers GET /api/week?tz=<IANA zone>&off=<minutes east of UTC>: the
// zone names the owner's days; the offset is the fallback when the zone is unknown.
func HandleWeek(w http.ResponseWriter, r *http.Request) {
	loc := time.UTC
	if z, err := time.LoadLocation(r.URL.Query().Get("tz")); err == nil && r.URL.Query().Get("tz") != "" {
		loc = z
	} else if off, err := strconv.Atoi(r.URL.Query().Get("off")); err == nil && off > -15*60 && off < 15*60 {
		loc = time.FixedZone("", off*60)
	}
	pushes, err := readPushes()
	if err != nil {
		http.Error(w, "cannot read the push record", http.StatusInternalServerError)
		return
	}
	b, _ := json.Marshal(weekOf(pushes, time.Now(), loc))
	WriteRevalidated(w, r, "application/json", append(b, '\n'))
}
