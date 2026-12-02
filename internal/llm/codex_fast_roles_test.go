package llm

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func withFastRoles(t *testing.T, roles map[string]*bool) {
	t.Helper()
	SetCodexFastRoles(roles)
	t.Cleanup(func() { SetCodexFastRoles(nil) })
}

// Every model role has its own fast-mode setting, applied by the request
// builder from the call's role (purpose label or WithCodexFastRole): unset
// follows the main chat's per-model setting, on/off force it for that role
// only. Mock Codex backend only.
func TestCodexFastModePerRoleOnTheWire(t *testing.T) {
	backend := &mockCodexBackend{}
	srv := backend.server(t)
	tokens := &fakeTokens{access: "test-token", accountID: "test-account"}
	models, err := ListCodexModels(context.Background(), CodexCatalogConfig{BackendURL: srv.URL, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	RegisterCodexModels(NewCapabilityRegistry(), "codex", srv.URL, models)
	p, err := NewCodex(CodexConfig{BackendURL: srv.URL, Model: "fast-capable", Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	roleCtx := map[string]context.Context{
		"":              context.Background(),
		FastRoleTask:    WithPurpose(context.Background(), PurposeTask),
		FastRoleAdvisor: WithPurpose(context.Background(), PurposeAdvisor),
		FastRoleReview:  WithPurpose(context.Background(), PurposeVerdict),
		FastRoleDarwin:  WithCodexFastRole(context.Background(), FastRoleDarwin),
		FastRoleConsult: WithPurpose(context.Background(), PurposeConsult),
		FastRoleCompact: WithPurpose(context.Background(), PurposeCompact),
	}
	send := func(ctx context.Context) bool {
		t.Helper()
		ch, err := p.Complete(ctx, []Message{{Role: RoleUser, Content: "hi"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for d := range ch {
			if d.Err != nil {
				t.Fatalf("stream: %v", d.Err)
			}
		}
		body, header, _ := backend.last(t)
		fast := body["service_tier"] == "priority"
		if fast != (header.Get("x-codex-routing-hint") == "model=fast-capable;tier=priority") {
			t.Fatalf("service_tier and routing hint disagree: %v / %q", body["service_tier"], header.Get("x-codex-routing-hint"))
		}
		return fast
	}
	on, off := true, false
	for _, mainOn := range []bool{false, true} {
		if mainOn {
			withFastModels(t, "fast-capable")
		} else {
			withFastModels(t)
		}
		for _, role := range append([]string{""}, FastRoles...) {
			ctx := roleCtx[role]
			if got := CodexFastRole(ctx); got != role {
				t.Fatalf("role of %q ctx = %q", role, got)
			}
			withFastRoles(t, nil)
			if got := send(ctx); got != mainOn {
				t.Errorf("main=%v role=%q unset: fast=%v, want the main chat's", mainOn, role, got)
			}
			if role == "" {
				continue
			}
			withFastRoles(t, map[string]*bool{role: &on})
			if !send(ctx) {
				t.Errorf("main=%v role=%q forced on: no service_tier", mainOn, role)
			}
			if got := send(context.Background()); got != mainOn {
				t.Errorf("role %q setting leaked into the main chat: %v", role, got)
			}
			withFastRoles(t, map[string]*bool{role: &off})
			if send(ctx) {
				t.Errorf("main=%v role=%q forced off: service_tier sent", mainOn, role)
			}
		}
	}
	// A purpose set deeper wins: compaction inside a worker is "compact".
	withFastRoles(t, map[string]*bool{FastRoleTask: &on, FastRoleCompact: &off})
	withFastModels(t)
	if send(WithPurpose(WithPurpose(context.Background(), PurposeTask), PurposeCompact)) {
		t.Error("compaction inside a worker must follow compact_fast_mode")
	}
	if !send(WithCodexFastRole(WithPurpose(context.Background(), PurposeTask), FastRoleDarwin)) {
		t.Error("a worker purpose must keep task_fast_mode")
	}
}

// A fast request leaves a log line with the sent tier and role and one with
// the tier the backend reports serving it on (no tokens, no bodies).
func TestCodexFastModeLogLines(t *testing.T) {
	var buf strings.Builder
	var mu sync.Mutex
	old := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	t.Cleanup(func() { log.SetOutput(old) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/models"):
			_, _ = io.WriteString(w, `{"models":[{"slug":"log-fast","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}]}]}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			w.Header().Set("X-Served-Tier", "priority")
			codexSSE(w, `{"type":"response.output_text.delta","delta":"ok"}`,
				`{"type":"response.completed","response":{"service_tier":"priority","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tokens := &fakeTokens{access: "secret-test-token", accountID: "test-account"}
	models, err := ListCodexModels(context.Background(), CodexCatalogConfig{BackendURL: srv.URL, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	RegisterCodexModels(NewCapabilityRegistry(), "codex", srv.URL, models)
	on := true
	withFastRoles(t, map[string]*bool{FastRoleTask: &on})
	p, err := NewCodex(CodexConfig{BackendURL: srv.URL, Model: "log-fast", Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Complete(WithPurpose(context.Background(), PurposeTask), []Message{{Role: RoleUser, Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	mu.Lock()
	got := buf.String()
	mu.Unlock()
	for _, want := range []string{
		"codex fast mode: sent service_tier=priority model=log-fast role=task; http 200; tier headers: [X-Served-Tier=priority]",
		"codex fast mode: response service_tier=priority model=log-fast role=task",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "secret-test-token") {
		t.Fatal("token in the log")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
