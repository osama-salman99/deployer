package engine

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// The deploy queue. Every release, retry and button press becomes a job here, and one
// worker runs them one at a time, oldest first. One at a time because the VPS is tight on
// memory: two JVMs starting together get one of them killed. Nothing is ever dropped for
// being busy; a job waits its turn, and the page shows the line.
//
// Three rules on top of first-come-first-served:
//   - One job per app. A newer release for an app already waiting replaces the older one in
//     its place in line; a button press (install, rollback) replaces whatever was waiting.
//   - An app only moves forward by itself. Builds can finish out of order and GitHub can
//     repeat an old notice, so a release no newer than the installed one is dropped when its
//     turn comes. Only a button press goes back.
//   - Deploy's own release goes last: installing it restarts this process, which would drop
//     everything still waiting. So it runs only when nothing else waits.

// Job is one deploy waiting or running.
type Job struct {
	ID       int64
	App      string
	Tag      string // "" = the newest release, looked up when it starts
	Trigger  string // release, poll, retry, install, rollback, resume
	QueuedAt time.Time
	// then runs once the job has finished, with its result (a rollback drops its hold on failure).
	then func(error)
}

// byHand is a job a person asked for: it overrides what was waiting and ignores a hold.
func (j *Job) byHand() bool {
	return j.Trigger == "install" || j.Trigger == "rollback" || j.Trigger == "resume"
}

var (
	qmu     sync.Mutex
	queue   []*Job
	running *Job
	lastID  int64
	wake    = make(chan struct{}, 1)
)

// Enqueue puts a deploy of s in line and returns its id. While Health is in charge it only
// says what it would have done.
func Enqueue(s Service, tag, trigger string, then func(error)) int64 {
	what := tag
	if what == "" {
		what = "the newest release"
	}
	if !active() {
		observe("%s %s would deploy (now %q)", s.Name, what, deployedTag(s))
		return 0
	}
	qmu.Lock()
	defer qmu.Unlock()
	j := &Job{App: s.Name, Tag: tag, Trigger: trigger, QueuedAt: time.Now(), then: then}
	if running != nil && running.App == s.Name && running.Tag == tag && tag != "" && !j.byHand() {
		log.Printf("deployer: %s %s already running", s.Name, tag)
		return running.ID
	}
	for _, q := range queue {
		if q.App != s.Name {
			continue
		}
		switch {
		case j.byHand():
			if q.then != nil {
				go q.then(errReplaced)
			}
			q.Tag, q.Trigger, q.then = tag, trigger, then
		case q.byHand():
			// A person's choice waits as asked; an automatic one does not override it.
			log.Printf("deployer: %s %s waits behind a deploy asked for by hand", s.Name, what)
			return q.ID
		case tag != "" && q.Tag != "" && tagNum(tag) > tagNum(q.Tag):
			q.Tag = tag
		}
		log.Printf("deployer: %s %s already queued", s.Name, what)
		return q.ID
	}
	if lastID == 0 {
		// Numbers start from the clock, so a restarted Deploy never reuses an id the
		// run history already holds (every run after a restart was number 1).
		lastID = time.Now().Unix()
	}
	lastID++
	j.ID = lastID
	queue = append(queue, j)
	log.Printf("deployer: %s %s queued (%d in line)", s.Name, what, len(queue))
	select {
	case wake <- struct{}{}:
	default:
	}
	return j.ID
}

var errReplaced = errors.New("replaced by a newer request")

var errSuperseded = errors.New("this release or a newer one is already installed")

// Cancel takes a waiting job off the queue. A job that has started runs to its end.
func Cancel(id int64) error {
	qmu.Lock()
	defer qmu.Unlock()
	if running != nil && running.ID == id {
		return badInput("It has already started")
	}
	for i, q := range queue {
		if q.ID == id {
			queue = append(queue[:i], queue[i+1:]...)
			log.Printf("deployer: %s %s taken off the queue", q.App, q.Tag)
			if q.then != nil {
				go q.then(errCancelled)
			}
			return nil
		}
	}
	return fmt.Errorf("%w: nothing waiting with id %d", ErrUnknown, id)
}

var errCancelled = errors.New("taken off the queue")

// queueHeld stops the worker taking jobs (tests use it to look at the line).
var queueHeld bool

