package deployer

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A failed build says which step it stopped at, asked of GitHub once per run; a
// cancelled one says it was cancelled rather than failed.
func TestAFailedBuildSaysWhereItStopped(t *testing.T) {
	resetGitHubLimit(t)
	var asks int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/actions/runs":
			w.Write([]byte(`{"workflow_runs":[{"id":9,"head_sha":"abc1234fff","status":"completed","conclusion":"failure","run_started_at":"2026-11-17T12:00:00Z","updated_at":"2026-11-17T12:01:00Z","head_commit":{"message":"Try a thing"}}]}`))
		case "/repos/o/r/actions/runs/9/jobs":
			atomic.AddInt32(&asks, 1)
			w.Write([]byte(`{"jobs":[{"status":"completed","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"Run ./gradlew build","status":"completed","conclusion":"failure"},{"name":"Publish","status":"completed","conclusion":"skipped"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	toServer(t, srv)
	buildsMu.Lock()
	delete(builds, "o/r")
	buildsMu.Unlock()

	refreshBuilds("o/r")
	refreshBuilds("o/r")
	buildsMu.Lock()
	rb := *builds["o/r"]
	buildsMu.Unlock()
	p, _ := pipelineFor("svc", rb, deployState{tag: "v1-old0000"}, time.Date(2026, 11, 17, 12, 2, 0, 0, time.UTC).Unix())
	if p.Stage != "build_failed" || p.Step != "./gradlew build" || p.Conclusion != "failure" {
		t.Fatalf("failed build: stage %q step %q conclusion %q, want build_failed at ./gradlew build", p.Stage, p.Step, p.Conclusion)
	}
	if n := atomic.LoadInt32(&asks); n != 1 {
		t.Fatalf("asked GitHub about the failed run %d times, want once", n)
	}

	rb.runs[0].Conclusion = "cancelled"
	rb.failedRun, rb.failedStep = 0, ""
	p, _ = pipelineFor("svc", rb, deployState{tag: "v1-old0000"}, time.Date(2026, 11, 17, 12, 2, 0, 0, time.UTC).Unix())
	if p.Stage != "build_failed" || p.Conclusion != "cancelled" || p.Step != "" {
		t.Fatalf("cancelled build: stage %q conclusion %q step %q", p.Stage, p.Conclusion, p.Step)
	}
}
