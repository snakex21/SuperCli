package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/sysload"
)

// DefaultMaxParallelAgents is the fixed cap used before the default became
// "auto" (kept for SUPERCLI_MAX_ACTIVE_WORKERS-style overrides and tests).
const DefaultMaxParallelAgents = 6

// AutoParallelAgentsFor derives the worker limit from the machine and the
// providers' recent rate limits: half the logical processors, at most one
// worker per 2 GB of RAM, between 2 and 16; halved after a recent 429 and
// quartered after five or more (never below 1).
func AutoParallelAgentsFor(cores int, memTotal uint64, recent429 int) int {
	n := cores / 2
	if memTotal > 0 {
		if byRAM := int(memTotal / (2 << 30)); byRAM < n {
			n = byRAM
		}
	}
	if n < 2 {
		n = 2
	}
	if n > 16 {
		n = 16
	}
	switch {
	case recent429 >= 5:
		n /= 4
	case recent429 > 0:
		n /= 2
	}
	if n < 1 {
		n = 1
	}
	return n
}

// AutoParallelAgentsWindow is how far back a 429 lowers the auto limit.
const AutoParallelAgentsWindow = 10 * time.Minute

// AutoParallelAgents is the auto limit now (sysload and llm's 429 record).
func AutoParallelAgents() int {
	s := sysload.Read()
	return AutoParallelAgentsFor(s.Cores, s.MemTotal, llm.RecentRateLimits(time.Now().Add(-AutoParallelAgentsWindow)))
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
