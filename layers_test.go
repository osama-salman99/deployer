package main

import (
	"regexp"
	"strings"
	"testing"
)

// Nothing blinks as it moves. For as long as a transform, a fade or a filter runs, the browser lifts the part out of the page
// onto a drawing of its own, with whatever lies over it on another, and puts it all back at the end; on a tablet each new
// drawing is missing for a frame or more. So a part either keeps a drawing of its own for good (will-change), or moves by a
// number registered at the top of the styles, which only paints.
var (
	// Large or always moving: each has a will-change from the moment it is there.
	ownLayer = []string{".navpill", ".navink", ".lane .trail", ".lane .chipb", ".page", ".back", ".toast", "#toast", ".scrim", ".sheet"}
	// Endless ones would have the page paint for hours; the tab change moves pictures of the page, not the page.
	mayLift = map[string]bool{"pulse": true, "spin": true, "tab-out": true, "tab-in": true}

	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	styleRule  = regexp.MustCompile(`([^{};]+)\{([^{}]*)\}`)
	transition = regexp.MustCompile(`(?:^|[\s;])transition\s*:([^;}]*)`)
	liftedName = regexp.MustCompile(`(?:^|[\s,])(all|transform|opacity|filter|scale|translate|rotate)\s`)
	numberName = regexp.MustCompile(`(--[-a-z]+)\s+(?:var\(|\.)`)
	keyframes  = regexp.MustCompile(`@keyframes\s+([-\w]+)\s*\{((?:[^{}]*\{[^{}]*\})*)`)
	liftedProp = regexp.MustCompile(`[\s{;](transform|opacity|filter|scale|translate|rotate)\s*:`)
	scriptMove = regexp.MustCompile(`\{[^{}]*\b(transform|opacity|filter|scale|translate|rotate): [^{}]*\}, \{`)
)

func readStatic(t *testing.T, name string) string {
	t.Helper()
	data, err := staticFS.ReadFile("static/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return cssComment.ReplaceAllString(string(data), "")
}

func hasOwnLayer(sel string) bool {
	for _, own := range ownLayer {
		if strings.Contains(sel, own) {
			return true
		}
	}
	return false
}

func TestNothingIsLiftedOutOfThePageToMove(t *testing.T) {
	for _, name := range []string{"index.html", "404.html", "noaccess.html"} {
		page := readStatic(t, name)
		for _, m := range styleRule.FindAllStringSubmatch(page, -1) {
			tr := transition.FindStringSubmatch(m[2])
			if tr == nil {
				continue
			}
			if liftedName.MatchString(tr[1] + " ") {
				for _, sel := range strings.Split(m[1], ",") {
					if !hasOwnLayer(sel) {
						t.Errorf("%s: %s moves by %q; use --press, --show, --turn or --slide-x", name, strings.TrimSpace(sel), strings.TrimSpace(tr[1]))
					}
				}
			}
			for _, n := range numberName.FindAllStringSubmatch(tr[1], -1) {
				if !strings.Contains(page, "@property "+n[1]+" { syntax:") {
					t.Errorf("%s: %s is not registered: it would jump instead of move", name, n[1])
				}
			}
		}
		for _, m := range keyframes.FindAllStringSubmatch(page, -1) {
			if liftedProp.MatchString(m[2]) && !mayLift[m[1]] {
				t.Errorf("%s: @keyframes %s moves by transform or opacity; use a registered number", name, m[1])
			}
		}
		if m := scriptMove.FindString(page); m != "" {
			t.Errorf("%s: a script moves something by transform or opacity (%s); use '--show'", name, m)
		}
	}
}
