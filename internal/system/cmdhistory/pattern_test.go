package cmdhistory

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCommandPatternGroupsEqualRuns(t *testing.T) {
	cases := []struct {
		a, b []string
		want string
	}{
		{[]string{"python", `C:\proj\scripts\check.py`, "gui-build"}, []string{"py", "scripts/check.py", "gui-build"}, "check.py gui-build"},
		{[]string{"zig", "build", "test", "-Doptimize=ReleaseFast", "-j8"}, []string{"zig.exe", "build", "test", "-Doptimize=ReleaseFast", "-j8"}, "zig build test -Doptimize=ReleaseFast -j8"},
		{[]string{"go", "test", "-count=1", "./internal/agent"}, []string{"go", "test", "-count=1", "./internal/agent"}, "go test -count=<n> <path>"},
		{[]string{"cmd", "/c", `cd /d C:x && zig build bench`}, []string{"cmd", "/c", "zig build bench"}, "zig build bench"},
		{[]string{"git", "show", "0123abcd9f"}, []string{"git", "show", "ffeeddccbb"}, "git show <hash>"},
	}
	for _, c := range cases {
		a, b := CommandPattern(c.a), CommandPattern(c.b)
		if a != c.want || b != c.want {
			t.Errorf("CommandPattern(%q)=%q, (%q)=%q, want %q", c.a, a, c.b, b, c.want)
		}
	}
	if CommandPattern([]string{"zig", "build", "-Doptimize=Debug"}) == CommandPattern([]string{"zig", "build", "-Doptimize=ReleaseFast"}) {
		t.Fatal("different build modes must not share a history")
	}
}

func TestToolPattern(t *testing.T) {
	got := ToolPattern("ctx_execute", json.RawMessage(`{"command":["python","check.py","gui-build"],"timeout_ms":900000}`))
	if got != "check.py gui-build" {
		t.Fatalf("got %q", got)
	}
	if ToolPattern("file_read", json.RawMessage(`{"path":"x"}`)) != "" {
		t.Fatal("non-command tools group by tool name only")
	}
}

func TestSummarizeMedianP90(t *testing.T) {
	var samples []Sample
	for i := 1; i <= 10; i++ {
		samples = append(samples, Sample{Duration: time.Duration(i) * time.Minute, MaxQuiet: time.Duration(i) * time.Second})
	}
	s := Summarize(samples)
	if s.Count != 10 || s.Median != 5*time.Minute || s.P90 != 9*time.Minute || s.QuietP90 != 9*time.Second {
		t.Fatalf("stats %+v", s)
	}
}
