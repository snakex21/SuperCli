package agent

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/bgcmd"
	"supercli/internal/system/config"
	"supercli/internal/system/sysload"
	"supercli/internal/tools"
)

// The auto worker limit (max_parallel_agents unset) is computed from facts
// each time a slot is checked: free memory and what a worker costs now
// (the running commands), CPU taken by those commands, and the providers'
// recent HTTP 429s per provider and account (config.ComputeAutoLimit). A
// worker that only waits on the model API costs almost nothing, so on an
// idle machine many may run; a heavy build makes the next worker cost what
// the build costs.
//
// Whatever the limit, a queued task that the coordinator or a running task
// waits on starts at once (waitedOnLocked): holding it would block its
// waiter forever while the waiter holds a slot.

// limitsNow is the cap in force for one slot check.
type limitsNow struct {
	max   int                // 0 = unlimited
	auto  *config.AutoLimit  // nil = a set number
	holds map[string]holdCap // provider ("" = unknown) -> 429 hold (auto)
}

type holdCap struct{ cap, count, accounts int }

// rateHold is a provider held after its 429s: at the count of its workers
// that drew them, half of it after five or more.
type rateHold struct {
	cap    int
	halved bool
}

// autoLimitFacts reads the machine and its running commands (a seam for
// tests; cached for a second, a queue polls every 500 ms).
var autoLimitFacts = cachedAutoFacts

var autoFactsCache struct {
	sync.Mutex
	at    time.Time
	snap  sysload.Snapshot
	heavy []config.HeavyCommand
}

func cachedAutoFacts() (sysload.Snapshot, []config.HeavyCommand) {
	autoFactsCache.Lock()
	defer autoFactsCache.Unlock()
	if time.Since(autoFactsCache.at) < time.Second {
		return autoFactsCache.snap, autoFactsCache.heavy
	}
	snap := sysload.Read()
	var heavy []config.HeavyCommand
	for _, c := range bgcmd.Running() {
		v := c.View()
		heavy = append(heavy, config.HeavyCommand{CPUPercent: v.CPUPercent, Memory: v.Memory})
	}
	autoFactsCache.at, autoFactsCache.snap, autoFactsCache.heavy = time.Now(), snap, heavy
	return snap, heavy
}

// autoLimitFor is the auto limit with active workers running (a seam for
// tests that need a fixed limit).
var autoLimitFor = computeAutoLimit

func computeAutoLimit(active int) config.AutoLimit {
	snap, heavy := autoLimitFacts()
	return config.ComputeAutoLimit(config.AutoLimitFacts{
		Cores: snap.Cores, CPUPercent: snap.CPUPercent, MemTotal: snap.MemTotal, MemUsed: snap.MemUsed,
		Heavy: heavy, Active: active,
	})
}

// lastAuto is the most recent auto limit any registry computed, for the
// settings and the coordinator's load facts.
var lastAuto struct {
	sync.Mutex
	at  time.Time
	lim config.AutoLimit
}

// AutoParallelLimit is the auto worker limit now and why: the last one a
// queue computed (it knows the running workers and 429 holds), or the
// machine's facts with no worker running.
func AutoParallelLimit() config.AutoLimit {
	if lim, ok := recentAutoLimit(); ok {
		return lim
	}
	return autoLimitFor(0)
}

// recentAutoLimit is the auto limit a queue in auto mode computed within
// the last 30 s (ok = false: none did, e.g. a set limit or no tasks).
func recentAutoLimit() (config.AutoLimit, bool) {
	lastAuto.Lock()
	defer lastAuto.Unlock()
	if lastAuto.at.IsZero() || time.Since(lastAuto.at) >= 30*time.Second {
		return config.AutoLimit{}, false
	}
	return lastAuto.lim, true
}

// autoLimitFact is the coordinator's fact line about the auto limit.
func autoLimitFact(lim config.AutoLimit) string {
	return fmt.Sprintf("worker limit (max_parallel_agents auto) %d: %s", lim.Limit, lim.Text())
}

// limits is the cap in force now. It reads the machine without holding mu.
func (r *WorkerRegistry) limits() limitsNow {
	r.mu.RLock()
	max, auto := r.maxActive, r.autoMax
	active := r.activeCountLocked()
	byProvider := r.activeByProviderLocked()
	r.mu.RUnlock()
	if !auto {
		return limitsNow{max: max}
	}
	lim := autoLimitFor(active)
	events := llm.RecentRateLimitEvents(time.Now().Add(-config.AutoParallelAgentsWindow))
	holds := r.updateRateHolds(events, active, byProvider)
	names := make([]string, 0, len(holds))
	for name := range holds {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		h := holds[name]
		args := map[string]string{"count": strconv.Itoa(h.count), "cap": strconv.Itoa(h.cap),
			"minutes": strconv.Itoa(int(config.AutoParallelAgentsWindow / time.Minute))}
		if name == "" {
			// A call not attributed to a provider holds every worker.
			if h.cap < lim.Limit {
				lim.Limit = h.cap
			}
			lim.Reasons = append(lim.Reasons, config.AutoReason{Code: "rate_limit_unknown", Args: args})
			continue
		}
		args["provider"], args["accounts"] = name, strconv.Itoa(h.accounts)
		lim.Reasons = append(lim.Reasons, config.AutoReason{Code: "rate_limit", Args: args})
	}
	lastAuto.Lock()
	lastAuto.at, lastAuto.lim = time.Now(), lim
	lastAuto.Unlock()
	return limitsNow{max: lim.Limit, auto: &lim, holds: holds}
}

