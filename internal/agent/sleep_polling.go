package agent

import (
	"regexp"

	"supercli/internal/llm"
)

// Sleep-polling guard (Minecraft-session audit): workers waited for builds
// with ctx_execute "sleep 60" / Start-Sleep / python time.sleep in a loop,
// each call a model step and a cache write. Three steps in a row that only
// sleep are flagged as a loop once per streak.

var sleepCommandRe = regexp.MustCompile(`(?i)(\bstart-sleep\b|\btime\.sleep\s*\(|\bsleep\b["',\s]+\d|\btimeout(\.exe)?\b["',\s]+/t\b|\bping\b["',\s]+-n\b)`)

const sleepPollStreak = 3

const sleepPollWarning = "Loop warning: the last steps only slept and polled. Repeated sleep-polling is a loop. " +
	"A long build or test run with ctx_execute continues in the background past its timeout_ms and its end arrives as a notification (no calls needed); " +
	"for a process_session server or watcher use process_session wait. Do not sleep in a loop."

// SleepPollNotice is the chat notice of the guard (translated by the GUI).
const SleepPollNotice = "sleep polling: loop warning injected"

// noteSleepPolling counts consecutive steps whose tool calls only sleep and
// returns the warning when a streak reaches the limit.
func (l *Loop) noteSleepPolling(calls []llm.ToolCall) string {
	sleeping := len(calls) > 0
	for _, c := range calls {
		if c.Name != "ctx_execute" || !sleepCommandRe.MatchString(c.Arguments) {
			sleeping = false
			break
		}
	}
	if !sleeping {
		l.sleepPollSteps = 0
		return ""
	}
	l.sleepPollSteps++
	if l.sleepPollSteps != sleepPollStreak {
		return ""
	}
	return sleepPollWarning
}
