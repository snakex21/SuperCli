package config

import (
	"strings"
	"testing"
)

func TestParseMaxParallelAgents(t *testing.T) {
	for in, want := range map[string]int{"0": 0, "unlimited": 0, "bez limitu": 0, "∞": 0, "3": 3, " 12 ": 12} {
		got, err := ParseMaxParallelAgents(in)
		if err != nil || got == nil || *got != want {
			t.Errorf("ParseMaxParallelAgents(%q) = %v, %v; want %d", in, got, err, want)
		}
	}
	if got, err := ParseMaxParallelAgents(""); err != nil || got != nil {
		t.Errorf("empty = %v, %v; want default (nil)", got, err)
	}
	for _, bad := range []string{"-1", "many", "2.5"} {
		if _, err := ParseMaxParallelAgents(bad); err == nil {
			t.Errorf("ParseMaxParallelAgents(%q) accepted", bad)
		}
	}
	if n := EffectiveMaxParallelAgents(nil); n < AutoLimitFloor || n > AutoLimitCeiling {
		t.Fatalf("auto default = %d, want %d-%d", n, AutoLimitFloor, AutoLimitCeiling)
	}
	zero, nine, four := 0, 9, 4
	if !ParallelAgentsHigh(&zero) || !ParallelAgentsHigh(&nine) || ParallelAgentsHigh(&four) || ParallelAgentsHigh(nil) {
		t.Fatal("warning threshold: unlimited or > 8 only")
	}
}

func TestProviderAgentLimitsRoundTrip(t *testing.T) {
	m, err := ParseProviderAgentLimits(" lmstudio=1; openrouter = 4 ,codex=unlimited")
	if err != nil {
		t.Fatal(err)
	}
	if m["lmstudio"] != 1 || m["openrouter"] != 4 || m["codex"] != 0 || len(m) != 3 {
		t.Fatalf("limits = %v", m)
	}
	if got := FormatProviderAgentLimits(m); got != "codex=0; lmstudio=1; openrouter=4" {
		t.Fatalf("format = %q", got)
	}
	if m, err := ParseProviderAgentLimits(""); err != nil || m != nil {
		t.Fatalf("empty = %v, %v", m, err)
	}
	for _, bad := range []string{"lmstudio", "=2", "x=-1"} {
		if _, err := ParseProviderAgentLimits(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestMergeKeepsParallelAgentSettings(t *testing.T) {
	n := 0
	var dst TomlConfig
	mergeToml(&dst, TomlConfig{MaxParallelAgents: &n, MaxParallelAgentsPerProvider: map[string]int{"lmstudio": 1}})
	if dst.MaxParallelAgents == nil || *dst.MaxParallelAgents != 0 || dst.MaxParallelAgentsPerProvider["lmstudio"] != 1 {
		t.Fatalf("merged = %+v", dst)
	}
}

// The auto worker limit comes from measured facts: free memory beyond a
// reserve divided by what a worker costs now, held while running commands
// saturate the CPU, between AutoLimitFloor and AutoLimitCeiling.
func TestComputeAutoLimit(t *testing.T) {
	const gb, mb = uint64(1 << 30), uint64(1 << 20)
	codes := func(a AutoLimit) string {
		var c []string
		for _, r := range a.Reasons {
			c = append(c, r.Code)
		}
		return strings.Join(c, ",")
	}
	for _, tc := range []struct {
		name  string
		f     AutoLimitFacts
		limit int
		codes string
	}{
		// A 2-4 core CI runner with 16 GB and no commands: workers that wait
		// on the API cost ~nothing, so four (and more) run at once.
		{"ci runner, idle", AutoLimitFacts{Cores: 2, CPUPercent: 30, MemTotal: 16 * gb, MemUsed: 4 * gb}, 32, "memory,ceiling"},
		{"small machine", AutoLimitFacts{Cores: 4, CPUPercent: 10, MemTotal: 4 * gb, MemUsed: 1 * gb, Active: 1}, 1 + 8, "memory"},
		// A build using 3 GB sets the cost of the next worker.
		{"builds cost memory", AutoLimitFacts{Cores: 16, CPUPercent: 40, MemTotal: 32 * gb, MemUsed: 14 * gb, Active: 3,
			Heavy: []HeavyCommand{{CPUPercent: 400, Memory: 3 * gb}, {CPUPercent: 100, Memory: 500 * mb}}}, 3 + 4, "memory"},
		// Saturated CPU, taken by the commands: no growth beyond the running.
		{"cpu saturated by commands", AutoLimitFacts{Cores: 8, CPUPercent: 97, MemTotal: 64 * gb, MemUsed: 8 * gb, Active: 5,
			Heavy: []HeavyCommand{{CPUPercent: 700, Memory: gb}}}, 5, "memory,cpu"},
		// Saturated by something else (not our commands): memory decides.
		{"cpu busy elsewhere", AutoLimitFacts{Cores: 8, CPUPercent: 97, MemTotal: 16 * gb, MemUsed: 8 * gb, Active: 2,
			Heavy: []HeavyCommand{{CPUPercent: 50, Memory: gb}}}, 2 + 6, "memory"},
		{"no memory left", AutoLimitFacts{Cores: 8, CPUPercent: 20, MemTotal: 16 * gb, MemUsed: 15 * gb}, AutoLimitFloor, "memory,floor"},
		{"memory unknown", AutoLimitFacts{Cores: 8, CPUPercent: -1}, DefaultMaxParallelAgents, "memory_unknown"},
	} {
		got := ComputeAutoLimit(tc.f)
		if got.Limit != tc.limit || codes(got) != tc.codes {
			t.Errorf("%s: limit %d (%s), want %d (%s); %s", tc.name, got.Limit, codes(got), tc.limit, tc.codes, got.Text())
		}
	}
	got := ComputeAutoLimit(AutoLimitFacts{Cores: 8, CPUPercent: 20, MemTotal: 16 * gb, MemUsed: 10 * gb, Heavy: []HeavyCommand{{Memory: 2 * gb}}})
	if txt := got.Text(); !strings.Contains(txt, "4.0 GB free beyond the 2.0 GB reserve, about 2.0 GB per worker, room for 2 more") {
		t.Errorf("text = %q", txt)
	}
	for _, v := range []string{"", "auto", "automatycznie", "default"} {
		if p, err := ParseMaxParallelAgents(v); err != nil || p != nil {
			t.Errorf("%q = %v %v, want auto (nil)", v, p, err)
		}
	}
}
