package authpage

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"supercli/internal/system/uilang"
)

func TestPageIsLocalizedInEveryLanguage(t *testing.T) {
	for _, lang := range uilang.Languages() {
		for _, success := range []bool{true, false} {
			page := Render(Page{Language: lang.Code, Provider: "ChatGPT", Success: success}, "n")
			if strings.Contains(page, "auth.page.") || !strings.Contains(page, "ChatGPT") || !strings.Contains(page, `lang="`+lang.Code+`"`) {
				t.Fatalf("%s success=%v: untranslated or missing provider", lang.Code, success)
			}
			if success != strings.Contains(page, "window.close()") {
				t.Fatalf("%s success=%v: close script", lang.Code, success)
			}
		}
	}
	pl := Render(Page{Language: "pl", Provider: "Claude", Success: true}, "")
	for _, want := range []string{"Zalogowano", "Konto Claude jest połączone z SuperCli.", "Ta karta zamknie się sama", `class="app-icon"`} {
		if !strings.Contains(pl, want) {
			t.Fatalf("Polish page lacks %q", want)
		}
	}
	if strings.Contains(pl, "model") {
		t.Fatal("sign-in page still mentions choosing a model")
	}
}

func TestPageEscapesDetailAndAccentAndSetsNonceCSP(t *testing.T) {
	page := Render(Page{Language: "en", Provider: "ChatGPT", Accent: `red;}</style><script>`, Detail: `<img src=x onerror=alert(1)>`}, "")
	if strings.Contains(page, "<img") || strings.Contains(page, "</style><script>") || !strings.Contains(page, "&lt;img") {
		t.Fatal("unsafe detail or accent rendered")
	}
	rec := httptest.NewRecorder()
	Write(rec, Page{Language: "en", Provider: "Claude", Success: true}, http.StatusOK)
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'nonce-") || !strings.Contains(rec.Body.String(), `<script nonce="`) {
		t.Fatalf("csp %q", csp)
	}
}
