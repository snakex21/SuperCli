package agent

import (
	"errors"
	"strings"

	"supercli/internal/llm"
)

// Why a worker ended. A run that broke on the way to the model (the stream
// was cut: "stream error: stream ID 977; INTERNAL_ERROR; received from peer",
// a reset, a lost network, a 5xx, a login that could not be renewed offline)
// did not fail its task: it was interrupted from outside, like a restart. In
// 1.0.49 such a worker was stored as "failed" and the automatic turn's gate
// read every "failed" as a failure of the task, so worker-612 (stream cut
// with INTERNAL_ERROR) was refused a resume. The cause is now classified from
// the typed error when the run ends, and from the saved error text for a
// worker loaded from storage, and the coordinator gets it as a fact.

// Worker end causes. External ones are not failures of the task.
const (
	EndCauseTask       = "task"         // the task itself failed (model, tool or work error)
	EndCauseConnection = "connection"   // the model's stream or connection broke (HTTP/2 reset, EOF, reset by peer)
	EndCauseNetwork    = "network"      // the network went away (and stayed away for the network wait)
	EndCauseProvider   = "provider"     // the provider's server failed or was overloaded (5xx, 429, overloaded)
	EndCauseAuth       = "auth offline" // the login could not be renewed because the token server was out of reach
	EndCauseRestart    = "restart"      // the app or the computer stopped while it worked
	EndCauseUsageLimit = "usage limit"  // the subscription's usage limit was reached
	EndCauseWatchdog   = "watchdog"     // SuperCli stopped it after no progress
	EndCauseStopped    = "stopped"      // stopped by the user or task_stop
)

// endCauseExternal reports a cause from outside the task: the work was cut,
// not done wrong. Usage limits and the watchdog are their own facts.
func endCauseExternal(cause string) bool {
	switch cause {
	case EndCauseConnection, EndCauseNetwork, EndCauseProvider, EndCauseAuth, EndCauseRestart:
		return true
	}
	return false
}

// endCauseText is the cause as the coordinator reads it.
func endCauseText(cause string) string {
	switch cause {
	case EndCauseConnection:
		return "the connection to the model broke (stream or transport error, external, not the task)"
	case EndCauseNetwork:
		return "the network went away (external, not the task)"
	case EndCauseProvider:
		return "the provider's server failed or was overloaded (external, not the task)"
	case EndCauseAuth:
		return "the login could not be renewed without a network (external, not the task)"
	case EndCauseRestart:
		return "the app or the computer stopped while it worked (external, not the task)"
	case EndCauseUsageLimit:
		return "the subscription's usage limit was reached"
	case EndCauseWatchdog:
		return "SuperCli stopped it after no progress (watchdog)"
	case EndCauseStopped:
		return "it was stopped on request"
	}
	return "its task failed (a model, tool or work error, not a connection problem)"
}

// classifyWorkerEnd classifies the error a run ended with (typed first, the
// text only where a type was lost on the way).
func classifyWorkerEnd(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case IsNetworkStop(err):
		return EndCauseNetwork
	case llm.IsAuthOffline(err):
		return EndCauseAuth
	case isUsageLimitText(err.Error()):
		return EndCauseUsageLimit
	}
	var response *llm.HTTPResponseError
	if errors.As(err, &response) {
		if response.Status >= 500 || response.Status == 429 || response.Status == 408 {
			return EndCauseProvider
		}
		return EndCauseTask
	}
	if llm.IsStreamTransportFailure(err) || isNetworkDrop(err) || isTransientStreamError(err) {
		return EndCauseConnection
	}
	var stream *llm.ProviderStreamError
	if errors.As(err, &stream) && stream.Class() == llm.RetryTransient {
		return EndCauseProvider
	}
	return workerEndCauseFromText("failed", err.Error())
}

// streamTransportMarkers are the texts of a broken HTTP/2 stream or
// connection, as saved with a worker (the typed error is gone after a
// restart). INTERNAL_ERROR, PROTOCOL_ERROR, CANCEL and the like are HTTP/2
// reset codes sent by the peer, never a statement about the task.
var streamTransportMarkers = []string{
	"stream error: stream id", "received from peer", "http2:", "goaway",
	"internal_error", "refused_stream", "enhance_your_calm",
	"stream ended before", "sse: empty stream", "server closed the stream",
}

// workerEndCauseFromText classifies a saved worker's state and error text.
func workerEndCauseFromText(status, lastError string) string {
	switch status {
	case "stopped":
		return EndCauseStopped
	case WorkerStatusInterrupted:
		if strings.Contains(strings.ToLower(lastError), "network stop") {
			return EndCauseNetwork
		}
		return EndCauseRestart
	case "failed":
	default:
		return ""
	}
	low := strings.ToLower(lastError)
	switch {
	case strings.Contains(low, "stopped by request"):
		return EndCauseStopped
	case isUsageLimitText(lastError):
		return EndCauseUsageLimit
	case strings.Contains(low, "network stop"):
		return EndCauseNetwork
	case strings.Contains(low, "no network connection"):
		return EndCauseAuth
	case strings.Contains(low, "no progress for"):
		return EndCauseWatchdog
	}
	for _, marker := range streamTransportMarkers {
		if strings.Contains(low, marker) {
			return EndCauseConnection
		}
	}
	for _, marker := range transientStreamErrors {
		if strings.Contains(low, marker) {
			return EndCauseConnection
		}
	}
	for _, marker := range networkDropMarkers {
		if strings.Contains(low, marker) {
			return EndCauseConnection
		}
	}
	if autoResumeTransientRe.MatchString(lastError) {
		return EndCauseProvider
	}
	return EndCauseTask
}

// workerEndCause is the cause of a worker's end: the one classified when its
// run ended, else from its saved state and error text.
func (l *Loop) workerEndCause(id, status, lastError string) string {
	if l.workerStatusSource != nil {
		for _, s := range l.workerStatusSource() {
			if s.ID == id && s.EndCause != "" && s.Status == status {
				return s.EndCause
			}
		}
	}
	return workerEndCauseFromText(status, lastError)
}
