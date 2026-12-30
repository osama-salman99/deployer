package engine

import (
	"testing"
	"time"
)

func TestPipelineFollowsAPushToLive(t *testing.T) {
	now := int64(1_800_000_000)
	at := func(sec int64) string { return time.Unix(now-sec, 0).UTC().Format(time.RFC3339) }
	run := func(status, concl string) repoBuilds {
		return repoBuilds{
			step:         "Build",
			buildStarted: now - 100,
			jobSec:       map[int64]float64{2: 30},
			runs: []ghRun{
				{HeadSHA: "abc1234ffff", Status: status, Conclusion: concl, StartedAt: at(120), UpdatedAt: at(60),
					HeadCommit: struct {
						Message string `json:"message"`
					}{"Fix the thing\n\nbody"}},
				{ID: 2, HeadSHA: "old0000", Status: "completed", Conclusion: "success", StartedAt: at(1000), UpdatedAt: at(900)},
				{HeadSHA: "old0001", Status: "completed", Conclusion: "success", StartedAt: at(2000), UpdatedAt: at(1960)},
			},
		}
	}
	// ahead is a push waiting for the build of the one before it.
	ahead := func(status string) repoBuilds {
		rb := run("queued", "")
		rb.runs[1].Status, rb.runs[1].Conclusion = status, ""
		return rb
	}
	cases := []struct {
		name  string
		rb    repoBuilds
		ds    deployState
		stage string
		show  bool
	}{
		{"building", run("in_progress", ""), deployState{tag: "v1-old0000"}, "building", true},
		{"built, deploy not started", run("completed", "success"), deployState{tag: "v1-old0000"}, "waiting", true},
		{"deploying", run("completed", "success"), deployState{tag: "v1-old0000", deploying: "v2-abc1234", since: now - 10}, "deploying", true},
		{"live just now", run("completed", "success"), deployState{tag: "v2-abc1234", liveAt: now - 30}, "live", true},
		{"released, build still finishing", run("in_progress", ""), deployState{tag: "v1-old0000", latest: "v2-abc1234", latestAt: now - 5}, "waiting", true},
		{"deploying, build still finishing", run("in_progress", ""), deployState{tag: "v1-old0000", deploying: "v2-abc1234", since: now - 10}, "deploying", true},
		{"live, build still finishing", run("in_progress", ""), deployState{tag: "v2-abc1234", liveAt: now - 3}, "live", true},
		{"same commit built again", run("in_progress", ""), deployState{tag: "v2-abc1234", liveAt: now - 3600}, "building", true},
		{"live long ago", run("completed", "success"), deployState{tag: "v2-abc1234", liveAt: now - 3600}, "live", false},
		{"build failed", run("completed", "failure"), deployState{tag: "v1-old0000"}, "build_failed", true},
		{"deploy failed, retrying", run("completed", "success"), deployState{tag: "v1-old0000", failedTag: "v2-abc1234"}, "deploy_failed", true},
	}
	for _, c := range cases {
		p, show := pipelineFor("svc", c.rb, c.ds, now)
		if p.Stage != c.stage || show != c.show {
			t.Errorf("%s: stage %q show %v, want %q %v", c.name, p.Stage, show, c.stage, c.show)
		}
	}
	// The version shows from the start: the next number while building, the tag's once released.
	versions := []struct {
		rb   repoBuilds
		ds   deployState
		want string
	}{
		{run("in_progress", ""), deployState{tag: "v41-old0000"}, "v42"},
		{run("in_progress", ""), deployState{tag: "v41-old0000", failedTag: "v42-old0001"}, "v43"},
		{run("completed", "success"), deployState{tag: "v41-old0000"}, "v42"},
		{run("completed", "success"), deployState{tag: "v41-old0000", deploying: "v42-abc1234", since: now}, "v42"},
		{run("completed", "failure"), deployState{tag: "v41-old0000"}, ""},
		{run("in_progress", ""), deployState{}, ""},
		// The release is out while GitHub still counts the build as running: it is this
		// build's own release, not the one before the next (Ride's v6 read "v7").
		{run("in_progress", ""), deployState{tag: "v5-old0000", deploying: "v6-abc1234", since: now - 10}, "v6"},
		{run("in_progress", ""), deployState{tag: "v6-abc1234", liveAt: now - 5}, "v6"},
		{run("in_progress", ""), deployState{tag: "v5-old0000", latest: "v6-abc1234", latestAt: now - 10}, "v6"},
		// The same commit built again makes a new release.
		{run("in_progress", ""), deployState{tag: "v6-abc1234", liveAt: now - 900, latest: "v6-abc1234", latestAt: now - 950}, "v7"},
		// A release not installed (waiting in line, or an older one put back) still has its number.
		{run("in_progress", ""), deployState{tag: "v5-old0001", latest: "v8-old0000", latestAt: now - 900}, "v9"},
		{run("completed", "success"), deployState{tag: "v5-old0001", latest: "v9-abc1234", latestAt: now - 70}, "v9"},
		// An older build still running takes the next number, until its release is out.
		{ahead("in_progress"), deployState{tag: "v5-old0001"}, "v7"},
		{ahead("in_progress"), deployState{tag: "v5-old0001", latest: "v6-old0000", latestAt: now - 10}, "v7"},
	}
	for i, c := range versions {
		if p, _ := pipelineFor("svc", c.rb, c.ds, now); p.Version != c.want {
			t.Errorf("version %d: %q, want %q", i, p.Version, c.want)
		}
	}
	p, _ := pipelineFor("svc", run("in_progress", ""), deployState{deploySec: 90}, now)
	if p.SHA != "abc1234" || p.Title != "Fix the thing" || p.Step != "Build" || p.TypicalDeploySec != 90 || p.BuildStarted != now-100 {
		t.Errorf("pipeline = %+v", p)
	}
	// The median of the two finished builds: 30 s of job time for the first (its
	// run's 100 s included waiting for a runner) and 40 s for the second, whose
	// job time is unknown. The running one does not count.
	if p.TypicalBuildSec != 40 {
		t.Errorf("typical build = %v, want 40", p.TypicalBuildSec)
	}
}

