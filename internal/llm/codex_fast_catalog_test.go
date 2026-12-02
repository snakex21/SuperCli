package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The catalog shapes of openai/codex main (protocol/src/openai_models.rs):
// service_tiers with the per-model description (the multiplier differs per
// model), the deprecated additional_speed_tiers ["fast"], an explicit empty
// list (no fast mode) and an entry with no tier fields at all - the shape the
// live backend returned to SuperCli for gpt-6.2-sol. Mock backend only.
const codexTierShapesCatalog = `{"models":[
	{"slug":"tiers-1-5x","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
	 "default_service_tier":null,
	 "service_tiers":[{"id":"priority","name":"Fast","description":"1.5x speed, increased usage"}],
	 "additional_speed_tiers":["fast"]},
	{"slug":"legacy-speed-only","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
	 "additional_speed_tiers":["fast"]},
	{"slug":"explicit-none","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
	 "service_tiers":[],"additional_speed_tiers":[]},
	{"slug":"silent-catalog","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}]},
	{"slug":"null-tiers","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}],
	 "service_tiers":null}]}`

func codexTierShapesServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/models") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, codexTierShapesCatalog)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCodexFastCatalogTierShapes(t *testing.T) {
	srv := codexTierShapesServer(t)
	tokens := &fakeTokens{access: "test-token", accountID: "test-account"}
	models, err := ListCodexModels(context.Background(), CodexCatalogConfig{BackendURL: srv.URL, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	check := func(models []CodexModel) {
		t.Helper()
		RegisterCodexModels(NewCapabilityRegistry(), "codex", srv.URL, models)
		state := func(slug string) FastModeState {
			p, err := NewCodex(CodexConfig{BackendURL: srv.URL, Model: slug, Tokens: tokens})
			if err != nil {
				t.Fatal(err)
			}
			return ProviderFastModeState(p)
		}
		if s := state("tiers-1-5x"); !s.Supported || s.Unconfirmed || s.Multiplier != 1.5 || s.Description != "1.5x speed, increased usage" {
			t.Fatalf("service_tiers model: %+v", s)
		}
		if s := state("legacy-speed-only"); !s.Supported || s.Unconfirmed || s.Multiplier != 0 {
			t.Fatalf("additional_speed_tiers model: %+v", s)
		}
		if s := state("explicit-none"); s.Supported {
			t.Fatalf("explicit empty tiers must not offer fast mode: %+v", s)
		}
		for _, slug := range []string{"silent-catalog", "null-tiers"} {
			if s := state(slug); !s.Supported || !s.Unconfirmed {
				t.Fatalf("%s: a catalog without tier fields offers fast mode unconfirmed: %+v", slug, s)
			}
		}
	}
	check(models)

	// The cache keeps absent (null) apart from an explicit empty list.
	dir := t.TempDir()
	if err := SaveCodexModelCache(dir, srv.URL, "id", models); err != nil {
		t.Fatal(err)
	}
	cached, _, ok := ReadCodexModelCache(dir, srv.URL, "id")
	if !ok {
		t.Fatal("cache not readable")
	}
	check(cached)
	raw, err := os.ReadFile(codexCatalogCachePath(dir, srv.URL, "id"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"slug":"explicit-none"`) || !strings.Contains(string(raw), `"service_tiers":[],"additional_speed_tiers":[]`) {
		t.Fatalf("cache lost the explicit empty tier list: %s", raw)
	}
}

func TestCodexSpeedMultiplier(t *testing.T) {
	for in, want := range map[string]float64{
		"2x speed, increased usage":   2,
		"1.5x speed, increased usage": 1.5,
		"1.5x speed":                  1.5,
		"Szybkość 1,5×":               1.5,
		"faster":                      0,
		"":                            0,
	} {
		if got := codexSpeedMultiplier(in); got != want {
			t.Errorf("codexSpeedMultiplier(%q) = %v, want %v", in, got, want)
		}
	}
}

// client_version has the MAJOR.MINOR.PATCH form codex-rs sends
// (client_version_to_whole), or is left out when the build has none.
func TestCodexClientVersionForm(t *testing.T) {
	for in, want := range map[string]string{
		"1.0.49":            "1.0.49",
		"v1.0.49":           "1.0.49",
		"1.0.49-rc1":        "1.0.49",
		"v2.10.3+build.7":   "2.10.3",
		"01.002.0003":       "1.2.3",
		"dev":               "",
		"1.0":               "",
		"":                  "",
		"1.0.49 extra":      "",
		"99999999999.0.0.1": "",
	} {
		if got := codexClientVersion(in); got != want {
			t.Errorf("codexClientVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
