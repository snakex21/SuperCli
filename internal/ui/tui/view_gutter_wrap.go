package tui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// helpCommandLine is a /help row ("  /name          description"): its
// wrapped description continues under the description column.
var helpCommandLine = regexp.MustCompile(`^  /[A-Za-z0-9_-]+ +`)

// Gutters that frame tool output ("    │ ") and code blocks ("│ ").
var wrapGutters = []string{"    │ ", "│ "}

// wrapKeepingGutters wraps like ansi.Wrap, but a line that starts with a
// tool-output or code-frame gutter keeps that gutter on its continuation
// rows (visual QA: wrapped tool and code lines lost the "│" at 80 columns).
func wrapKeepingGutters(s string, width int) string {
	width = max(1, width)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if ansi.StringWidth(line) <= width {
			out = append(out, ansi.Wrap(line, width, ""))
			continue
		}
		plain := ansi.Strip(line)
		gutter := ""
		for _, g := range wrapGutters {
			if strings.HasPrefix(plain, g) {
				gutter = g
				break
			}
		}
		gw := ansi.StringWidth(gutter)
		if gutter == "" {
			// Hanging indent: a /help row continues under its description,
			// an indented line under its indentation.
			indent := 0
			if m := helpCommandLine.FindString(plain); m != "" {
				indent = len(m)
			} else {
				indent = len(plain) - len(strings.TrimLeft(plain, " "))
			}
			if indent > 0 && width > indent+12 {
				rows := strings.Split(ansi.Wrap(ansi.TruncateLeft(line, indent, ""), width-indent, ""), "\n")
				head := ansi.Truncate(line, indent, "")
				for i, row := range rows {
					if i == 0 {
						out = append(out, head+row)
					} else {
						out = append(out, strings.Repeat(" ", indent)+row)
					}
				}
				continue
			}
		}
		if gutter == "" || width <= gw+8 {
			out = append(out, ansi.Wrap(line, width, ""))
			continue
		}
		prefix := ansi.Truncate(line, gw, "")
		body := ansi.TruncateLeft(line, gw, "")
		for _, row := range strings.Split(ansi.Wrap(body, width-gw, ""), "\n") {
			out = append(out, prefix+row)
		}
	}
	return strings.Join(out, "\n")
}

// expandTabs replaces tabs with spaces to the next 4-column stop (a terminal
// cell count, so tool output keeps its alignment instead of collapsing).
func expandTabs(line string) string {
	if !strings.Contains(line, "\t") {
		return line
	}
	var b strings.Builder
	col := 0
	for _, r := range line {
		if r == '\t' {
			n := 4 - col%4
			b.WriteString(strings.Repeat(" ", n))
			col += n
			continue
		}
		b.WriteRune(r)
		col += ansi.StringWidth(string(r))
	}
	return b.String()
}

// ellipsizeStart shortens s to width cells by cutting its start (…\name).
func ellipsizeStart(s string, width int) string {
	if ansi.StringWidth(s) <= width || width < 2 {
		return s
	}
	return "…" + ansi.TruncateLeft(s, ansi.StringWidth(s)-(width-1), "")
}
