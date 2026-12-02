package agent

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Automatic stops. In an automatic turn (no user message) the coordinator
// may stop a running worker when there is evidence that it is not doing
// useful work: a watchdog alert of its commands (looks hung, busy without
// output, unusually long) or a loop warning of the detectors in its current
// run. Without such evidence the stop stays the user's decision. At most
// auto_stop_per_day stops per worker per day (default 1): a conservative
// cap, since no one is there to notice a wrong one at once (a stopped worker
// is resumable).

// alertEvidenceFor is how long an alert counts as evidence.
const alertEvidenceFor = 30 * time.Minute

// workerAlert is the last alert of a Loop's run (watchdog or loop
// detector), read by the coordinator through the worker's snapshot.
type workerAlert struct {
	mu   sync.Mutex
	kind string
	at   time.Time
}

func (a *workerAlert) note(kind string) {
	a.mu.Lock()
	a.kind, a.at = kind, time.Now()
	a.mu.Unlock()
}

func (a *workerAlert) get() (string, time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.kind, a.at
}

var autoStops = struct {
	sync.Mutex
	n map[string]int
}{n: map[string]int{}}

// autoStopRefusal decides an automatic turn's stop of a running worker: ""
// allows it (and counts it), else the refusal with the facts.
func (l *Loop) autoStopRefusal(target string) string {
	var alert string
	var at time.Time
	if l.workerStatusSource != nil {
		for _, s := range l.workerStatusSource() {
			if s.ID == target {
				alert, at = s.Alert, s.AlertAt
			}
		}
	}
	now := autoResumeNow()
	if alert == "" || now.Sub(at) > alertEvidenceFor {
		return fmt.Sprintf("refused: this is an automatic turn without a user message, and %s has no recent watchdog or loop alert, so stopping it is the user's decision. "+
			"Report what you see and offer it; the user uses the Stop button or names the worker in a message.", target)
	}
	limit := limitValue("auto_stop_per_day")
	window := "stop:" + now.Format("2006-01-02")
	count, ok := 0, true
	if store, sid := l.autoResumeStore, sessionIDOf(l); store != nil && sid != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var err error
		count, ok, err = store.TakeAutoResume(ctx, sid, target, window, limit)
		if err != nil {
			return fmt.Sprintf("refused: the automatic stop of %s could not be recorded (%v); let the user stop it.", target, err)
		}
	} else {
		key := sessionIDOf(l) + "|" + target + "|" + window
		autoStops.Lock()
		if autoStops.n[key] >= limit {
			ok = false
		} else {
			autoStops.n[key]++
		}
		count = autoStops.n[key]
		autoStops.Unlock()
	}
	if !ok {
		return fmt.Sprintf("refused: %s was already stopped automatically %d time(s) today (limit %d, setting auto_stop_per_day). Report the %s alert to the user; the user decides.", target, limit, limit, alert)
	}
	_ = count
	return ""
}

// loopForAlert returns the worker's Loop without holding stateMu (Loop is
// set at creation).
func (w *Worker) loopForAlert() *Loop { return w.Loop }