// next removes and returns the job to run now, or nil. Deploy's own waits for an empty line.
func next() *Job {
	qmu.Lock()
	defer qmu.Unlock()
	return nextLocked()
}

func nextLocked() *Job {
	if queueHeld {
		return nil
	}
	pick := -1
	for i, q := range queue {
		if !isSelfName(q.App) {
			pick = i
			break
		}
	}
	if pick < 0 && len(queue) > 0 {
		pick = 0
	}
	if pick < 0 {
		return nil
	}
	j := queue[pick]
	queue = append(queue[:pick], queue[pick+1:]...)
	running = j
	return j
}

func done(j *Job) {
	qmu.Lock()
	if running == j {
		running = nil
	}
	qmu.Unlock()
}

// Queued is one waiting job, as the page shows it.
type Queued struct {
	ID       int64  `json:"id"`
	App      string `json:"app"`
	Tag      string `json:"tag"`
	Version  string `json:"version"`
	Trigger  string `json:"trigger"`
	QueuedAt int64  `json:"queued_at"`
	Pos      int    `json:"pos"` // 1 = next
}

// Line is the queue in the order it will run.
func Line() []Queued {
	qmu.Lock()
	defer qmu.Unlock()
	self, out := []Queued{}, []Queued{}
	for _, q := range queue {
		x := Queued{ID: q.ID, App: q.App, Tag: q.Tag, Version: versionOf(q.Tag), Trigger: q.Trigger, QueuedAt: q.QueuedAt.Unix()}
		if isSelfName(q.App) {
			self = append(self, x)
		} else {
			out = append(out, x)
		}
	}
	out = append(out, self...)
	for i := range out {
		out[i].Pos = i + 1
	}
	return out
}

// queuePos is where an app waits in line, 0 if it does not.
func queuePos(line []Queued, app string) int {
	for _, q := range line {
		if q.App == app {
			return q.Pos
		}
	}
	return 0
}

// Work runs the queue, forever. One goroutine only.
func Work() {
	for {
		j := next()
		if j == nil {
			select {
			case <-wake:
			case <-time.After(5 * time.Second):
			}
			continue
		}
		err := runJob(j)
		done(j)
		if j.then != nil {
			j.then(err)
		}
		Sample()
	}
}

// fleetWait bounds how long a job waits for Health's host-wide lock.
var fleetWait = 10 * time.Minute

func runJob(j *Job) error {
	s, ok := Find(j.App)
	if !ok {
		log.Printf("deployer: %s is no longer configured, its deploy is dropped", j.App)
		return fmt.Errorf("%w: no app called %s", ErrUnknown, j.App)
	}
	if !j.byHand() {
		if !s.Enabled {
			log.Printf("deployer: %s is switched off, %s is dropped", s.Name, j.Tag)
			return errors.New("switched off")
		}
		if h := heldTag(s); h != "" && h != j.Tag {
			log.Printf("deployer: %s is held at %s, %s waits", s.Name, h, j.Tag)
			return errors.New("updates are paused")
		}
	}
	// The lock Health takes too, so the two apps never install at once, not even in the
	// moment the switch flips.
	release, ok := hostLock(fleetWait)
	if !ok {
		log.Printf("deployer: %s %s: Health is deploying something; trying again later", s.Name, j.Tag)
		return errors.New("Health is deploying something")
	}
	defer release()
	if !active() {
		observe("%s %s would deploy (the switch flipped while waiting)", s.Name, j.Tag)
		return nil
	}
	// Looked at now, not when it joined the line: a newer release may have gone in since.
	if now := deployedTag(s); !j.byHand() && tagNum(j.Tag) > 0 && tagNum(j.Tag) <= tagNum(now) {
		log.Printf("deployer: %s %s is dropped, %s is already installed", s.Name, j.Tag, now)
		return errSuperseded
	}
	err := deployJob(s, j)
	if err == nil && isSelf(s) {
		// Installing itself restarts this process in two seconds; nothing else may start
		// into a process about to be replaced.
		log.Printf("deployer: holding deploy locks until the self-restart replaces this process")
		time.Sleep(selfRestartGrace)
	}
	return err
}

// isSelf reports whether s is Deploy itself, the one app that cannot watch its own restart.
func isSelf(s Service) bool { return s.Unit == selfUnit }

func isSelfName(name string) bool {
	s, ok := storedService(name)
	return ok && isSelf(s)
}
