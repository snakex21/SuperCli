package tui

import (
	"strings"
	"testing"
)

func TestInputVisualRowsCountsSoftWraps(t *testing.T) {
	for _, tc := range []struct {
		value string
		width int
		want  int
	}{
		{"", 70, 1},
		{"short", 70, 1},
		{"a\nb\nc", 70, 3},
		{strings.Repeat("słowo ", 30), 70, 3}, // 180 cells
		{strings.Repeat("x", 150), 70, 3},
		{strings.Repeat("ab ", 10) + "\n" + strings.Repeat("y", 75), 70, 3},
	} {
		if got := inputVisualRows(tc.value, tc.width); got != tc.want {
			t.Errorf("rows(%q, %d) = %d, want %d", tc.value[:min(len(tc.value), 20)], tc.width, got, tc.want)
		}
	}
}
