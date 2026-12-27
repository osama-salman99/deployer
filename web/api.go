package web

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/osama-salman99/deployer/engine"
)

// The page's API. Reads answer with an ETag, so the page's frequent polls cost an empty 304
// while nothing changed; changes answer a sentence when refused.

func handleOverview(w http.ResponseWriter, r *http.Request) {
	if !onlyGet(w, r) {
		return
	}
	writeFresh(w, r, engine.TheOverview())
}

// handlePushes is the record of finished pushes, newest first: ?before=<unix> for older
// ones, ?limit= (default 60, at most 500), ?service= for one app.
func handlePushes(w http.ResponseWriter, r *http.Request) {
	if !onlyGet(w, r) {
		return
	}
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 {
		limit = 60
	}
	if limit > 500 {
		limit = 500
	}
	pushes, more := engine.PushHistory(before, 0, limit, q.Get("service"))
	writeFresh(w, r, map[string]any{"pushes": pushes, "more": more})
}

// handleWeek is the last 7 days in the owner's days: ?tz=<IANA zone>, else ?off=<minutes east of UTC>.
func handleWeek(w http.ResponseWriter, r *http.Request) {
	if !onlyGet(w, r) {
		return
	}
	loc := time.UTC
	q := r.URL.Query()
	if z, err := time.LoadLocation(q.Get("tz")); err == nil && q.Get("tz") != "" {
		loc = z
	} else if off, err := strconv.Atoi(q.Get("off")); err == nil && off > -15*60 && off < 15*60 {
		loc = time.FixedZone("", off*60)
	}
	wk, err := engine.TheWeek(loc)
	if err != nil {
		http.Error(w, "Can't read the push record", http.StatusInternalServerError)
		return
	}
	writeFresh(w, r, wk)
}

func handleApp(w http.ResponseWriter, r *http.Request) {
	if !onlyGet(w, r) {
		return
	}
	d, ok := engine.TheApp(r.PathValue("name"))
	if !ok {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	writeFresh(w, r, d)
}

func handleRollbackCheck(w http.ResponseWriter, r *http.Request) {
	if !onlyGet(w, r) {
		return
	}
	p, err := engine.CheckRollback(r.PathValue("name"), r.URL.Query().Get("to"))
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, p)
}

// handleCommit is one release's full description, from its commit.
func handleCommit(w http.ResponseWriter, r *http.Request) {
	if !onlyGet(w, r) {
		return
	}
	n, err := engine.CommitNote(r.PathValue("name"), r.PathValue("sha"), r.URL.Query().Get("tag"))
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	writeJSON(w, http.StatusOK, n)
}

// readBody decodes a small JSON body into v (an empty body leaves v as it is).
func readBody(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return err
	}
	return json.Unmarshal(b, v)
}

// handleAppAction is every change to one app: POST install, rollback {to}, pause, resume,
// takedown; PUT settings with the app's settings.
func handleAppAction(w http.ResponseWriter, r *http.Request) {
	name, action := r.PathValue("name"), r.PathValue("action")
	method := http.MethodPost
	if action == "settings" {
		method = http.MethodPut
	}
	if !mutating(w, r, method) {
		return
	}
	// Who asked goes in the log, so "why did this app change?" has an answer: a rollback was
	// once undone by two taps nobody could tell apart from Deploy acting on its own.
	if action != "settings" {
		log.Printf("deployer: %q %q asked for from %s", name, action, client(r))
	}
	var err error
	switch action {
	case "install":
		err = engine.Install(name)
	case "rollback":
		var body struct {
			To string `json:"to"`
		}
		if readBody(r, &body) != nil {
			http.Error(w, "Not a rollback request", http.StatusBadRequest)
			return
		}
		var p engine.RollbackPlan
		if p, err = engine.Rollback(name, body.To); err == nil {
			writeJSON(w, http.StatusAccepted, p)
			return
		}
	case "pause":
		err = engine.Pause(name)
	case "resume":
		err = engine.Resume(name)
	case "takedown":
		steps, terr := engine.Decommission(name)
		if terr != nil {
			w.Header().Set("Cache-Control", "no-store")
			status := http.StatusInternalServerError
			msg := terr.Error()
			switch {
			case errors.Is(terr, engine.ErrBadInput):
				status, msg = http.StatusConflict, strings.TrimPrefix(msg, engine.ErrBadInput.Error()+": ")
			case errors.Is(terr, engine.ErrUnknown):
				status, msg = http.StatusNotFound, "Not found"
			case errors.Is(terr, engine.ErrWatching):
				status = http.StatusConflict
			}
			writeJSON(w, status, map[string]any{"error": msg, "steps": steps})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"steps": steps})
		return
	case "settings":
		var s engine.Service
		if readBody(r, &s) != nil {
			http.Error(w, "Those settings don't read", http.StatusBadRequest)
			return
		}
		err = engine.PutService(name, s)
	default:
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// client names what sent a request, from its User-Agent, without anything personal.
func client(r *http.Request) string {
	ua := r.UserAgent()
	switch {
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"):
		return "the page on an iPhone"
	case strings.HasPrefix(ua, "curl/"):
		return "a script (curl)"
	case strings.Contains(ua, "Mozilla/"):
		return "the page in a browser"
	case ua == "":
		return "a client that gave no name"
	}
	if i := strings.IndexAny(ua, " /"); i > 0 {
		ua = ua[:i]
	}
	if len(ua) > 24 {
		ua = ua[:24]
	}
	return "a program (" + strings.Map(func(c rune) rune {
		if c < 0x20 || c > 0x7e {
			return '?'
		}
		return c
	}, ua) + ")"
}

func handleAddApp(w http.ResponseWriter, r *http.Request) {
	if !mutating(w, r, http.MethodPost) {
		return
	}
	var s engine.Service
	if readBody(r, &s) != nil {
		http.Error(w, "Those settings don't read", http.StatusBadRequest)
		return
	}
	if err := engine.AddService(s); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func handleCancel(w http.ResponseWriter, r *http.Request) {
	if !mutating(w, r, http.MethodPost) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if err := engine.Cancel(id); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleSettings is GET (secrets masked) and PUT of the settings that are not one app.
func handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, engine.MaskedSettings())
		return
	}
	if !mutating(w, r, http.MethodPut) {
		return
	}
	st := engine.MaskedSettings() // a field left out keeps its saved value
	if readBody(r, &st) != nil {
		http.Error(w, "Those settings don't read", http.StatusBadRequest)
		return
	}
	if err := engine.PutSettings(st); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
