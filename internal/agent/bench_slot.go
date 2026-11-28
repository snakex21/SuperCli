package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

// Exclusive benchmark slot ("wyłączność na pomiar", Minecraft-session
// audit: FPS and frame-time numbers drifted between rounds because other
// workers were compiling). A worker that measures performance takes the
// conversation's bench slot with bench_slot. While it holds the slot, heavy
// commands of the conversation's other workers (builds, tests, benches) wait
// in a queue instead of starting; light tools (reading, search, edits, model
// calls) go on. The slot is released explicitly, when the holder's run ends
// (done, failed, crashed or stopped), or after a hard maximum hold, so a hung
// benchmark never blocks everyone. Other conversations are never affected.

var (
	// DefaultBenchSlotMaxHold caps one hold of the slot.
	DefaultBenchSlotMaxHold = 20 * time.Minute
	// benchSlotAcquireWait caps how long acquire waits for running heavy
	// commands (or another holder) before giving up or taking the slot.
	benchSlotAcquireWait = 5 * time.Minute
	benchSlotMaxHold     = DefaultBenchSlotMaxHold
	benchSlotMu          sync.Mutex
	benchSlots           = map[string]*benchSlot{}
	// benchSlotHook hears holder changes (sessionID, holder "" = free).
	benchSlotHook func(sessionID, holder string, since time.Time)
)

// SetBenchSlotMaxHold sets the hard maximum hold (<= 0: default 20 min).
func SetBenchSlotMaxHold(d time.Duration) {
	if d <= 0 {
		d = DefaultBenchSlotMaxHold
	}
	benchSlotMu.Lock()
	benchSlotMaxHold = d
	benchSlotMu.Unlock()
}

// SetBenchSlotHook installs the observer of slot changes (the GUI).
func SetBenchSlotHook(hook func(sessionID, holder string, since time.Time)) {
	benchSlotMu.Lock()
	benchSlotHook = hook
	benchSlotMu.Unlock()
}

type benchSlot struct {
	holder   string
	since    time.Time
	deadline time.Time
	heavy    map[string]int // running heavy commands per worker
	changed  chan struct{}  // closed and replaced on every change
}

// BenchSlotState is who holds a conversation's slot ("" = free).
type BenchSlotState struct {
	Holder  string
	Since   time.Time
	MaxHold time.Duration
}

func slotLocked(key string) *benchSlot {
	s := benchSlots[key]
	if s == nil {
		s = &benchSlot{heavy: map[string]int{}, changed: make(chan struct{})}
		benchSlots[key] = s
	}
	return s
}

// expireLocked frees a slot held past its maximum.
func (s *benchSlot) expireLocked(key string, now time.Time) {
	if s.holder != "" && now.After(s.deadline) {
		s.setHolderLocked(key, "", now)
	}
}

func (s *benchSlot) setHolderLocked(key, holder string, now time.Time) {
	s.holder, s.since = holder, now
	s.deadline = now.Add(benchSlotMaxHold)
	s.notifyLocked()
	if benchSlotHook != nil {
		hook := benchSlotHook
		go hook(key, holder, now)
	}
}

func (s *benchSlot) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// BenchSlotOf reports the slot of a conversation.
func BenchSlotOf(sessionID string) BenchSlotState {
	benchSlotMu.Lock()
	defer benchSlotMu.Unlock()
	s := benchSlots[sessionID]
	if s == nil {
		return BenchSlotState{}
	}
	s.expireLocked(sessionID, time.Now())
	if s.holder == "" {
		return BenchSlotState{}
	}
	return BenchSlotState{Holder: s.holder, Since: s.since, MaxHold: benchSlotMaxHold}
}

// releaseBenchSlot frees the slot when worker holds it.
func releaseBenchSlot(key, worker string) bool {
	benchSlotMu.Lock()
	defer benchSlotMu.Unlock()
	s := benchSlots[key]
	if s == nil || s.holder != worker {
		return false
	}
	s.setHolderLocked(key, "", time.Now())
	return true
}

