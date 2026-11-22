package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A release followed within minutes by the next one used to vanish from the history:
// only the newest build was ever recorded.
func TestMetricsRecordAReleaseTheNextOneOvertook(t *testing.T) {
	now := int64(1_800_000_000)
	at := func(sec int64) string { return time.Unix(now-sec, 0).UTC().Format(time.RFC3339) }
	dir := t.TempDir()
	metricsFile, runsFile = filepath.Join(dir, "m.jsonl"), filepath.Join(dir, "r.jsonl")
	metricsSeen, finished = nil, nil
	t.Cleanup(func() { metricsSeen, finished = nil, nil })
	run := Run{ID: 1, App: "svc", Tag: "v83-aaa1111", Outcome: "live", StartedAt: (now - 100) * 1000, EndedAt: (now - 98) * 1000}
	b, _ := json.Marshal(run)
	os.WriteFile(runsFile, append(b, '\n'), 0o644)

	rb := repoBuilds{runs: []ghRun{
		{ID: 9, HeadSHA: "bbb2222ffff", Status: "completed", Conclusion: "success", StartedAt: at(60), UpdatedAt: at(20)},
		{ID: 8, HeadSHA: "aaa1111ffff", Status: "completed", Conclusion: "success", Event: "push", StartedAt: at(140), UpdatedAt: at(105),
			HeadCommit: struct {
				Message string `json:"message"`
			}{"Week chart bars\n\nbody"}},
		{ID: 7, HeadSHA: "ccc3333ffff", Status: "completed", Conclusion: "failure", StartedAt: at(300), UpdatedAt: at(250)},
	}}
	recordEarlier("svc", rb, now)
	recordEarlier("svc", rb, now) // never twice
	got, _ := readPushes()
	if len(got) != 1 {
		t.Fatalf("recorded %d pushes, want only the overtaken release: %+v", len(got), got)
	}
	m := got[0]
	if m.Tag != "v83-aaa1111" || m.Run != 8 || m.At != now-98 || m.TotalSec != 42 || m.DeploySec != 2 || m.Title != "Week chart bars" || m.Outcome != "live" {
		t.Errorf("metric = %+v", m)
	}
}
