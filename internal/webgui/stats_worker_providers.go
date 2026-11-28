package webgui

import (
	"strings"

	"supercli/internal/system/config"
)

// workerProviderTypes lists the provider types of a conversation's workers
// (their models, e.g. "codex/gpt-6.2-sol") and of the configured task_model,
// so a Claude conversation whose workers use ChatGPT shows both plans.
func (e *Engine) workerProviderTypes(sessionID string, tc config.TomlConfig) []string {
	var refs []string
	if m := strings.TrimSpace(tc.TaskModel); m != "" {
		refs = append(refs, m)
	}
	if e.workers != nil && sessionID != "" {
		for _, w := range e.workers.List() {
			s := w.Snapshot()
			if s.SessionID == sessionID && strings.TrimSpace(s.Model) != "" {
				refs = append(refs, s.Model)
			}
		}
	}
	var out []string
	for _, ref := range refs {
		// "provider/model": the named provider's type (as task routing reads it).
		name, _, ok := strings.Cut(strings.TrimSpace(ref), "/")
		if !ok {
			continue
		}
		typ := ""
		for _, p := range tc.Providers {
			if p.Name == name && !p.Disabled {
				typ = string(p.Type)
			}
		}
		if typ == "" {
			continue
		}
		found := false
		for _, have := range out {
			found = found || have == typ
		}
		if !found {
			out = append(out, typ)
		}
	}
	return out
}
