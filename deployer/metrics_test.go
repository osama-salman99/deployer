package deployer

import (
	"encoding/json"
	"net/http/httptest"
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

	rec := httptest.NewRecorder()
	HandleDeployMetrics(rec, httptest.NewRequest("GET", "/api/deploy-metrics?service=svc", nil))
	var got []PushMetric
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 3 || got[0].Run != 9 || got[0].Repo != "owner/svc" {
		t.Errorf("served %s", rec.Body.String())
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

	rec := httptest.NewRecorder()
	HandleDeployMetrics(rec, httptest.NewRequest("GET", "/api/deploy-metrics?service=svc", nil))
	var got []PushMetric
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 2 {
		t.Errorf("served %d pushes, want 2: %s", len(got), rec.Body.String())
	}
	// The median of 25 and 40 (one each) is 40; counting 25 twice would make it 25.
	if b, _ := Estimates("svc"); b != 40 {
		t.Errorf("build estimate = %v, want 40", b)
	}
}

// The page polls the record every 30 s; while no push has finished it gets a
// bare 304 instead of the whole record again.
func TestMetricsAnswerAnUnchangedRecordWith304(t *testing.T) {
	metricsFile = filepath.Join(t.TempDir(), "m.jsonl")
	metricsSeen = nil
	appendMetric(PushMetric{At: 1_800_000_000, Service: "svc", Run: 1, Outcome: "live", TotalSec: 30})
	get := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/deploy-metrics", nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		HandleDeployMetrics(rec, req)
		return rec
	}
	first := get("")
	tag := first.Header().Get("ETag")
	if first.Code != 200 || tag == "" || first.Body.Len() == 0 {
		t.Fatalf("first answer %d, ETag %q", first.Code, tag)
	}
	// Cloudflare hands the tag on as a weak one after compressing the reply.
	if again := get("W/" + tag); again.Code != 304 || again.Body.Len() != 0 {
		t.Errorf("unchanged record: %d with %d bytes, want an empty 304", again.Code, again.Body.Len())
	}
	appendMetric(PushMetric{At: 1_800_000_100, Service: "svc", Run: 2, Outcome: "live", TotalSec: 40})
	if changed := get(tag); changed.Code != 200 || changed.Header().Get("ETag") == tag {
		t.Errorf("after a new push: %d, same tag %v", changed.Code, changed.Header().Get("ETag") == tag)
	}
}

// The Activity page asks for one day at a time when that day lies beyond the newest
// pushes it loaded: since is included, until is not.
func TestMetricsServeOneStretchOfTime(t *testing.T) {
	metricsFile = filepath.Join(t.TempDir(), "m.jsonl")
	metricsSeen = nil
	for i, at := range []int64{1_000, 1_999, 2_000, 2_500, 3_000} {
		appendMetric(PushMetric{At: at, Service: "svc", Run: int64(i + 1), Outcome: "live", TotalSec: 30})
	}
	rec := httptest.NewRecorder()
	HandleDeployMetrics(rec, httptest.NewRequest("GET", "/api/deploy-metrics?since=2000&until=3000", nil))
	var got []PushMetric
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 2 || got[0].At != 2_500 || got[1].At != 2_000 {
		t.Fatalf("served %s, want the pushes at 2500 and 2000, newest first", rec.Body.String())
	}
}
