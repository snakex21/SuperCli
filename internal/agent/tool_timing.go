package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"supercli/internal/system/cmdhistory"
	"supercli/internal/tools"
	"supercli/internal/tools/ctxexec"
)

// toolTimingRecord describes one finished tool call for the duration history
// (sessions.db tool_call_timings). Pure logging: it changes nothing about the
// call and never blocks it (cmdhistory.Add queues).
func (l *Loop) toolTimingRecord(ctx context.Context, name, args string, started, ended time.Time, res tools.Result, err error) cmdhistory.Record {
	rec := cmdhistory.Record{
		SessionID: l.SessionID(),
		Tool:      name,
		Kind:      toolCallKind(name, args),
		Pattern:   cmdhistory.ToolPattern(name, json.RawMessage(args)),
		Started:   started,
		Ended:     ended,
		Status:    cmdhistory.StatusOK,
	}
	if w, ok := ctx.Value(workerSelfKey{}).(*Worker); ok && w != nil {
		rec.WorkerID = w.ID
	}
	if res.Execution != nil {
		code := res.Execution.ExitCode
		rec.ExitCode = &code
		rec.MaxQuiet = res.Execution.MaxQuiet
	}
	failure := err
	if failure == nil {
		failure = res.Err
	}
	switch {
	case failure == nil:
	case errors.Is(failure, context.Canceled) || ctx.Err() != nil:
		rec.Status = cmdhistory.StatusCanceled
	case errors.Is(failure, context.DeadlineExceeded) || (rec.ExitCode != nil && *rec.ExitCode == ctxexec.ExitTimeout):
		rec.Status = cmdhistory.StatusTimeout
	default:
		rec.Status = cmdhistory.StatusFailed
	}
	return rec
}
