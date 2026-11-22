package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMetricsRecordEachFinishedPushOnce(t *testing.T) {
	now := int64(1_800_000_000)
	at := func(sec int64) string { return time.Unix(now-sec, 0).UTC().Format(time.RFC3339) }
	metricsFile = filepath.Join(t.TempDir(), "m.jsonl")
	metricsSeen = nil
	rb := repoBuilds{
		runs: []ghRun{{ID: 7, HeadSHA: "abc1234ffff", Status: "completed", Conclusion: "success", Event: "push",
			StartedAt: at(160), UpdatedAt: at(20)}},
		jobSec:   map[int64]float64{7: 25},
		jobStart: map[int64]int64{7: now - 60},
	}
	live := deployState{tag: "v9-abc1234", liveAt: now - 30, deploySec: 5}

	m, ok := metricFor("svc", rb, live, now)
	if !ok {
		t.Fatal("a live push was not recorded")
	}
	// Run start 160 s ago, job start 60 s ago, live 30 s ago.
	if m.TotalSec != 130 || m.QueueSec != 100 || m.BuildSec != 25 || m.DeploySec != 5 || m.Outcome != "live" || m.Tag != "v9-abc1234" {
		t.Errorf("metric = %+v", m)
	}
	// Still building, or released and not yet live: nothing to record.
	if _, ok := metricFor("svc", rb, deployState{tag: "v8-old0000"}, now); ok {
		t.Error("recorded a push that is not live yet")
	}
	// Live but GitHub has not given the job time yet: wait, unless it is old.
	noJob := rb
	noJob.jobSec = nil
	if _, ok := metricFor("svc", noJob, live, now); ok {
		t.Error("recorded a push before its build time was known")
	}

	appendMetric(m)
	appendMetric(m)
	metricsSeen = nil // as after a restart
	appendMetric(m)
	b, _ := os.ReadFile(metricsFile)
	if n := strings.Count(string(b), "\n"); n != 1 {
		t.Fatalf("file has %d lines, want 1", n)
	}

	// The estimate follows the recorded pushes as they come in.
	if b, d := Estimates("svc"); b != 25 || d != 5 {
		t.Errorf("estimates = %v %v, want 25 5", b, d)
	}
	m2 := m
	m2.Run, m2.BuildSec, m2.DeploySec = 8, 40, 9
	appendMetric(m2)
	m3 := m2
	m3.Run = 9
	appendMetric(m3)
	if b, d := Estimates("svc"); b != 40 || d != 9 {
		t.Errorf("estimates after two slower pushes = %v %v, want 40 9", b, d)
	}

	if strings.Contains(string(b), `"repo"`) {
		t.Error("the repo was stored; it should only be added when served")
	}
	mu.Lock()
	saved := cfg
	cfg = Config{Services: []Service{{Name: "svc", Repo: "owner/svc"}}}
	mu.Unlock()
	defer func() { mu.Lock(); cfg = saved; mu.Unlock() }()

	got, more := PushHistory(0, 0, 10, "svc")
	if len(got) != 3 || got[0].Run != 9 || got[0].Repo != "owner/svc" || more {
		t.Errorf("served %+v (more %v)", got, more)
	}
}

// At the switch-over from Health, both apps wrote the same push to the file.
// Such a push is served once and counts once in the estimates.
func TestMetricsCountAPushWrittenTwiceOnce(t *testing.T) {
	metricsFile = filepath.Join(t.TempDir(), "m.jsonl")
	metricsSeen = nil
	line := func(run int64, build float64) string {
		b, _ := json.Marshal(PushMetric{At: 1_800_000_000 + run, Service: "svc", Run: run, Outcome: "live", BuildSec: build, DeploySec: 5, TotalSec: build + 5})
		return string(b) + "\n"
	}
	os.WriteFile(metricsFile, []byte(line(1, 25)+line(1, 25)+line(2, 40)), 0o644)

	if got, _ := PushHistory(0, 0, 10, "svc"); len(got) != 2 {
		t.Errorf("served %d pushes, want 2: %+v", len(got), got)
	}
	// The median of 25 and 40 (one each) is 40; counting 25 twice would make it 25.
	if b, _ := Estimates("svc"); b != 40 {
		t.Errorf("build estimate = %v, want 40", b)
	}
}

// The page loads older pushes in pages: before is not included, and more says whether
// anything older is left.
func TestHistoryPagesBackInTime(t *testing.T) {
	metricsFile = filepath.Join(t.TempDir(), "m.jsonl")
	metricsSeen = nil
	for i, at := range []int64{1_000, 1_999, 2_000, 2_500, 3_000} {
		appendMetric(PushMetric{At: at, Service: "svc", Run: int64(i + 1), Outcome: "live", TotalSec: 30, Tag: fmt.Sprintf("v%d-abc", i+1)})
	}
	got, more := PushHistory(3_000, 0, 2, "")
	if len(got) != 2 || got[0].At != 2_500 || got[1].At != 2_000 || !more || got[0].Version != "v4" {
		t.Fatalf("first page %+v more=%v, want 2500 and 2000 (v4 first) with more", got, more)
	}
	got, more = PushHistory(2_000, 0, 2, "")
	if len(got) != 2 || got[1].At != 1_000 || more {
		t.Fatalf("last page %+v more=%v, want 1999 and 1000 and nothing more", got, more)
	}
}
