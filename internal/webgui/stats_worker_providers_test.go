package webgui

import (
	"context"
	"slices"
	"testing"
	"time"

	"supercli/internal/storage/session"
	"supercli/internal/system/config"
)

// User report: a Claude conversation whose workers run codex/gpt-6.2-sol
// showed only the Claude plan bar. Stats name every provider type the
// conversation uses (its calls and its workers' models), so the ChatGPT plan
// bars and the reset row show too.
func TestStatsNameWorkerProviderTypes(t *testing.T) {
	srv := newTestServer(t, false)
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create(srv.eng.Home(), "claude-opus", "claude with codex workers")
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range []session.UsageRecord{
		{SessionID: sess.ID, Provider: "claude", ProviderType: "claude", Model: "claude-opus", Input: 10, Output: 5, Source: "main", CreatedAt: time.Now()},
		{SessionID: sess.ID, Provider: "codex", ProviderType: "codex", Model: "gpt-6.2-sol", Input: 10, Output: 5, Source: "task", CreatedAt: time.Now()},
	} {
		if err := store.AppendUsage(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := srv.eng.stats(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(stats.ProviderTypesUsed, "codex") || !slices.Contains(stats.ProviderTypesUsed, "claude") {
		t.Fatalf("provider types used = %v, want claude and codex", stats.ProviderTypesUsed)
	}
	// Before any worker call: the configured worker model names its provider.
	tc := config.TomlConfig{TaskModel: "codex/gpt-6.2-sol", Providers: []config.ProviderConf{{Name: "codex", Type: config.ProviderCodex}}}
	if got := srv.eng.workerProviderTypes("", tc); !slices.Contains(got, "codex") {
		t.Fatalf("task_model provider = %v", got)
	}
}