func TestSessionLinkFromCommitMessage(t *testing.T) {
	cases := map[string]string{
		"Fix it\n\nCo-Authored-By: Claude <noreply@anthropic.com>\nClaude-Session: https://claude.ai/code/session_01ExampleSessionId123": "session_01ExampleSessionId123",
		"Fix it\n\nClaude-Session: https://claude.ai/code/session_01A\n\nClaude-Session: https://claude.ai/code/session_01B\n":           "session_01B",
		"Fix it by hand": "",
		"See Claude-Session: https://claude.ai/code/session_01X in the text": "",
	}
	for msg, want := range cases {
		if got := sessionLink(msg); got != want {
			t.Errorf("sessionLink(%q) = %q, want %q", msg, got, want)
		}
	}
}

func TestCommitBodyUnwrapsAndDropsSignOffs(t *testing.T) {
	cases := map[string]string{
		"\nThe page waited for a\nfull reload.\n\n- one\n- two\n  wrapped\n\nCo-Authored-By: Claude <noreply@anthropic.com>\nClaude-Session: https://claude.ai/code/session_01A\n": "The page waited for a full reload.\n\n- one\n- two wrapped",
		"": "",
		"\nCo-Authored-By: Claude <noreply@anthropic.com>":           "",
		"\nNote: this stays, the paragraph has prose too\nafter it.": "Note: this stays, the paragraph has prose too after it.",
	}
	for rest, want := range cases {
		if got := commitBody(rest); got != want {
			t.Errorf("commitBody(%q) = %q, want %q", rest, got, want)
		}
	}
}
