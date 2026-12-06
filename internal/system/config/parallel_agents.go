package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"supercli/internal/system/sysload"
)

// DefaultMaxParallelAgents is the fixed cap used before the default became
// "auto" (kept for SUPERCLI_MAX_ACTIVE_WORKERS-style overrides and tests).
const DefaultMaxParallelAgents = 6

// The auto worker limit (max_parallel_agents unset) follows what is
// actually scarce, from facts measured now, not from the core count:
//
//   - memory: a worker waiting on the model API costs almost nothing here
//     (WorkerBaseMemory: its loop and context in this process); a worker
//     that builds or tests costs what such commands use now. Free memory
//     beyond a reserve, divided by that cost, is the room for more workers.
//   - heavy local commands: when the machine's CPU is saturated and running
//     commands take at least half of the cores, more workers would only
//     slow every command down, so no more start until it eases.
//   - provider rate limits: recent HTTP 429s hold a provider's workers at
//     the count that drew them (agent applies this per provider/account).
//
// The limit never drops below AutoLimitFloor (work always moves) and never
// exceeds AutoLimitCeiling (a sanity bound for one machine and account).

// AutoLimitFloor and AutoLimitCeiling bound the auto limit.
const (
	AutoLimitFloor   = 2
	AutoLimitCeiling = 32
)

// WorkerBaseMemory is what one worker that only talks to the model API
// costs on this machine.
const WorkerBaseMemory uint64 = 128 << 20

// AutoLimitReserve is the memory kept free for the rest of the machine:
// 10% of RAM, at least 2 GiB.
func AutoLimitReserve(total uint64) uint64 {
	r := total / 10
	if r < 2<<30 {
		r = 2 << 30
	}
	return r
}

// HeavyCommand is one local command running now (bgcmd facts).
type HeavyCommand struct {
	CPUPercent float64 // share of one core; <0 unknown
	Memory     uint64  // bytes of its process tree
}

// AutoLimitFacts are the measurements the auto limit is computed from.
type AutoLimitFacts struct {
	Cores      int
	CPUPercent float64 // whole machine 0..100; <0 unknown
	MemTotal   uint64
	MemUsed    uint64
	Heavy      []HeavyCommand
	Active     int // workers running now (waiting ones not counted)
}

// AutoReason is one fact behind the auto limit, with its values. Codes:
// memory (free, reserve, per_worker, room), cpu (cpu, commands, cores),
// memory_unknown (fallback), floor (min), ceiling (max), rate_limit
// (provider, count, accounts, cap, minutes) and rate_limit_unknown (count,
// cap, minutes) - both added by agent.
type AutoReason struct {
	Code string            `json:"code"`
	Args map[string]string `json:"args,omitempty"`
}

// AutoLimit is the computed limit and why.
type AutoLimit struct {
	Limit   int          `json:"limit"`
	Reasons []AutoReason `json:"reasons"`
}

// Text is the English fact line ("12: memory ...; ...").
func (a AutoLimit) Text() string {
	parts := make([]string, 0, len(a.Reasons))
	for _, r := range a.Reasons {
		parts = append(parts, r.Text())
	}
	return strings.Join(parts, "; ")
}

// Text renders one reason in English (model facts, logs, fallback UI).
func (r AutoReason) Text() string {
	a := r.Args
	switch r.Code {
	case "memory":
		return fmt.Sprintf("memory: %s free beyond the %s reserve, about %s per worker, room for %s more", a["free"], a["reserve"], a["per_worker"], a["room"])
	case "memory_unknown":
		return fmt.Sprintf("memory unknown: built-in %s", a["limit"])
	case "cpu":
		return fmt.Sprintf("CPU %s with local commands (%s) using %s cores: no more workers until it eases", a["cpu"], a["commands"], a["cores"])
	case "floor":
		return fmt.Sprintf("at least %s so work keeps moving", a["min"])
	case "ceiling":
		return fmt.Sprintf("at most %s", a["max"])
	case "rate_limit":
		return fmt.Sprintf("%s: %s HTTP 429 in the last %s min (accounts: %s), its workers held at %s", a["provider"], a["count"], a["minutes"], a["accounts"], a["cap"])
	case "rate_limit_unknown":
		return fmt.Sprintf("%s HTTP 429 in the last %s min from a call not tied to one provider, all workers held at %s", a["count"], a["minutes"], a["cap"])
	}
	return r.Code
}

