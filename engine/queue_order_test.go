package engine

import (
	"errors"
	"testing"
)

// An older release whose notice comes after a newer one went in must not take the app back.
func TestAnOlderReleaseNeverReplacesANewerOne(t *testing.T) {
	calls := stubDeployOnce(t, func(int) error { return nil })
	a := appAt(t, "ordered-app", "")
	queueConfig(t, a)
	if err := runJob(&Job{App: a.Name, Tag: "v12-new", Trigger: "release"}); err != nil || *calls != 1 {
		t.Fatalf("the newer release did not install: %v, %d installs", err, *calls)
	}
	for _, tag := range []string{"v11-late", "v12-new"} {
		for _, trigger := range []string{"release", "poll", "retry"} {
			if err := runJob(&Job{App: a.Name, Tag: tag, Trigger: trigger}); !errors.Is(err, errSuperseded) {
				t.Errorf("%s by %s after v12: %v, want it dropped", tag, trigger, err)
			}
		}
	}
	if *calls != 1 || deployedTag(a) != "v12-new" {
		t.Fatalf("%d installs, now at %s; want 1 at v12-new", *calls, deployedTag(a))
	}
	// A person may still go back, or put the same release in again.
	if err := runJob(&Job{App: a.Name, Tag: "v12-new", Trigger: "install"}); err != nil || *calls != 2 {
		t.Fatalf("a reinstall by hand did not run: %v, %d installs", err, *calls)
	}
	if err := runJob(&Job{App: a.Name, Tag: "v11-late", Trigger: "rollback"}); err != nil || deployedTag(a) != "v11-late" {
		t.Fatalf("a rollback by hand did not run: %v, at %s", err, deployedTag(a))
	}
	if err := runJob(&Job{App: a.Name, Tag: "v13-next", Trigger: "release"}); err != nil || deployedTag(a) != "v13-next" {
		t.Fatalf("the next release did not install: %v, at %s", err, deployedTag(a))
	}
}
