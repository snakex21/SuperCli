package agent

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/config"
	"supercli/internal/system/sysload"
	"supercli/internal/tools"
)

const testGB = uint64(1 << 30)

// fixedAutoLimit pins the auto limit (tests about the queue, not the facts).
func fixedAutoLimit(t *testing.T, n int) {
	t.Helper()
	saved := autoLimitFor
	autoLimitFor = func(int) config.AutoLimit { return config.AutoLimit{Limit: n} }
	t.Cleanup(func() { autoLimitFor = saved; forgetAutoLimit() })
}

// syntheticFacts feeds the auto limit a machine and its running commands.
func syntheticFacts(t *testing.T, snap sysload.Snapshot, heavy ...config.HeavyCommand) {
	t.Helper()
	saved := autoLimitFacts
	autoLimitFacts = func() (sysload.Snapshot, []config.HeavyCommand) { return snap, heavy }
	t.Cleanup(func() { autoLimitFacts = saved; forgetAutoLimit() })
	llm.ResetRateLimitsForTest()
	t.Cleanup(llm.ResetRateLimitsForTest)
}

func forgetAutoLimit() {
	lastAuto.Lock()
	lastAuto.at = time.Time{}
	lastAuto.Unlock()
}

func autoRegistry(t *testing.T) *WorkerRegistry {
	t.Helper()
	t.Setenv("SUPERCLI_MAX_ACTIVE_WORKERS", "")
	r := NewWorkerRegistry()
	r.SetConcurrencyLimits(nil, nil)
	return r
}

// The 1.0.50 release CI: a 2-core runner, its CPU busy with the test run
// itself, and four workers that must run at once (one waits for another).
// The old core-count rule gave 2 there; workers that wait on the model API
// cost almost nothing, so the computed limit lets all four run.
func TestAutoLimitCIScenarioRunsFourWorkersAtOnce(t *testing.T) {
	syntheticFacts(t, sysload.Snapshot{Cores: 2, CPUPercent: 100, SaturatedCores: 2, MemTotal: 7 * testGB, MemUsed: 3 * testGB})
	r := autoRegistry(t)
	for i := 0; i < 4; i++ {
		w, err := r.TryAdd("code", "panel worker", nil)
		if err != nil || w.waitingForSlot() {
			t.Fatalf("worker %d queued on a 2-core runner: %v; facts: %s", i+1, err, r.queuedFacts(w))
		}
	}
	if max, _ := r.ConcurrencyLimits(); max < 4 {
		t.Fatalf("auto limit = %d, want room for the four", max)
	}
	// The coordinator's load facts and the settings show it with reasons.
	if h := machineLoadHint(); !strings.Contains(h, "worker limit (max_parallel_agents auto) 20: memory: 2.0 GB free beyond the 2.0 GB reserve, about 128 MB per worker, room for 16 more") {
		t.Fatalf("load facts = %q", h)
	}
	if lim := AutoParallelLimit(); lim.Limit != 20 || len(lim.Reasons) != 1 {
		t.Fatalf("settings view = %+v", lim)
	}
}

// Heavy commands make the next worker cost what they cost; when they also
// saturate the CPU, no more workers start. The coordinator's facts say why.
func TestAutoLimitFollowsHeavyCommands(t *testing.T) {
	// 16 GB, 10 used, 2 reserved: 4 GB free; a 2 GB build -> room for 2.
	syntheticFacts(t, sysload.Snapshot{Cores: 8, CPUPercent: 40, MemTotal: 16 * testGB, MemUsed: 10 * testGB},
		config.HeavyCommand{CPUPercent: 200, Memory: 2 * testGB})
	r := autoRegistry(t)
	for i := 0; i < 2; i++ {
		if w, _ := r.TryAdd("code", "x", nil); w.waitingForSlot() {
			t.Fatalf("worker %d queued with room for 2", i+1)
		}
	}
	// The same memory is now shared by two running workers: still room for
	// two more by memory, since used memory did not grow.
	if w, _ := r.TryAdd("code", "x", nil); w.waitingForSlot() {
		t.Fatalf("third worker queued: %s", r.queuedFacts(w))
	}

	// Commands saturate the CPU: hold at the running count.
	syntheticFacts(t, sysload.Snapshot{Cores: 8, CPUPercent: 98, MemTotal: 16 * testGB, MemUsed: 10 * testGB},
		config.HeavyCommand{CPUPercent: 600, Memory: 2 * testGB})
	w, _ := r.TryAdd("code", "x", nil)
	if !w.waitingForSlot() {
		t.Fatal("worker started while commands saturate the CPU")
	}
	facts := r.queuedFacts(w)
	for _, want := range []string{"3 workers running, limit 3", "auto 3", "CPU 98% with local commands (1) using 6.0 cores", "per worker"} {
		if !strings.Contains(facts, want) {
			t.Fatalf("facts lack %q: %s", want, facts)
		}
	}
}

