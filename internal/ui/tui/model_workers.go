package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"supercli/internal/agent"
)

type workerView struct {
	id, agent, status, activity string
	run                         int
	firstCallID, parentCallID   string
	fast                        bool // Codex fast mode on for the run's model (⚡)
	// bg lists the worker's commands running in the background (the
	// bg_commands progress event); runtimes are computed when drawn.
	bg []workerBgCommand
}

type workerBgCommand struct {
	ID        string `json:"id"`
	Pattern   string `json:"pattern"`
	Command   string `json:"command"`
	StartedMS int64  `json:"started_ms"`
	UsualMS   int64  `json:"usual_ms"`
}

// workerBgText is "⧗ check.py gui-build 12:30 (usual ~14 min)" for each
// background command of a worker.
func (m Model) workerBgText(bg []workerBgCommand, now time.Time) string {
	var parts []string
	for _, c := range bg {
		name := c.Pattern
		if name == "" {
			name = c.Command
		}
		elapsed := now.Sub(time.UnixMilli(c.StartedMS))
		if elapsed < 0 {
			elapsed = 0
		}
		s := fmt.Sprintf("⧗ %s %d:%02d", name, int(elapsed.Minutes()), int(elapsed.Seconds())%60)
		if c.UsualMS > 0 {
			s += " (" + fmt.Sprintf(m.tr("tui.worker.bg_usual"), max(1, int((time.Duration(c.UsualMS)*time.Millisecond+30*time.Second)/time.Minute))) + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " · ")
}

func workerDisplayName(id string, languages ...string) string {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if strings.HasPrefix(id, "worker-") {
		return fmt.Sprintf(textFor(language, "tui.worker.name"), strings.TrimPrefix(id, "worker-"))
	}
	return id
}

// Updates arrive on Bubble Tea's event loop. Rendering never queries a worker
// or a provider, and the panel keeps only compact presentation state.
func (m *Model) updateWorkerView(e agent.WorkerProgressEvent) {
	if e.TaskID == "" {
		return
	}
	var w *workerView
	for i := range m.workerViews {
		if m.workerViews[i].id == e.TaskID {
			w = &m.workerViews[i]
			break
		}
	}
	if w == nil {
		// Match the worker registry's retention without growing forever.
		if len(m.workerViews) >= 26 {
			for i, old := range m.workerViews {
				if old.status != "running" {
					m.workerViews = append(m.workerViews[:i], m.workerViews[i+1:]...)
					break
				}
			}
		}
		m.workerViews = append(m.workerViews, workerView{id: e.TaskID})
		w = &m.workerViews[len(m.workerViews)-1]
	}
	// A fresh root can reuse worker IDs and start at run 1. The first
	// invocation's call identity distinguishes that from a delayed old start.
	if e.Kind == "started" && e.Run == 1 && e.ParentCallID != "" &&
		e.ParentCallID != w.firstCallID && e.ParentCallID != w.parentCallID {
		w.run = 0
		w.firstCallID = e.ParentCallID
	}
	if e.Run > 0 && e.Run < w.run {
		return
	}
	if e.Run == 0 && w.run > 0 {
		if (e.ParentCallID != "" && e.ParentCallID != w.parentCallID) ||
			(e.Kind == "finished" && e.ParentCallID == "") {
			return
		}
	}
	if e.Run > 0 {
		w.run = e.Run
	}
	if e.Kind == "started" {
		w.parentCallID = e.ParentCallID
	}
	if e.Model != "" {
		w.fast = e.Fast
	}
	if e.Agent != "" {
		w.agent = e.Agent
	}
	switch e.Kind {
	case "started":
		w.status = "running"
		w.activity = compactWorkerText(e.Prompt, 140)
	case "tool_call":
		w.status = "running"
		w.activity = toolLabel(m.language, e.Tool)
		if summary := summarizeToolCall(e.Tool, e.Args, m.language); summary != "" {
			w.activity += " · " + compactWorkerText(summary, 120)
		}
	case "tool_result":
		w.activity = m.tr("tui.model_workers.f048140d0f")
		if e.Err != "" {
			w.activity = compactWorkerText(e.Err, 140)
		}
	case "steering_delivered":
		w.activity = toolLabel(m.language, "send_message") + " · " + m.tr("tui.model_workers.a4c3ed04a9")
	case "steering_rejected":
		w.activity = toolLabel(m.language, "send_message") + " · " + m.tr("tui.model_workers.5d28a90f44")
	case "bg_commands":
		w.bg = nil
		_ = json.Unmarshal([]byte(e.Output), &w.bg)
		for _, c := range w.bg {
			name := c.Command
			if name == "" {
				name = c.Pattern
			}
			noteBackgroundCommand(c.ID, name)
		}
	case "waiting_slot":
		// Worker limit reached: queued, not refused (agent/worker_queue.go).
		w.status = "created"
		if e.Status == "waiting" {
			w.status = "waiting_slot"
		}
	case "finished":
		w.status = e.Status
		w.activity = ""
		w.bg = nil
	}
	m.resizeViewport()
}

func (m Model) workerPanelLines() []string {
	if len(m.workerViews) == 0 || (m.height > 0 && m.height < 16) {
		return nil
	}
	limit := 7
	if m.height > 0 && m.height/4 < limit {
		limit = m.height / 4
	}
	workers := append([]workerView(nil), m.workerViews...)
	sort.SliceStable(workers, func(i, j int) bool {
		a, b := workers[i], workers[j]
		if (a.status == "running") != (b.status == "running") {
			return a.status == "running"
		}
		an, _ := strconv.Atoi(strings.TrimPrefix(a.id, "worker-"))
		bn, _ := strconv.Atoi(strings.TrimPrefix(b.id, "worker-"))
		return an < bn
	})
	active := 0
	for _, w := range workers {
		if w.status == "running" {
			active++
		}
	}
	width := m.width
	if width <= 0 {
		width = 80
	}
	lines := []string{m.palette.InputHint.Render(ansi.Truncate(
		fmt.Sprintf("%s · %s: %d / %d", m.tr("tui.model_workers.7a1ec9fe6c"),
			m.tr("tui.model_workers.9687961165"), active, len(workers)), width, "…"))}
	slots := limit - 1
	if len(workers) > slots {
		slots--
	}
	for i, w := range workers {
		if i >= slots {
			break
		}
		state, icon := m.tr("tui.model_workers.dd5ace9e01"), "●"
		style := m.palette.HeaderMode
		switch w.status {
		case "done":
			state, icon, style = m.tr("tui.model_workers.a4c3ed04a9"), "✓", m.palette.Success
		case "failed":
			state, icon, style = m.tr("tui.model_workers.5d28a90f44"), "×", m.palette.Error
		case "stopped":
			state, icon, style = m.tr("tui.model_workers.8322e87d24"), "–", m.palette.InputHint
		case "paused":
			// A budget pause is not a failure: neutral, resumable.
			state, icon, style = m.tr("tui.model_workers.paused_budget"), "⏸", m.palette.InputHint
		case "paused_loop":
			state, icon, style = m.tr("tui.model_workers.paused_loop"), "⏸", m.palette.InputHint
		case "waiting_slot":
			state, icon, style = m.tr("tui.worker.queued"), "…", m.palette.InputHint
		}
		name := workerDisplayName(w.id, m.language)
		if w.fast {
			name += " ⚡"
		}
		line := fmt.Sprintf("%s %s · %s · %s", icon, name, w.agent, state)
		if w.activity != "" {
			line += " · " + w.activity
		}
		if len(w.bg) > 0 {
			line += " · " + m.workerBgText(w.bg, time.Now())
		}
		lines = append(lines, style.Render(ansi.Truncate(line, width, "…")))
	}
	if len(workers) > slots {
		lines = append(lines, m.palette.InputHint.Render(ansi.Truncate(
			fmt.Sprintf("+%d · /workers", len(workers)-slots), width, "…")))
	}
	return lines
}