// updateRateHolds keeps one hold per provider with a 429 in the window:
// set at the count of its workers when first seen (at least 1), halved
// once five or more arrived; dropped when the window has none.
func (r *WorkerRegistry) updateRateHolds(events []llm.RateLimitEvent, active int, byProvider map[string]int) map[string]holdCap {
	type agg struct {
		count    int
		accounts map[string]bool
	}
	seen := map[string]*agg{}
	for _, e := range events {
		a := seen[e.Scope]
		if a == nil {
			a = &agg{accounts: map[string]bool{}}
			seen[e.Scope] = a
		}
		a.count++
		if e.Account != "" {
			a.accounts[e.Account] = true
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for name := range r.rateHolds {
		if seen[name] == nil {
			delete(r.rateHolds, name)
		}
	}
	if len(seen) == 0 {
		return nil
	}
	if r.rateHolds == nil {
		r.rateHolds = map[string]*rateHold{}
	}
	out := make(map[string]holdCap, len(seen))
	for name, a := range seen {
		h := r.rateHolds[name]
		if h == nil {
			n := byProvider[name]
			if name == "" {
				n = active
			}
			if n < 1 {
				n = 1
			}
			h = &rateHold{cap: n}
			r.rateHolds[name] = h
		}
		if a.count >= 5 && !h.halved {
			h.halved = true
			if h.cap = h.cap / 2; h.cap < 1 {
				h.cap = 1
			}
		}
		accounts := len(a.accounts)
		if accounts == 0 {
			accounts = 1
		}
		out[name] = holdCap{cap: h.cap, count: a.count, accounts: accounts}
	}
	return out
}

func (r *WorkerRegistry) activeByProviderLocked() map[string]int {
	out := map[string]int{}
	for _, w := range r.workers {
		if w.countsActive() {
			out[strings.ToLower(w.provider)]++
		}
	}
	return out
}

// CoordinatorNode names the coordinator in the waits-on graph.
const CoordinatorNode = "coordinator"

// NoteWait records that waiter (CoordinatorNode or a worker ID) is blocked
// until target (a worker ID) finishes; release ends it. A queued target
// that a running node waits on, directly or through other waits, starts
// over the limit.
func (r *WorkerRegistry) NoteWait(waiter, target string) (release func()) {
	if r == nil || waiter == "" || target == "" {
		return func() {}
	}
	r.mu.Lock()
	if r.waits == nil {
		r.waits = map[string]map[string]int{}
	}
	if r.waits[waiter] == nil {
		r.waits[waiter] = map[string]int{}
	}
	r.waits[waiter][target]++
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if m := r.waits[waiter]; m != nil {
				if m[target]--; m[target] <= 0 {
					delete(m, target)
				}
				if len(m) == 0 {
					delete(r.waits, waiter)
				}
			}
		})
	}
}

// waitedOnLocked reports the chain by which a running node (the
// coordinator, or a worker that runs) waits on w, or "" when none does.
// Caller holds mu.
func (r *WorkerRegistry) waitedOnLocked(w *Worker) string {
	if len(r.waits) == 0 {
		return ""
	}
	roots := []string{CoordinatorNode}
	for id, o := range r.workers {
		if o != w && o.countsActive() {
			roots = append(roots, id)
		}
	}
	sort.Strings(roots[1:])
	prev := map[string]string{}
	queue := []string{}
	for _, root := range roots {
		if _, ok := prev[root]; !ok {
			prev[root] = ""
			queue = append(queue, root)
		}
	}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		targets := make([]string, 0, len(r.waits[node]))
		for t := range r.waits[node] {
			targets = append(targets, t)
		}
		sort.Strings(targets)
		for _, t := range targets {
			if _, ok := prev[t]; ok {
				continue
			}
			prev[t] = node
			if t == w.ID {
				chain := []string{t}
				for n := node; n != ""; n = prev[n] {
					chain = append([]string{n}, chain...)
				}
				return strings.Join(chain, " -> ")
			}
			queue = append(queue, t)
		}
	}
	return ""
}

// admitOverLimitLocked starts w although the queue is full, because chain
// waits on it. Caller holds mu.
func (r *WorkerRegistry) admitOverLimitLocked(w *Worker, chain string, lim limitsNow) {
	_, running, limit, setting := r.slotFreeLocked(lim, w.provider)
	if setting == "" {
		setting = "max_parallel_agents"
	}
	note := fmt.Sprintf("%s started over the limit (%d workers running, limit %d, setting %s) because a task waits for it (%s): "+
		"held in the queue it would never start while its waiter holds a slot.", w.ID, running, limit, setting, chain)
	w.setState(func(w *Worker) { w.waitingSlot, w.waitingSlotSince, w.overLimit = false, time.Time{}, note })
}

// takeOverLimitNote returns (once) why w started over the limit.
func (w *Worker) takeOverLimitNote() string {
	var note string
	w.setState(func(w *Worker) { note, w.overLimit = w.overLimit, "" })
	return note
}

type slotWaiterKey struct{}

// withSlotWaiter marks ctx as a call whose caller (waiter) is blocked until
// the worker it starts has run, so a queued worker yields to it.
func withSlotWaiter(ctx context.Context, waiter string) context.Context {
	return context.WithValue(ctx, slotWaiterKey{}, waiter)
}

func slotWaiter(ctx context.Context) string {
	s, _ := ctx.Value(slotWaiterKey{}).(string)
	return s
}

// autoLimitFacts formats the auto limit for the coordinator ("" = manual).
func (l limitsNow) autoText() string {
	if l.auto == nil {
		return ""
	}
	return fmt.Sprintf(" auto %d: %s", l.auto.Limit, l.auto.Text())
}

// withOverLimitNote puts the over-limit start's reason before the result.
func withOverLimitNote(res tools.Result, note string) tools.Result {
	if note == "" {
		return res
	}
	res.Text = "[" + note + "]\n" + res.Text
	return res
}
