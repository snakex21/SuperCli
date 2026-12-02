package agent

import (
	"context"
	"encoding/json"
	"fmt"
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
// (done, failed, crashed or stopped), when the holder runs no heavy command
// for bench_slot_idle_minutes (its last command ended and it went idle), or
// at the safety backstop bench_slot_max_minutes. A waiter never blocks for
// long: acquire and a queued heavy command wait at most
// bench_slot_wait_minutes (acquire also takes wait_seconds, 0 = report and
// return), then return the queue position and the expected wait as facts so
// the worker can do other work. Other conversations are never affected.

var (
	// DefaultBenchSlotMaxHold is the safety backstop of one hold (the idle
	// release normally ends it much sooner).
	DefaultBenchSlotMaxHold = 4 * time.Hour
	benchSlotMaxHold        = DefaultBenchSlotMaxHold
	// benchNow is the slot clock (tests).
	benchNow = time.Now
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
	deadline time.Time // safety backstop
	active   time.Time // holder's last heavy command start or end, or acquire
	heavy    map[string]int // running heavy commands per worker
	waiters  []string       // workers waiting, in arrival order
	changed  chan struct{}  // closed and replaced on every change
}

// benchWaitLimitOverride replaces bench_slot_wait_minutes in tests.
var benchWaitLimitOverride time.Duration

func benchWaitLimit() time.Duration {
	if benchWaitLimitOverride > 0 {
		return benchWaitLimitOverride
	}
	return time.Duration(limitValue("bench_slot_wait_minutes")) * time.Minute
}

func benchIdleLimit() time.Duration {
	return time.Duration(limitValue("bench_slot_idle_minutes")) * time.Minute
}

// idleExpiryLocked is when an idle holder loses the slot (zero while the
// holder runs a heavy command).
func (s *benchSlot) idleExpiryLocked() time.Time {
	if s.holder == "" || s.heavy[s.holder] > 0 {
		return time.Time{}
	}
	return s.active.Add(benchIdleLimit())
}

// nextExpiryLocked is the earliest time the slot can free by itself.
func (s *benchSlot) nextExpiryLocked() time.Time {
	if idle := s.idleExpiryLocked(); !idle.IsZero() && idle.Before(s.deadline) {
		return idle
	}
	return s.deadline
}

func (s *benchSlot) enqueueLocked(worker string) int {
	for i, w := range s.waiters {
		if w == worker {
			return i + 1
		}
	}
	s.waiters = append(s.waiters, worker)
	return len(s.waiters)
}

func (s *benchSlot) dequeueLocked(worker string) {
	for i, w := range s.waiters {
		if w == worker {
			s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
			return
		}
	}
}

// queueFactsLocked: "queue position 2 of 3; the holder worker-4 is running
// a heavy command for 3m0s" / "...is idle; the slot frees by 14:05 at the
// latest".
func (s *benchSlot) queueFactsLocked(worker string, now time.Time) string {
	pos := s.enqueueLocked(worker)
	facts := fmt.Sprintf("queue position %d of %d", pos, len(s.waiters))
	if s.holder == "" {
		return facts + "; the slot is free, other workers' heavy commands are finishing"
	}
	if s.heavy[s.holder] > 0 {
		return facts + fmt.Sprintf("; the holder %s is running a heavy command (holding for %s); expected wait: until it ends plus up to %s idle", s.holder, now.Sub(s.since).Round(time.Second), benchIdleLimit())
	}
	return facts + fmt.Sprintf("; the holder %s is idle; expected wait at most %s (the slot frees by %s)", s.holder, s.nextExpiryLocked().Sub(now).Round(time.Second), s.nextExpiryLocked().Format("15:04"))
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

// expireLocked frees a slot whose holder went idle or that reached the
// safety backstop.
func (s *benchSlot) expireLocked(key string, now time.Time) {
	if s.holder == "" {
		return
	}
	if idle := s.idleExpiryLocked(); now.After(s.deadline) || (!idle.IsZero() && now.After(idle)) {
		s.setHolderLocked(key, "", now)
	}
}

func (s *benchSlot) setHolderLocked(key, holder string, now time.Time) {
	s.holder, s.since, s.active = holder, now, now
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
	s.expireLocked(sessionID, benchNow())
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
	s.setHolderLocked(key, "", benchNow())
	return true
}

// acquireBenchSlot takes the slot for worker: it waits (at most wait,
// bench_slot_wait_minutes by default; 0 = do not wait) for another holder to
// release and for the other workers' running heavy commands to finish. A
// free slot is taken after the wait even if heavy commands still run; a slot
// held by another worker is not: the error carries the queue position and
// the expected wait.
func acquireBenchSlot(ctx context.Context, key, worker string, wait time.Duration) (waited time.Duration, err error) {
	start := time.Now()
	limit := time.NewTimer(wait)
	defer limit.Stop()
	defer func() {
		benchSlotMu.Lock()
		slotLocked(key).dequeueLocked(worker)
		benchSlotMu.Unlock()
	}()
	for {
		benchSlotMu.Lock()
		s := slotLocked(key)
		now := benchNow()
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
		s.enqueueLocked(worker)
		changed, holder, next := s.changed, s.holder, s.nextExpiryLocked()
		benchSlotMu.Unlock()
		var expire <-chan time.Time
		if holder != "" {
			expire = time.After(time.Until(next) + time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return time.Since(start), ctx.Err()
		case <-changed:
		case <-expire:
		case <-limit.C:
			benchSlotMu.Lock()
			s := slotLocked(key)
			s.expireLocked(key, benchNow())
			if s.holder != "" && s.holder != worker {
				facts := s.queueFactsLocked(worker, benchNow())
				benchSlotMu.Unlock()
				return time.Since(start), fmt.Errorf("the bench slot is held by %s (%s); do other work and acquire again later, or ask the coordinator", s.holder, facts)
			}
			s.setHolderLocked(key, worker, benchNow())
			benchSlotMu.Unlock()
			return time.Since(start), nil
		}
	}
}

// heavyTools are build, test, packaging and benchmark programs, matched as
// whole command tokens (the program's base name without .exe/.bat/.cmd).
var heavyTools = map[string]bool{
	"zig": true, "cargo": true, "gradle": true, "gradlew": true, "mvn": true, "make": true, "cmake": true, "ninja": true,
	"msbuild": true, "dotnet": true, "javac": true, "gcc": true, "g++": true, "clang": true, "clang++": true, "rustc": true,
	"tsc": true, "webpack": true, "pytest": true, "ctest": true, "bazel": true, "meson": true, "pyinstaller": true,
	"electron-builder": true, "hyperfine": true,
}

// heavyCommandTokens reports a heavy command by whole tokens: a heavy
// program, "go build/test/vet/install" (not go run), a package manager's
// build/test/bench script, or a token that is exactly "bench"/"benchmark"
// ("cargo bench", "./bench.sh" by its base name). A substring such as
// "workbench" or "benchmarks.md" is not heavy.
func heavyCommandTokens(command []string) bool {
	var toks []string
	for _, part := range command {
		toks = append(toks, strings.FieldsFunc(part, func(r rune) bool { return r == ' ' || r == '\t' || r == '"' || r == '\'' || r == ',' || r == ';' || r == '&' || r == '|' })...)
	}
	base := func(t string) string {
		t = strings.ToLower(t)
		if i := strings.LastIndexAny(t, "/\\"); i >= 0 {
			t = t[i+1:]
		}
		for _, ext := range []string{".exe", ".bat", ".cmd", ".sh", ".ps1", ".py"} {
			t = strings.TrimSuffix(t, ext)
		}
		return t
	}
	for i, tok := range toks {
		b := base(tok)
		next := ""
		if i+1 < len(toks) {
			next = strings.ToLower(toks[i+1])
		}
		benchWord := false
		for _, w := range strings.FieldsFunc(b, func(r rune) bool { return r == '_' || r == '-' || r == '.' }) {
			benchWord = benchWord || w == "bench" || w == "benchmark"
		}
		switch {
		case heavyTools[b], benchWord:
			return true
		case b == "go" && (next == "build" || next == "test" || next == "vet" || next == "install"):
			return true
		case b == "npm" || b == "pnpm" || b == "yarn" || b == "bun":
			script := next
			if script == "run" && i+2 < len(toks) {
				script = strings.ToLower(toks[i+2])
			}
			switch script {
			case "build", "test", "bench", "package", "dist":
				return true
			}
		}
	}
	return false
}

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
	return len(a.Command) > 0 && heavyCommandTokens(a.Command)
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
		benchSlotMu.Lock()
		slotLocked(key).dequeueLocked(worker)
		benchSlotMu.Unlock()
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	limit := time.NewTimer(benchWaitLimit())
	defer limit.Stop()
	for {
		benchSlotMu.Lock()
		s := slotLocked(key)
		s.expireLocked(key, benchNow())
		if s.holder == "" || s.holder == worker {
			s.heavy[worker]++
			if s.holder == worker {
				s.active = benchNow()
			}
			benchSlotMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					benchSlotMu.Lock()
					if s.heavy[worker]--; s.heavy[worker] <= 0 {
						delete(s.heavy, worker)
					}
					if s.holder == worker {
						// The idle release counts from the end of the
						// holder's last heavy command.
						s.active = benchNow()
					}
					s.notifyLocked()
					benchSlotMu.Unlock()
				})
			}, nil
		}
		s.enqueueLocked(worker)
		holder, changed, deadline := s.holder, s.changed, s.nextExpiryLocked()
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
		case <-limit.C:
			// Do not block the worker for long: the command is not run, the
			// facts let it do other work and try again.
			benchSlotMu.Lock()
			s := slotLocked(key)
			facts := s.queueFactsLocked(worker, benchNow())
			h := s.holder
			benchSlotMu.Unlock()
			if h == "" || h == worker {
				continue
			}
			return func() {}, fmt.Errorf("not started: the bench slot is held by %s (%s). Do other work meanwhile and run this heavy command later; if it is not heavy, pass heavy:false", h, facts)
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
			"release as soon as the measurement ends (it is also released when your run ends or after you run no heavy command for a few minutes). acquire with wait_seconds:0 returns at once with the queue position and expected wait. status shows the holder. Light tools are never blocked.",
		Schema: `{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["acquire","release","status"]},"wait_seconds":{"type":"integer","minimum":0,"description":"acquire: longest wait; omitted = setting bench_slot_wait_minutes, 0 = do not wait"}}}`,
		Fn:     benchSlotExecute,
	}
}

