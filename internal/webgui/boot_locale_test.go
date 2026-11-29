package webgui

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The first paint is in the user's language: static text, attributes and
// <html lang> come from the catalog, and the catalog is inline for the app.
func TestLocalizeIndexFirstPaint(t *testing.T) {
	raw, err := assetsFS.ReadFile("assets/index.html")
	if err != nil {
		t.Fatal(err)
	}
	pl, _ := bootCatalog("pl")
	page := localizeIndex(string(raw), "pl", bootFacts{home: `C:\work\demo`})
	for _, want := range []string{
		`<html lang="pl"`,
		`data-i18n="welcome.title">` + pl["welcome.title"] + `<`,
		`id="send-btn" data-i18n-boot="composer.send">` + pl["composer.send"] + `<`,
		`id="model-name" data-i18n-boot="model.none">` + pl["model.none"] + `<`,
		`placeholder="` + pl["composer.ph"] + `"`,
		`id="workspace" title="C:\work\demo">demo<`,
		`<script type="application/json" id="boot-locale" data-lang="pl">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("localized index lacks %q", want)
		}
	}
	if strings.Contains(page, ">What are we building?<") || strings.Contains(page, `placeholder="Message SuperCli…"`) {
		t.Error("English static text left on the first paint")
	}
	if strings.Contains(page, `id="open-project-folder" type="button" disabled`) {
		t.Error("the project folder button stays disabled although the workspace is known")
	}
	en := localizeIndex(string(raw), "en", bootFacts{})
	if strings.Contains(en, `id="boot-locale"`) || !strings.Contains(en, ">What are we building?<") {
		t.Error("English needs no inline catalog and keeps its text")
	}
}

func TestBootLanguageResolution(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Accept-Language", "xx-YY, de-DE;q=0.8, en;q=0.5")
	if got := bootLanguage(r, map[string]any{}); got != "de" {
		t.Fatalf("Accept-Language: got %q", got)
	}
	if got := bootLanguage(r, map[string]any{"ui.lang": "pl"}); got != "pl" {
		t.Fatalf("saved language: got %q", got)
	}
	if got := bootLanguage(httptest.NewRequest("GET", "/", nil), nil); got != "en" {
		t.Fatalf("fallback: got %q", got)
	}
}
