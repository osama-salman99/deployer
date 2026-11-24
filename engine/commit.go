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

// Note is a commit's message split for the page.
type Note struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

var (
	notesMu sync.Mutex
	notes   = map[string]Note{}
	shaOK   = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

const notesKeep = 500

// CommitNote is the message of the commit sha in app's repo.
func CommitNote(app, sha string) (Note, error) {
	s, ok := Find(app)
	if !ok {
		return Note{}, ErrUnknown
	}
	if !shaOK.MatchString(sha) {
		return Note{}, fmt.Errorf("%w: not a commit", ErrBadInput)
	}
	k := s.Repo + "@" + sha
	notesMu.Lock()
	n, ok := notes[k]
	notesMu.Unlock()
	if ok {
		return n, nil
	}
	var c struct {
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if _, _, err := ghGet(fmt.Sprintf("https://api.github.com/repos/%s/commits/%s", s.Repo, sha), "", &c); err != nil {
		if ghMissing(err) {
			return Note{}, ErrUnknown
		}
		return Note{}, err
	}
	n = noteOf(c.Commit.Message)
	notesMu.Lock()
	if len(notes) >= notesKeep {
		notes = map[string]Note{}
	}
	notes[k] = n
	notesMu.Unlock()
	return n, nil
}

// noteOf splits a commit message into its title and its body without the trailers
// (Co-Authored-By and the like).
func noteOf(msg string) Note {
	title, rest, _ := strings.Cut(strings.ReplaceAll(msg, "\r\n", "\n"), "\n")
	return Note{Title: strings.TrimSpace(title), Body: commitBody(rest)}
}