func benchSlotExecute(ctx context.Context, raw json.RawMessage) (tools.Result, error) {
	var a struct {
		Action      string `json:"action"`
		WaitSeconds *int   `json:"wait_seconds"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return tools.Result{Err: fmt.Errorf("bench_slot: bad args")}, nil
	}
	wait := benchWaitLimit()
	if a.WaitSeconds != nil && *a.WaitSeconds >= 0 && time.Duration(*a.WaitSeconds)*time.Second < wait {
		wait = time.Duration(*a.WaitSeconds) * time.Second
	}
	who, ok := ctx.Value(benchWorkerKey{}).(benchWorker)
	if !ok || who.key == "" {
		return tools.Result{Err: fmt.Errorf("bench_slot: only a worker can hold the bench slot")}, nil
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "acquire":
		waited, err := acquireBenchSlot(ctx, who.key, who.id, wait)
		if err != nil {
			return tools.Result{Err: fmt.Errorf("bench_slot: %w", err)}, nil
		}
		return tools.Result{Text: fmt.Sprintf("Bench slot held by %s (waited %s; released automatically after %s without a heavy command of yours, or when this run ends). Other workers' heavy commands now wait. Release it right after measuring.",
			who.id, waited.Round(time.Second), benchIdleLimit())}, nil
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
