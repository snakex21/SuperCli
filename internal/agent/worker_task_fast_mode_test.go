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

// task_fast_mode (Settings -> Orchestrator): nil follows the main chat's
// per-model fast mode, true/false force it on/off for the worker's requests
// only (the worker run carries PurposeTask) - the main chat's per-model
// setting is untouched. Mock backend only.
func TestWorkerTaskFastModeOverride(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"slug":"worker-tfm","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
				"service_tiers":[{"id":"priority","name":"Fast","description":"1.5x speed, increased usage"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(body))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			for _, e := range []string{
				`{"type":"response.output_text.delta","delta":"worker done"}`,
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
	old := llm.CodexFastModels()
	t.Cleanup(func() { llm.SetCodexFastModels(old) })

	on, off := true, false
	for _, tc := range []struct {
		name     string
		perModel bool
		override *bool
		want     bool
	}{
		{"inherit off", false, nil, false},
		{"inherit on", true, nil, true},
		{"forced on", false, &on, true},
		{"forced off", true, &off, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.perModel {
				llm.SetCodexFastModels([]string{"worker-tfm"})
			} else {
				llm.SetCodexFastModels(nil)
			}
			mu.Lock()
			bodies = nil
			mu.Unlock()
			worker, err := llm.NewCodex(llm.CodexConfig{BackendURL: srv.URL, Model: "worker-tfm", Tokens: workerFastTokens{}})
			if err != nil {
				t.Fatal(err)
			}
			var got []llm.Provider
			at := newModelTestTool(t, &got)
			at.WorkerProvider = worker
			llm.SetCodexFastRoles(map[string]*bool{llm.FastRoleTask: tc.override})
			t.Cleanup(func() { llm.SetCodexFastRoles(nil) })
			res, err := at.execute(context.Background(), json.RawMessage(`{"prompt":"do it"}`))
			if err != nil || res.Err != nil {
				t.Fatalf("execute: err=%v resErr=%v", err, res.Err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) == 0 {
				t.Fatal("the worker sent no request to the mock backend")
			}
			for i, raw := range bodies {
				var body map[string]any
				if err := json.Unmarshal([]byte(raw), &body); err != nil {
					t.Fatalf("request %d is not JSON: %v", i, err)
				}
				if has := body["service_tier"] == "priority"; has != tc.want {
					t.Fatalf("request %d: service_tier = %v, want fast %v", i, body["service_tier"], tc.want)
				}
			}
			// The main chat's per-model setting is unchanged by the override.
			if main := llm.CodexFastActive("worker-tfm"); main != tc.perModel {
				t.Fatalf("main chat fast mode changed: %v", main)
			}
		})
	}
}
