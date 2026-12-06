package webgui

import (
	"context"
	"fmt"
	"strings"

	"supercli/internal/agent"
	"supercli/internal/llm"
	"supercli/internal/storage/session"
)

// shouldQueuePreflight installs a lazy source until this session has had a
// project turn. Actual collection is decided by Loop's route, not a second
// frontend classifier. The marker also covers a light turn promoted by tools
// or an attachment; older transcripts retain the conservative keyword fallback.
func shouldQueuePreflight(initial []llm.Message) bool {
	routes := agent.DefaultRouteMap()
	for _, msg := range initial {
		if !llm.IsConversationUserTurn(msg) {
			continue
		}
		if strings.Contains(msg.TextOnly().Content, "Repo state (auto-collected):") {
			return false
		}
		mode, confident := routes.ClassifyConfident(msg.TextOnly().Content)
		if !confident || mode == agent.RouteCoordinator {
			return false
		}
	}
	return true
}

// sessionState opens the persistent session store, creates a new session when
// no id was supplied, or loads existing messages when the browser continues a
// chat. The returned close function must be called after the run completes.
func (e *Engine) sessionState(ctx context.Context, prompt, requestedID, home string) ([]llm.Message, agent.SessionWriter, string, error) {
	store, err := e.sessionStore()
	if err != nil {
		return nil, nil, "", fmt.Errorf("open session store: %w", err)
	}

	requestedID = strings.TrimSpace(requestedID)
	provider, model, reasoning := e.RuntimeSelection()
	if requestedID == "" {
		// The first title is deterministic and local — set right here,
		// zero inference, so the session is named instantly and the
		// model slot stays free for the actual answer. The nicer LLM
		// title runs later, after the stream + idle (see title.go).
		title := summarizeHistoryMessage(prompt, sessionTitleMaxRunes)
		sess, err := store.Create(home, model, title)
		if err != nil {
			return nil, nil, "", fmt.Errorf("create session: %w", err)
		}
		if err := store.SetRuntime(sess.ID, provider, model, reasoning); err != nil {
			return nil, nil, "", fmt.Errorf("save session runtime: %w", err)
		}
		return nil, session.NewWriterAt(store, sess.ID, 0), sess.ID, nil
	}

	meta, err := store.Get(requestedID)
	if err != nil {
		return nil, nil, "", fmt.Errorf("resume session: %w", err)
	}
	if !sameSessionWorkspace(meta.Cwd, home) {
		return nil, nil, "", fmt.Errorf("resume session: %w", errSessionOutsideWorkspace)
	}
	if err := store.SetRuntime(requestedID, provider, model, reasoning); err != nil {
		return nil, nil, "", fmt.Errorf("save session runtime: %w", err)
	}
	// The boundary lets this run's projection record a worker report an
	// earlier (detached) loop saves while this one works: the next read shows
	// it to the model instead of hiding it under this run's view.
	initial, boundary, err := store.ReadModelContextAt(ctx, requestedID)
	if err != nil {
		return nil, nil, "", fmt.Errorf("read session messages: %w", err)
	}
	if strings.TrimSpace(meta.Title) == "" {
		// Sessions started in the TUI carry no title; continuing one in the
		// GUI names it locally from its first prompt (no model call).
		first := prompt
		for _, msg := range initial {
			if llm.IsConversationUserTurn(msg) && strings.TrimSpace(msg.TextOnly().Content) != "" {
				first = msg.TextOnly().Content
				break
			}
		}
		persistLocalSessionTitle(store, requestedID, first)
	}
	return initial, session.NewWriterAt(store, requestedID, boundary), requestedID, nil
}
