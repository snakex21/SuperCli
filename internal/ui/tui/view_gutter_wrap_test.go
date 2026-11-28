package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestWrapKeepsToolAndCodeGutters(t *testing.T) {
	long := "    │ " + strings.Repeat("długi wiersz wyniku ", 8)
	code := "│ " + strings.Repeat("x", 120)
	for _, line := range []string{long, code} {
		rows := strings.Split(wrapKeepingGutters(line, 60), "\n")
		if len(rows) < 2 {
			t.Fatalf("not wrapped: %q", rows)
		}
		gutter := "    │ "
		if strings.HasPrefix(line, "│ ") {
			gutter = "│ "
		}
		for _, r := range rows {
			if !strings.HasPrefix(ansi.Strip(r), gutter) || ansi.StringWidth(r) > 60 {
				t.Fatalf("row lost its gutter or overflows: %q", r)
			}
		}
	}
	if got := expandTabs("ok\tx\tyy"); got != "ok  x   yy" {
		t.Fatalf("expandTabs = %q", got)
	}
}
