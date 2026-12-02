package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"supercli/internal/llm"
)

// Switching fast mode off reaches a worker that is already running: its
// next request goes without service_tier. Two ways to switch off: the role
// setting (task_fast_mode = off), and the main chat's per-model setting
// while the role follows it ("jak główny"). The mock backend flips the
// setting while answering the worker's first request (a tool call), so the
// second request of the same run shows the effect. Mock backend only.
func TestRunningWorkerStopsFastModeOnNextRequest(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name          string
		start, switch_ func()
	}{
		{"task_fast_mode on -> off",
			func() { llm.SetCodexFastModels(nil); llm.SetCodexFastRoles(map[string]*bool{llm.FastRoleTask: &on}) },
			func() { llm.SetCodexFastRoles(map[string]*bool{llm.FastRoleTask: &off}) }},
		{"main per-model on -> off, worker as main",
			func() { llm.SetCodexFastModels([]string{"run-fast"}); llm.SetCodexFastRoles(nil) },
			func() { llm.SetCodexFastModels(nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var tiers []any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/models"):
					_, _ = io.WriteString(w, `{"models":[{"slug":"run-fast","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
						"service_tiers":[{"id":"priority","name":"Fast","description":"1.5x speed, increased usage"}]}]}`)
				case strings.HasSuffix(r.URL.Path, "/responses"):
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					tiers = append(tiers, body["service_tier"])
					first := len(tiers) == 1
					mu.Unlock()
					w.Header().Set("Content-Type", "text/event-stream")
					if first {
						tc.switch_() // the user switches fast mode off mid-run
						fmt.Fprint(w, `data: {"type":"response.output_item.done","item":{"type":"function_call","name":"no_such_tool","arguments":"{}","call_id":"call_1"}}`+"\n\n")
					} else {
						fmt.Fprint(w, `data: {"type":"response.output_text.delta","delta":"done"}`+"\n\n")
					}
					fmt.Fprint(w, `data: {"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`+"\n\n")
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			oldModels := llm.CodexFastModels()
			t.Cleanup(func() { llm.SetCodexFastModels(oldModels); llm.SetCodexFastRoles(nil) })
			models, err := llm.ListCodexModels(context.Background(), llm.CodexCatalogConfig{BackendURL: srv.URL, Tokens: workerFastTokens{}})
			if err != nil {
				t.Fatal(err)
			}
			llm.RegisterCodexModels(llm.NewCapabilityRegistry(), "codex", srv.URL, models)
			tc.start()
			worker, err := llm.NewCodex(llm.CodexConfig{BackendURL: srv.URL, Model: "run-fast", Tokens: workerFastTokens{}})
			if err != nil {
				t.Fatal(err)
			}
			var got []llm.Provider
			at := newModelTestTool(t, &got)
			at.WorkerProvider = worker
			if _, err := at.execute(context.Background(), json.RawMessage(`{"prompt":"do it"}`)); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(tiers) < 2 {
				t.Fatalf("the worker made %d requests, want a second one after the tool call", len(tiers))
			}
			if tiers[0] != "priority" {
				t.Fatalf("first request: service_tier=%v, want priority", tiers[0])
			}
			for i, tier := range tiers[1:] {
				if tier != nil {
					t.Fatalf("request %d after switching off still sent service_tier=%v", i+2, tier)
				}
			}
		})
	}
}