// ComputeAutoLimit derives the auto worker limit from facts (pure).
func ComputeAutoLimit(f AutoLimitFacts) AutoLimit {
	var out AutoLimit
	if f.Active < 0 {
		f.Active = 0
	}
	n := 0
	if f.MemTotal == 0 {
		n = DefaultMaxParallelAgents
		out.Reasons = append(out.Reasons, AutoReason{Code: "memory_unknown", Args: map[string]string{"limit": strconv.Itoa(n)}})
	} else {
		perWorker := WorkerBaseMemory
		for _, c := range f.Heavy {
			if c.Memory > perWorker {
				perWorker = c.Memory
			}
		}
		reserve := AutoLimitReserve(f.MemTotal)
		var free uint64
		if f.MemTotal > f.MemUsed+reserve {
			free = f.MemTotal - f.MemUsed - reserve
		}
		room := int(free / perWorker)
		n = f.Active + room
		out.Reasons = append(out.Reasons, AutoReason{Code: "memory", Args: map[string]string{
			"free": sysload.GiB(free) + " GB", "reserve": sysload.GiB(reserve) + " GB",
			"per_worker": mib(perWorker), "room": strconv.Itoa(room)}})
	}
	var heavyCPU float64
	for _, c := range f.Heavy {
		if c.CPUPercent > 0 {
			heavyCPU += c.CPUPercent
		}
	}
	if f.Cores > 0 && f.CPUPercent >= sysload.SaturatedPercent && heavyCPU/100 >= float64(f.Cores)/2 && n > f.Active {
		n = f.Active
		out.Reasons = append(out.Reasons, AutoReason{Code: "cpu", Args: map[string]string{
			"cpu": strconv.Itoa(int(f.CPUPercent+0.5)) + "%", "commands": strconv.Itoa(len(f.Heavy)),
			"cores": strconv.FormatFloat(heavyCPU/100, 'f', 1, 64)}})
	}
	if n < AutoLimitFloor {
		n = AutoLimitFloor
		out.Reasons = append(out.Reasons, AutoReason{Code: "floor", Args: map[string]string{"min": strconv.Itoa(AutoLimitFloor)}})
	}
	if n > AutoLimitCeiling {
		n = AutoLimitCeiling
		out.Reasons = append(out.Reasons, AutoReason{Code: "ceiling", Args: map[string]string{"max": strconv.Itoa(AutoLimitCeiling)}})
	}
	out.Limit = n
	return out
}

func mib(b uint64) string {
	if b >= 1<<30 {
		return sysload.GiB(b) + " GB"
	}
	return strconv.FormatUint(b>>20, 10) + " MB"
}

// AutoParallelAgentsWindow is how far back a 429 holds a provider's workers.
const AutoParallelAgentsWindow = 10 * time.Minute

// AutoParallelAgents is the auto limit with no worker running, from the
// machine alone (agent.AutoParallelLimit adds the running commands, the
// workers and the providers' 429s).
func AutoParallelAgents() int {
	s := sysload.Read()
	return ComputeAutoLimit(AutoLimitFacts{Cores: s.Cores, CPUPercent: s.CPUPercent, MemTotal: s.MemTotal, MemUsed: s.MemUsed}).Limit
}

// HighParallelAgents is the level above which the settings warn about
// rate limits (HTTP 429), cost and local servers that serialize requests.
const HighParallelAgents = 8

// ParseMaxParallelAgents reads a max_parallel_agents setting value:
// "" or "default" = built-in default (nil); "0", "unlimited", "none",
// "bez limitu", "∞" or "inf" = no limit (0); otherwise a positive number.
func ParseMaxParallelAgents(s string) (*int, error) {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "", "default", "domyślnie", "domyslnie", "auto", "automatycznie":
		return nil, nil
	case "0", "unlimited", "none", "no limit", "bez limitu", "∞", "inf", "off":
		n := 0
		return &n, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return nil, fmt.Errorf("bad value %q (want a number, 0 or unlimited for no limit, or empty for auto)", s)
	}
	return &n, nil
}

// EffectiveMaxParallelAgents is the cap in force (0 = unlimited); unset is
// the auto limit at this moment.
func EffectiveMaxParallelAgents(p *int) int {
	if p == nil || *p < 0 {
		return AutoParallelAgents()
	}
	return *p
}

// ParseProviderAgentLimits reads "provider=N; provider2=N" (";" or ","
// separated). An empty string clears all per-provider caps.
func ParseProviderAgentLimits(s string) (map[string]int, error) {
	out := map[string]int{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || r == '\n' }) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, num, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, fmt.Errorf("bad entry %q (want provider=number)", part)
		}
		limit, err := ParseMaxParallelAgents(num)
		if err != nil || limit == nil {
			return nil, fmt.Errorf("bad limit in %q (want provider=number, 0 = no limit)", part)
		}
		out[name] = *limit
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// FormatProviderAgentLimits renders per-provider caps as "a=1; b=4".
func FormatProviderAgentLimits(m map[string]int) string {
	if len(m) == 0 {
		return ""
	}
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s=%d", name, m[name]))
	}
	return strings.Join(parts, "; ")
}

// ParallelAgentsHigh reports whether the configured cap deserves the
// rate-limit / cost / local-server warning (unlimited or above
// HighParallelAgents).
func ParallelAgentsHigh(p *int) bool {
	if p == nil || *p < 0 {
		return false // auto adapts to the machine and to 429s
	}
	n := EffectiveMaxParallelAgents(p)
	return n == 0 || n > HighParallelAgents
}