// acquireBenchSlot takes the slot for worker: it waits (at most
// benchSlotAcquireWait) for another holder to release and for the other
// workers' running heavy commands to finish. A free slot is taken after the
// wait even if heavy commands still run; a slot held by another worker is
// not.
func acquireBenchSlot(ctx context.Context, key, worker string) (waited time.Duration, err error) {
	start := time.Now()
	limit := time.NewTimer(benchSlotAcquireWait)
	defer limit.Stop()
	for {
		benchSlotMu.Lock()
		s := slotLocked(key)
		now := time.Now()
		s.expireLocked(key, now)
		others := 0
		for id, n := range s.heavy {
			if id != worker {
				others += n
			}
		}
		if s.holder == worker || (s.holder == "" && others == 0) {
			if s.holder != worker {
				s.setHolderLocked(key, worker, now)
			}
			benchSlotMu.Unlock()
			return time.Since(start), nil
		}
		changed, holder, deadline := s.changed, s.holder, s.deadline
		benchSlotMu.Unlock()
		var expire <-chan time.Time
		if holder != "" {
			expire = time.After(time.Until(deadline) + time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return time.Since(start), ctx.Err()
		case <-changed:
		case <-expire:
		case <-limit.C:
			benchSlotMu.Lock()
			s := slotLocked(key)
			s.expireLocked(key, time.Now())
			if s.holder != "" && s.holder != worker {
				h := s.holder
				benchSlotMu.Unlock()
				return time.Since(start), fmt.Errorf("the bench slot is held by %s; measure later or ask the coordinator", h)
			}
			s.setHolderLocked(key, worker, time.Now())
			benchSlotMu.Unlock()
			return time.Since(start), nil
		}
	}
}

// heavyCommandRe: build, test, packaging and benchmark tools.
var heavyCommandRe = regexp.MustCompile(`(?i)(^|[\s"'/\\])(zig|cargo|gradlew?(\.bat)?|mvn|make|cmake|ninja|msbuild|dotnet|javac|gcc|g\+\+|clang(\+\+)?|rustc|tsc|webpack|pytest|ctest|bazel|meson|pyinstaller|electron-builder)(\.exe)?["']?($|[\s"',])|\bgo["',\s]+(build|test|run|vet|install)\b|\b(npm|pnpm|yarn|bun)["',\s]+(run["',\s]+)?(build|test|bench|package|dist)\b|bench`)

// heavyToolCall classifies a call: an explicit "heavy" flag wins, else the
// command is matched against the build/test/bench list. Only ctx_execute and
// process_session start count.
func heavyToolCall(tc llm.ToolCall) bool {
	if tc.Name != "ctx_execute" && tc.Name != "process_session" {
		return false
	}
	var a struct {
		Action  string   `json:"action"`
		Command []string `json:"command"`
		Heavy   *bool    `json:"heavy"`
	}
	if json.Unmarshal([]byte(tc.Arguments), &a) != nil {
		return false
	}
	if tc.Name == "process_session" && strings.ToLower(strings.TrimSpace(a.Action)) != "start" {
		return false
	}
	if a.Heavy != nil {
		return *a.Heavy
	}
	return len(a.Command) > 0 && heavyCommandRe.MatchString(strings.Join(a.Command, " "))
}

// benchGate queues one worker's heavy commands while another worker of the
// conversation holds the slot, and counts its running heavy commands (an
// acquire waits for them). onWait reports the queue (holder, waited so
// far); the watchdog does not count the wait as a stall.
func benchGate(ctx context.Context, key, worker string, tc llm.ToolCall, onWait func(holder string, waited time.Duration), pause func(bool)) (func(), error) {
	if key == "" || !heavyToolCall(tc) {
		return func() {}, nil
	}
	start := time.Now()
	paused := false
	defer func() {
		if paused {
			pause(false)
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		benchSlotMu.Lock()
		s := slotLocked(key)
		s.expireLocked(key, time.Now())
		if s.holder == "" || s.holder == worker {
			s.heavy[worker]++
			benchSlotMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					benchSlotMu.Lock()
					if s.heavy[worker]--; s.heavy[worker] <= 0 {
						delete(s.heavy, worker)
					}
					s.notifyLocked()
					benchSlotMu.Unlock()
				})
			}, nil
		}
		holder, changed, deadline := s.holder, s.changed, s.deadline
		benchSlotMu.Unlock()
		if !paused {
			paused = true
			pause(true)
		}
		if onWait != nil {
			onWait(holder, time.Since(start))
		}
		select {
		case <-ctx.Done():
			return func() {}, ctx.Err()
		case <-changed:
		case <-tick.C:
		case <-time.After(time.Until(deadline) + time.Millisecond):
		}
	}
}

