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
	"time"

	"supercli/internal/llm"
	"supercli/internal/tools"
)

// End to end: the coordinator's model calls the task tool, the worker runs
// on a Codex model and its requests carry service_tier "priority" exactly
// when task_fast_mode says so, while the main chat's per-model setting for
// the same model stays off. Mock Codex backend only.
func TestCoordinatorSpawnedWorkerFollowsTaskFastMode(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"e2e-fast","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
				"service_tiers":[{"id":"priority","name":"Fast","description":"1.5x speed, increased usage"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(body))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			for _, e := range []string{
				`{"type":"response.output_text.delta","delta":"child-ok"}`,
				`{"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", e)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	models, err := llm.ListCodexModels(context.Background(), llm.CodexCatalogConfig{BackendURL: srv.URL, Tokens: workerFastTokens{}})
	if err != nil {
		t.Fatal(err)
	}
	llm.RegisterCodexModels(llm.NewCapabilityRegistry(), "codex", srv.URL, models)
	oldModels := llm.CodexFastModels()
	llm.SetCodexFastModels(nil) // main chat: fast mode off for e2e-fast
	t.Cleanup(func() { llm.SetCodexFastModels(oldModels); llm.SetCodexFastRoles(nil) })

	on, off := true, false
	for _, tc := range []struct {
		name string
		mode *bool
		want bool
	}{{"task_fast_mode on", &on, true}, {"task_fast_mode off", &off, false}, {"task_fast_mode as main", nil, false}} {
		t.Run(tc.name, func(t *testing.T) {
			llm.SetCodexFastRoles(map[string]*bool{llm.FastRoleTask: tc.mode})
			mu.Lock()
			bodies = nil
			mu.Unlock()
			worker, err := llm.NewCodex(llm.CodexConfig{BackendURL: srv.URL, Model: "e2e-fast", Tokens: workerFastTokens{}})
			if err != nil {
				t.Fatal(err)
			}
			parentProv := &scriptedToolCallProvider{name: "parent", toolName: "task",
				toolArgs: `{"agent":"explore","prompt":"find X"}`, final: "found it", toolID: "call_task_1"}
			base := tools.NewRegistry()
			subReg := NewSubAgentRegistry()
			MustRegisterAll(subReg, []SubAgent{{Name: "explore", Description: "exploration sub-agent",
				System: "You are a sub-agent specialized in exploration.", MaxSteps: 4}})
			parentLoop := &Loop{system: "parent voice"}
			at, err := NewAgentTool(subReg, parentLoop, base, parentProv, nil,
				func(cfg LoopConfig) (*Loop, error) { return NewLoop(cfg) })
			if err != nil {
				t.Fatal(err)
			}
			at.WorkerProvider = worker
			if err := base.Register(at.Spec()); err != nil {
				t.Fatal(err)
			}
			loop, err := NewLoop(LoopConfig{Provider: parentProv, Registry: base, System: "parent voice", MaxSteps: 5})
			if err != nil {
				t.Fatal(err)
			}
			events, err := loop.Run(context.Background(), "delegate to explore")
			if err != nil {
				t.Fatal(err)
			}
			drainEvents(t, events)
			// A background worker may still be finishing: wait for its request.
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				mu.Lock()
				n := len(bodies)
				mu.Unlock()
				if n > 0 {
					break
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) == 0 {
				t.Fatal("the coordinator's worker sent no request to the mock Codex backend")
			}
			for i, raw := range bodies {
				var body map[string]any
				if err := json.Unmarshal([]byte(raw), &body); err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
				if got := body["service_tier"] == "priority"; got != tc.want {
					t.Fatalf("worker request %d: service_tier=%v, want fast %v", i, body["service_tier"], tc.want)
				}
			}
		})
	}
}
