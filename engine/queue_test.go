package engine

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The queue: one deploy at a time, one job per app, Deploy's own release last, and nothing
// dropped for being busy. These tests hold the worker still by keeping `running` set, so
// they see the line before it moves.

// holdWorker keeps the worker from taking jobs, and empties the line when the test ends.
func holdWorker(t *testing.T) {
	t.Helper()
	qmu.Lock()
	queue, queueHeld = nil, true
	qmu.Unlock()
	t.Cleanup(func() {
		qmu.Lock()
		queue, running, queueHeld = nil, nil, false
		qmu.Unlock()
	})
}

func queueConfig(t *testing.T, services ...Service) {
	t.Helper()
	mu.Lock()
	prev := cfg
	cfg = Config{Services: services}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); cfg = prev; mu.Unlock() })
}

func appAt(t *testing.T, name, unit string) Service {
	return Service{Name: name, Repo: "o/" + name, Unit: unit, Kind: KindJar, Target: filepath.Join(t.TempDir(), "app.jar"), Enabled: true}
}

func TestANewerReleaseTakesTheOlderOnesPlace(t *testing.T) {
	holdWorker(t)
	a, b := appAt(t, "a", ""), appAt(t, "b", "")
	queueConfig(t, a, b)
	Enqueue(a, "v1-aaa", "release", nil)
	Enqueue(b, "v7-bbb", "release", nil)
	Enqueue(a, "v2-ccc", "release", nil)
	Enqueue(a, "v1-aaa", "poll", nil) // older than what waits: changes nothing
	l := Line()
	if len(l) != 2 || l[0].App != "a" || l[0].Tag != "v2-ccc" || l[1].App != "b" {
		t.Fatalf("line %+v, want a v2 (in a's first place) then b", l)
	}
}

func TestAButtonPressReplacesWhatWaits(t *testing.T) {
	holdWorker(t)
	a := appAt(t, "a", "")
	queueConfig(t, a)
	Enqueue(a, "v9-new", "release", nil)
	Enqueue(a, "v5-old", "rollback", nil)
	Enqueue(a, "v10-newer", "release", nil) // automatic: must not undo the person's choice
	if l := Line(); len(l) != 1 || l[0].Tag != "v5-old" || l[0].Trigger != "rollback" {
		t.Fatalf("line %+v, want only the rollback to v5", l)
	}
}

func TestDeploysOwnReleaseWaitsForAnEmptyLine(t *testing.T) {
	holdWorker(t)
	self, a, b := appAt(t, "deploy", selfUnit), appAt(t, "a", ""), appAt(t, "b", "")
	queueConfig(t, self, a, b)
	Enqueue(self, "v81-d", "release", nil)
	Enqueue(a, "v2-a", "release", nil)
	Enqueue(b, "v3-b", "release", nil)
	l := Line()
	if len(l) != 3 || l[2].App != "deploy" || l[0].Pos != 1 || l[2].Pos != 3 {
		t.Fatalf("line %+v, want a, b, then deploy", l)
	}
	for _, want := range []string{"a", "b", "deploy"} {
		qmu.Lock()
		queueHeld = false
		j := nextLocked()
		queueHeld = true
		qmu.Unlock()
		if j == nil || j.App != want {
			t.Fatalf("out next: %+v, want %s", j, want)
		}
	}
}

func TestCancelTakesAJobOffTheLine(t *testing.T) {
	holdWorker(t)
	a := appAt(t, "a", "")
	queueConfig(t, a)
	var got error
	id := Enqueue(a, "v2-a", "release", func(err error) { got = err })
	if err := Cancel(id); err != nil || len(Line()) != 0 {
		t.Fatalf("cancel: %v, line %+v", err, Line())
	}
	time.Sleep(20 * time.Millisecond)
	if got != errCancelled {
		t.Fatalf("its waiter heard %v, want that it was taken off", got)
	}
	if err := Cancel(id); err == nil {
		t.Fatal("cancelling it twice worked")
	}
}

// With the worker free, a burst of releases for different apps runs one at a time, all of
// them, none dropped.
func TestTheWorkerRunsEveryJobOneAtATime(t *testing.T) {
	stubNotify(t)
	var mu2 sync.Mutex
	inside, most, ran := 0, 0, map[string]bool{}
	stubDeployOnce(t, func(int) error { return nil })
	prev := deployOnce
	deployOnce = func(s Service, tag string) error {
		mu2.Lock()
		inside++
		if inside > most {
			most = inside
		}
		mu2.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu2.Lock()
		inside--
		ran[s.Name] = true
		mu2.Unlock()
		return prev(s, tag)
	}
	var apps []Service
	for _, n := range []string{"q1", "q2", "q3", "q4", "q5"} {
		apps = append(apps, appAt(t, n, ""))
	}
	queueConfig(t, apps...)
	// Ended, not only installed: a job still writes its records after the install, into folders the test removes.
	ended := 0
	for _, s := range apps {
		Enqueue(s, "v1-abc", "release", func(error) { mu2.Lock(); ended++; mu2.Unlock() })
	}
	waitFor(t, "every job to end", func() bool {
		mu2.Lock()
		defer mu2.Unlock()
		return ended == len(apps) && len(ran) == len(apps) && len(Line()) == 0
	})
	if most != 1 {
		t.Fatalf("%d deploys ran at once, want 1", most)
	}
}

// A release that waited while its app was paused is not installed when its turn comes.
func TestAPausedAppSkipsItsTurn(t *testing.T) {
	calls := stubDeployOnce(t, func(int) error { return nil })
	a := appAt(t, "paused-app", "")
	queueConfig(t, a)
	write(t, holdTagPath(a), "v1-held")
	err := runJob(&Job{App: a.Name, Tag: "v2-new", Trigger: "release"})
	if err == nil || *calls != 0 {
		t.Fatalf("a paused app ran its turn: %v, %d installs", err, *calls)
	}
	if err := runJob(&Job{App: a.Name, Tag: "v1-held", Trigger: "rollback"}); err != nil || *calls == 0 {
		t.Fatalf("the rollback it is held for did not run: %v", err)
	}
}
