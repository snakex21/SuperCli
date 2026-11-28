package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"supercli/internal/storage/goal"
)

// DashboardSnapshot contains presentation data shared with the app runtime.
// Model/reasoning live in the header, worker activity in its own panel.
type DashboardSnapshot struct {
	Project, Directory, Limits, Account              string
	Orchestrator                                     bool
	Goal                                             goal.ProgressSnapshot
	SessionTokens, DailyTokens, SessionCap, DailyCap int64
}

type contextSnapshot struct {
	Used, Window, CompactAt int
	Cached, Evaluated       int
	HasCache                bool
	Requests                int
}

func (m Model) renderDashboard() string {
	if m.dashboardFn == nil {
		return ""
	}
	d := m.dashboardFn()
	if m.renderCache == nil {
		return m.renderDashboardSnapshot(d)
	}
	return m.cachedDashboard(d)
}

func (m Model) renderDashboardSnapshot(d DashboardSnapshot) string {
	rows := m.dashboardRows(d)
	if rows == 0 {
		return ""
	}
	width := max(1, m.width)
	sep := m.palette.StatusSep.Render(" · ")
	workspace := d.Project
	if workspace == "" {
		workspace = m.tr("tui.view_dashboard.87bb59ba2f")
	}
	head := m.palette.StatusKey.Render(workspace)
	if d.Directory != "" {
		// A long path loses its start, never its end (the folder name).
		room := width - lipgloss.Width(head) - lipgloss.Width(sep)
		if d.Orchestrator {
			room -= lipgloss.Width(sep) + lipgloss.Width(m.tr("tui.view_dashboard.bf24385098"))
		}
		head += sep + m.palette.StatusDim.Render(ellipsizeStart(d.Directory, max(8, room)))
	}
	if d.Orchestrator {
		head += sep + m.palette.HeaderMode.Render(m.tr("tui.view_dashboard.bf24385098"))
	}
	lines := []string{truncateVisible(head, width)}
	if d.Goal.Title != "" {
		progress := ""
		if d.Goal.Total > 0 {
			progress = fmt.Sprintf("%d/%d", d.Goal.Done, d.Goal.Total)
			if width >= 72 {
				progress = m.dashboardBar(d.Goal.Done, d.Goal.Total, 6) + " " + progress
			}
		}
		switch d.Goal.Verification {
		case "passed":
			progress += m.tr("tui.view_dashboard.fff41e4a7f")
		case "failed":
			progress += m.tr("tui.view_dashboard.af79559924")
		default:
			if d.Goal.Total > 0 && d.Goal.Done == d.Goal.Total {
				progress += m.tr("tui.view_dashboard.befa71bc8c")
			}
		}
		label := m.palette.StatusDim.Render(m.tr("tui.view_dashboard.a507c063ae"))
		right := m.palette.Success.Render(strings.TrimSpace(progress))
		if d.Goal.Verification == "failed" {
			right = m.palette.Error.Render(strings.TrimSpace(progress))
		}
		space := max(0, width-lipgloss.Width(label)-lipgloss.Width(right)-2)
		title := truncateVisible(strings.Join(strings.Fields(d.Goal.Title), " "), space)
		row := label + m.palette.StatusValue.Render(title)
		if right != "" {
			row += strings.Repeat(" ", max(1, width-lipgloss.Width(row)-lipgloss.Width(right))) + right
		}
		lines = append(lines, truncateVisible(row, width))
	}
	c := m.runtimeContext
	usage := dashboardTokens(d.SessionTokens, d.SessionCap)
	day := dashboardTokens(d.DailyTokens, d.DailyCap)
	ctxValue, ctxHint := m.tr("tui.view_dashboard.80cfa3e7f2"), m.tr("tui.view_dashboard.af47c586fc")
	if c.Window > 0 {
		pct := c.Used * 100 / c.Window
		ctxValue = fmt.Sprintf("%d%%  %s/%s", pct, compactTokens(c.Used), compactTokens(c.Window))
		ctxHint = m.dashboardBar(c.Used, c.Window, 10) + fmt.Sprintf(m.tr("tui.view_dashboard.7a9d492b82"), c.CompactAt)
	}
	cacheValue, cacheHint := m.tr("tui.view_dashboard.2087cb5f8b"), m.tr("tui.view_dashboard.e11d5bcbd3")
	if c.HasCache {
		cacheValue = fmt.Sprintf("%d%%", c.Cached*100/max(1, c.Cached+c.Evaluated))
		cacheHint = fmt.Sprintf(m.tr("tui.view_dashboard.0bb010975d"), compactTokens(c.Cached), compactTokens(c.Evaluated))
	}
	if c.Requests > 0 {
		cacheValue += fmt.Sprintf(m.tr("tui.view_dashboard.a879058ffb"), c.Requests)
	}
	if width >= 90 && m.height >= 22 && rows >= 6 {
		w := (width - 2) / 3
		cards := []string{
			m.dashboardCard(m.tr("tui.view_dashboard.a0dd543626"), usage+m.tr("tui.view_dashboard.e916532aff"), day+m.tr("tui.view_dashboard.c514d734bf"), w),
			m.dashboardCard(m.tr("tui.view_dashboard.a8bf80b5eb"), ctxValue, ctxHint, w),
			m.dashboardCard(strings.ToUpper(strings.TrimSpace(m.tr("tui.view_dashboard.beca2fd536"))), cacheValue, cacheHint, width-2*w-2),
		}
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, cards[0], " ", cards[1], " ", cards[2]))
	} else {
		lines = append(lines, truncateVisible(m.palette.StatusKey.Render(m.tr("tui.view_dashboard.4c1286c23c"))+usage+sep+m.palette.StatusDim.Render(day+m.tr("tui.view_dashboard.c514d734bf")), width))
		lines = append(lines, truncateVisible(m.palette.StatusKey.Render(m.tr("tui.view_dashboard.a61adb68ca"))+ctxValue+sep+m.palette.StatusDim.Render(m.tr("tui.view_dashboard.beca2fd536")+cacheValue), width))
	}
	if d.Limits != "" || d.Account != "" {
		limits := strings.TrimSpace(d.Limits)
		if d.Account != "" {
			if limits != "" {
				limits += " · "
			}
			limits += d.Account
		}
		lines = append(lines, truncateVisible(m.palette.StatusDim.Render(m.tr("tui.view_dashboard.3c3650a827")+limits), width))
	}
	// Compact rows are ordered by priority: workspace, goal, usage, context,
	// account limits. On a keyboard-sized screen, controls keep their space.
	if len(lines) > rows {
		lines = lines[:rows]
	}
	return strings.Join(lines, "\n")
}