// Recent 429s hold the provider that drew them, at its running count (half
// after five); other providers are not held.
func TestAutoLimitHoldsProviderAfter429(t *testing.T) {
	syntheticFacts(t, sysload.Snapshot{Cores: 8, CPUPercent: 10, MemTotal: 32 * testGB, MemUsed: 4 * testGB})
	r := autoRegistry(t)
	for i := 0; i < 2; i++ {
		if w, _ := r.TryAddFor("codex", "code", "x", nil); w.waitingForSlot() {
			t.Fatal("codex worker queued before any 429")
		}
	}
	llm.NoteRateLimitedFor("Codex", "codex:acct-1", time.Now())
	w, _ := r.TryAddFor("codex", "code", "x", nil)
	if !w.waitingForSlot() {
		t.Fatal("codex grew after a 429")
	}
	facts := r.queuedFacts(w)
	for _, want := range []string{"2 workers running, limit 2 (setting auto: HTTP 429 from codex", "codex: 1 HTTP 429 in the last 10 min (accounts: 1), its workers held at 2"} {
		if !strings.Contains(facts, want) {
			t.Fatalf("facts lack %q: %s", want, facts)
		}
	}
	if o, _ := r.TryAddFor("claude", "code", "x", nil); o.waitingForSlot() {
		t.Fatal("another provider was held by codex's 429")
	}
	for i := 0; i < 4; i++ {
		llm.NoteRateLimitedFor("codex", "codex:acct-2", time.Now())
	}
	if h := r.limits().holds["codex"]; h.cap != 1 || h.count != 5 || h.accounts != 2 {
		t.Fatalf("hold after five 429s = %+v, want cap 1 of 2 accounts", h)
	}
	llm.ResetRateLimitsForTest()
	if h, ok := r.limits().holds["codex"]; ok {
		t.Fatalf("hold outlived its 429s: %+v", h)
	}
	// A 429 not tied to a provider holds every worker at the running count.
	llm.NoteRateLimited()
	lim := r.limits()
	if running := r.Counts().Running; lim.max != running || !strings.Contains(lim.autoText(), "from a call not tied to one provider, all workers held at "+strconv.Itoa(running)) {
		t.Fatalf("unscoped hold: max %d with %d running; %s", lim.max, running, lim.autoText())
	}
}

// A queued task the coordinator waits on (an inline task, a synchronous
// follow-up) starts at once, over the limit, and the coordinator hears why.
func TestQueueYieldsToDirectWait(t *testing.T) {
	fixedAutoLimit(t, 1)
	r := autoRegistry(t)
	running, _ := r.TryAdd("code", "holds the slot", nil)
	queued, _ := r.TryAdd("code", "the coordinator waits for it", nil)
	if running.waitingForSlot() || !queued.waitingForSlot() {
		t.Fatal("setup: want one running, one queued")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.waitForSlot(withSlotWaiter(ctx, CoordinatorNode), queued, func(int, int) {
		t.Error("a waited-on task was announced as queued")
	}); err != nil {
		t.Fatalf("waited-on task did not start: %v", err)
	}
	if queued.waitingForSlot() {
		t.Fatal("still waiting")
	}
	note := queued.takeOverLimitNote()
	for _, want := range []string{queued.ID + " started over the limit (1 workers running, limit 1", "coordinator -> " + queued.ID} {
		if !strings.Contains(note, want) {
			t.Fatalf("note lacks %q: %q", want, note)
		}
	}
	if queued.takeOverLimitNote() != "" {
		t.Fatal("the note is told twice")
	}
	res := withOverLimitNote(toolsResult("report"), note)
	if !strings.HasPrefix(res.Text, "["+queued.ID+" started over the limit") || !strings.HasSuffix(res.Text, "\nreport") {
		t.Fatalf("result = %q", res.Text)
	}
	// The wait ended with the call: nothing waits on anyone any more.
	r.mu.RLock()
	edges := len(r.waits)
	r.mu.RUnlock()
	if edges != 0 {
		t.Fatalf("waits left after the call: %d", edges)
	}
}

// Transitive: a running worker waits on a queued one, which waits on
// another queued one. Both start; an unrelated queued task keeps waiting.
func TestQueueYieldsToTransitiveWait(t *testing.T) {
	fixedAutoLimit(t, 1)
	r := autoRegistry(t)
	a, _ := r.TryAdd("code", "running", nil)
	b, _ := r.TryAdd("code", "a waits on it", nil)
	c, _ := r.TryAdd("code", "b waits on it", nil)
	d, _ := r.TryAdd("code", "nobody waits on it", nil)
	if a.waitingForSlot() || !b.waitingForSlot() || !c.waitingForSlot() || !d.waitingForSlot() {
		t.Fatal("setup: want a running, b c d queued")
	}
	releaseAB := r.NoteWait(a.ID, b.ID)
	defer releaseAB()
	defer r.NoteWait(b.ID, c.ID)()

	// c is reached through a -> b -> c although b has not started yet.
	if !r.tryStart(c) {
		t.Fatal("c, waited on transitively, did not start")
	}
	if note := c.takeOverLimitNote(); !strings.Contains(note, a.ID+" -> "+b.ID+" -> "+c.ID) {
		t.Fatalf("note = %q", note)
	}
	if !r.tryStart(b) {
		t.Fatal("b, waited on directly by a running worker, did not start")
	}
	if r.tryStart(d) {
		t.Fatal("d started over the limit with nobody waiting on it")
	}
	// A wait from a queued (not running) worker alone is no reason: e waits
	// on f, but nothing that runs waits on e.
	e, _ := r.TryAdd("code", "queued waiter", nil)
	f, _ := r.TryAdd("code", "waited on by a queued worker only", nil)
	defer r.NoteWait(e.ID, f.ID)()
	if r.tryStart(f) {
		t.Fatal("f started although its only waiter is queued")
	}
	// The running waiter's wait ends: b no longer yields (it already runs),
	// and a new task waited on by nobody queues normally.
	releaseAB()
	r.mu.RLock()
	chain := r.waitedOnLocked(d)
	r.mu.RUnlock()
	if chain != "" {
		t.Fatalf("d is waited on: %q", chain)
	}
}

func toolsResult(text string) tools.Result { return tools.Result{Text: text} }
