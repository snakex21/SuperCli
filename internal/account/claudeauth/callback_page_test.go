package claudeauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestClaudeCallbackPageIsSharedLocalizedAndSelfClosing(t *testing.T) {
	page := func(lang string, success bool) (string, http.Header) {
		rec := httptest.NewRecorder()
		writeCallbackPage(rec, Options{Language: lang, ReturnURL: "http://127.0.0.1:8765/?code=secret"}, success, http.StatusOK)
		return rec.Body.String(), rec.Header()
	}
	pl, header := page("pl", true)
	// Success: the shared design, in the UI language, closing itself; no
	// link back, no model-picker wording.
	if !strings.Contains(pl, "Zalogowano") || !strings.Contains(pl, "Konto Claude jest połączone z SuperCli.") || !strings.Contains(pl, "zamknie się sama") ||
		strings.Contains(pl, "href=") || strings.Contains(pl, "model") || strings.Contains(pl, "secret") || !strings.Contains(pl, "window.close()") {
		t.Fatalf("Polish success page:\n%s", pl)
	}
	if csp := header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'nonce-") || !strings.Contains(pl, `<script nonce="`) {
		t.Fatalf("close script not allowed by a nonce: %q", csp)
	}
	if en, _ := page("en", true); !strings.Contains(en, "Signed in") || !strings.Contains(en, "Your Claude account is connected to SuperCli.") {
		t.Fatal("English success page not localized")
	}
	failed, _ := page("pl", false)
	if !strings.Contains(failed, "Logowanie nie powiodło się") || strings.Contains(failed, "window.close") || strings.Contains(failed, "secret") {
		t.Fatalf("failure page:\n%s", failed)
	}
}
func TestClaudeCallbackDoesNotClaimSuccessWhenTokenExchangeFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "token-secret", http.StatusUnauthorized) }))
	defer server.Close()
	m := NewManager(t.TempDir(), Options{TokenURL: server.URL, Language: "pl"})
	var html string
	err := m.Login(context.Background(), func(raw string) error {
		u, _ := url.Parse(raw)
		q := u.Query()
		resp, err := http.Get(q.Get("redirect_uri") + "?code=code&state=" + url.QueryEscape(q.Get("state")))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		html = string(b)
		if resp.StatusCode == http.StatusOK {
			t.Error("failed exchange returned success")
		}
		return nil
	})
	if err == nil || m.LoggedIn() || !strings.Contains(html, "Nie udało się połączyć konta Claude") || strings.Contains(html, "token-secret") {
		t.Fatalf("incorrect failure page: %v", err)
	}
}