func dashboardTokens(used, cap int64) string {
	s := compactTokens(int(used))
	if cap > 0 {
		s += "/" + compactTokens(int(cap))
	}
	return s
}

func (m Model) dashboardBar(used, total, size int) string {
	filled := 0
	if total > 0 {
		filled = min(size, max(0, used*size/total))
	}
	style := m.palette.Success
	if total > 0 && used*100/total >= 85 {
		style = m.palette.HeaderMode
	}
	if total > 0 && used*100/total >= 95 {
		style = m.palette.Error
	}
	return style.Render(strings.Repeat("━", filled)) + m.palette.StatusSep.Render(strings.Repeat("─", size-filled))
}

func (m Model) dashboardCard(label, value, hint string, width int) string {
	inner := max(1, width-4)
	body := m.palette.StatusDim.Render(truncateVisible(label, inner)) + "\n" +
		m.palette.StatusValue.Bold(true).Render(truncateVisible(value, inner)) + "\n" +
		m.palette.StatusDim.Render(truncateVisible(hint, inner))
	return m.palette.Panel.Padding(0, 1).Width(width - 2).Render(body)
}

// Layout only needs row counts, not a second render of all dashboard cards.
func (m Model) dashboardHeight() int {
	if m.dashboardFn == nil {
		return 0
	}
	return m.dashboardRows(m.dashboardFn())
}

func (m Model) dashboardRowBudget() int {
	if m.height <= 0 {
		return 8 // Full dashboard with both a goal and account limits.
	}
	budget := max(0, m.height-m.chromeHeight()-3)
	if m.height < 20 {
		budget = min(budget, 3)
	}
	return budget
}

func (m Model) dashboardRows(d DashboardSnapshot) int {
	extra := 0
	if d.Goal.Title != "" {
		extra++
	}
	if d.Limits != "" || d.Account != "" {
		extra++
	}
	budget := m.dashboardRowBudget()
	rows := 3
	if m.width >= 90 && m.height >= 22 && 6+extra <= budget {
		rows = 6
	}
	return min(rows+extra, budget)
}
