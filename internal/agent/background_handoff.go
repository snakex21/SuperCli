package agent

import "sync/atomic"

// reportHandoff names the loop that currently runs this loop's conversation.
// GUI hosts build a fresh Loop per turn; a worker started by an earlier turn
// still reports through the earlier (now detached) loop. If that report were
// saved by the detached loop while a newer loop runs, the newer run's context
// projection would cover its sequence without containing it, and the model
// would never read it. Handing it to the running loop delivers it at that
// loop's next safe history boundary (or when it goes idle) instead.
type reportHandoff struct {
	target atomic.Pointer[func() *Loop]
}

// SetReportHandoff installs the host's lookup of the loop now running the
// same conversation (nil when none). Only same-session loops may be returned.
func (l *Loop) SetReportHandoff(target func() *Loop) {
	if target == nil {
		l.reportHandoff.target.Store(nil)
		return
	}
	l.reportHandoff.target.Store(&target)
}

// handOffReport enqueues a scoped report on the running loop of the same
// conversation. It reports false when this loop must deliver it itself.
func (l *Loop) handOffReport(message backgroundMessage) bool {
	lookup := l.reportHandoff.target.Load()
	if lookup == nil || message.epoch != l.conversationEpoch.Load() {
		return false
	}
	target := (*lookup)()
	if target == nil || target == l {
		return false
	}
	message.epoch = target.conversationEpoch.Load()
	target.enqueueBackgroundMessage(message)
	return true
}
