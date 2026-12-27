package engine

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// A release's full description is its commit message. The history keeps only the title,
// so the rest is asked from GitHub when someone opens a release, and kept: a commit never
// changes.

// Note is a commit's message split for the page, and where GitHub has it now: a release made
// before its repo's history was rewritten kept its version number but got a new commit id.
type Note struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	SHA   string `json:"sha"`
	Tag   string `json:"tag,omitempty"` // "" when GitHub no longer has the release
}

var (
	notesMu sync.Mutex
	notes   = map[string]Note{}
	shaOK   = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	tagOK   = regexp.MustCompile(`^(v[0-9]{1,9}-)[0-9a-f]{7,40}$`)
)

const notesKeep = 500

// CommitNote is the message of the commit sha in app's repo. With the release's tag it also
// says which tag GitHub has for that version, and follows it when the commit's id changed.
func CommitNote(app, sha, tag string) (Note, error) {
	s, ok := Find(app)
	if !ok {
		return Note{}, ErrUnknown
	}
	if !shaOK.MatchString(sha) || (tag != "" && !tagOK.MatchString(tag)) {
		return Note{}, fmt.Errorf("%w: not a commit", ErrBadInput)
	}
	k := s.Repo + "@" + sha + "@" + tag
	notesMu.Lock()
	n, ok := notes[k]
	notesMu.Unlock()
	if ok {
		return n, nil
	}
	// Both questions at once, so the description doesn't wait for the tag.
	type found struct {
		tag string
		err error
	}
	now := make(chan found, 1)
	go func() {
		t, err := tagNow(s.Repo, tag)
		now <- found{t, err}
	}()
	msg, err := commitMessage(s.Repo, sha)
	rel := <-now
	if _, moved, _ := strings.Cut(rel.tag, "-"); ghMissing(err) && moved != "" && moved != sha {
		sha = moved
		msg, err = commitMessage(s.Repo, sha)
	}
	if err != nil {
		if ghMissing(err) {
			return Note{}, ErrUnknown
		}
		return Note{}, err
	}
	n = noteOf(msg)
	n.SHA, n.Tag = sha, rel.tag
	if rel.err != nil { // not known this time: offer the tag as it was, and ask again next time
		n.Tag = tag
		return n, nil
	}
	notesMu.Lock()
	if len(notes) >= notesKeep {
		notes = map[string]Note{}
	}
	notes[k] = n
	notesMu.Unlock()
	return n, nil
}

func commitMessage(repo, sha string) (string, error) {
	var c struct {
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	_, _, err := ghGet(fmt.Sprintf("https://api.github.com/repos/%s/commits/%s", repo, sha), "", &c)
	return c.Commit.Message, err
}

// tagNow is the tag GitHub has for the version in tag: the same one, or the one that took its
// number when the history was rewritten; "" when there is none.
func tagNow(repo, tag string) (string, error) {
	m := tagOK.FindStringSubmatch(tag)
	if m == nil {
		return "", nil
	}
	var refs []struct {
		Ref string `json:"ref"`
	}
	if _, _, err := ghGet(fmt.Sprintf("https://api.github.com/repos/%s/git/matching-refs/tags/%s", repo, m[1]), "", &refs); err != nil {
		return "", err
	}
	got := ""
	for _, r := range refs {
		t := strings.TrimPrefix(r.Ref, "refs/tags/")
		if t == tag {
			return tag, nil
		}
		if tagOK.MatchString(t) {
			got = t
		}
	}
	return got, nil
}

// noteOf splits a commit message into its title and its body without the trailers
// (Co-Authored-By and the like).
func noteOf(msg string) Note {
	title, rest, _ := strings.Cut(strings.ReplaceAll(msg, "\r\n", "\n"), "\n")
	return Note{Title: strings.TrimSpace(title), Body: commitBody(rest)}
}
