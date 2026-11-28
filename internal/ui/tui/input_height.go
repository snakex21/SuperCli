package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// inputVisualRows counts the rows the input box needs to show value at the
// given text width: hard newlines plus soft wraps (word wrap, long words
// broken), so the box grows with a long line and the caret stays visible
// (visual QA: at 80 and 60 columns a long line kept a one-row box).
func inputVisualRows(value string, width int) int {
	if width < 1 {
		return max(1, strings.Count(value, "\n")+1)
	}
	rows := 0
	for _, line := range strings.Split(value, "\n") {
		rows += wrappedLineRows(line, width)
	}
	return max(1, rows)
}

func wrappedLineRows(line string, width int) int {
	rows, used := 1, 0
	for i, word := range strings.Split(line, " ") {
		w := lipgloss.Width(word)
		if i > 0 {
			w++ // the space before it
		}
		if used+w <= width {
			used += w
			continue
		}
		// The word starts a new row (without its space); a word longer than
		// a row is broken across rows.
		w = lipgloss.Width(word)
		if used > 0 {
			rows++
		}
		for w > width {
			rows++
			w -= width
		}
		used = w
	}
	// The caret after a full row needs the next row.
	if used >= width {
		rows++
	}
	return rows
}