// benchWaitText is the queue line on the card (translated by the GUI).
func benchWaitText(holder string, waited time.Duration) string {
	s := int(waited / time.Second)
	return fmt.Sprintf("waiting for the bench slot of %s (%d:%02d)", holder, s/60, s%60)
}

type benchWorkerKey struct{}

type benchWorker struct{ key, id string }

func withBenchWorker(ctx context.Context, key, id string) context.Context {
	return context.WithValue(ctx, benchWorkerKey{}, benchWorker{key: key, id: id})
}

// benchSlotKey names a worker's conversation for the slot.
func benchSlotKey(w *Worker) string {
	if w == nil {
		return ""
	}
	if w.sessionID != "" {
		return w.sessionID
	}
	return fmt.Sprintf("registry:%p", w.registry)
}

// BenchSlotTool is the worker tool that takes and releases the slot.
type BenchSlotTool struct{}

func (BenchSlotTool) Spec() tools.Tool {
	return tools.Tool{
		Name: "bench_slot",
		Description: "Exclusive benchmark slot for performance measurements (FPS, frame ms, p99, bench scripts). acquire waits until other workers' builds/tests finish, then their heavy commands queue until you release; " +
			"release as soon as the measurement ends (it is also released when your run ends and after a maximum hold). status shows the holder. Light tools are never blocked.",
		Schema: `{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["acquire","release","status"]}}}`,
		Fn:     benchSlotExecute,
	}
}

func benchSlotExecute(ctx context.Context, raw json.RawMessage) (tools.Result, error) {
	var a struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return tools.Result{Err: fmt.Errorf("bench_slot: bad args")}, nil
	}
	who, ok := ctx.Value(benchWorkerKey{}).(benchWorker)
	if !ok || who.key == "" {
		return tools.Result{Err: fmt.Errorf("bench_slot: only a worker can hold the bench slot")}, nil
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "acquire":
		waited, err := acquireBenchSlot(ctx, who.key, who.id)
		if err != nil {
			return tools.Result{Err: fmt.Errorf("bench_slot: %w", err)}, nil
		}
		return tools.Result{Text: fmt.Sprintf("Bench slot held by %s (waited %s; released automatically after %s or when this run ends). Other workers' heavy commands now wait. Release it right after measuring.",
			who.id, waited.Round(time.Second), benchSlotMaxHold)}, nil
	case "release":
		if releaseBenchSlot(who.key, who.id) {
			return tools.Result{Text: "Bench slot released."}, nil
		}
		return tools.Result{Text: "You do not hold the bench slot."}, nil
	case "status":
		st := BenchSlotOf(who.key)
		if st.Holder == "" {
			return tools.Result{Text: "The bench slot is free."}, nil
		}
		return tools.Result{Text: fmt.Sprintf("The bench slot is held by %s for %s.", st.Holder, time.Since(st.Since).Round(time.Second))}, nil
	}
	return tools.Result{Err: fmt.Errorf("bench_slot: action must be acquire, release or status")}, nil
}
