// Package authpage renders the page a browser shows on SuperCli's loopback
// OAuth callback after a Claude or ChatGPT sign-in: one design for every
// provider, in the app's UI language. It is fully self-contained (inline CSS,
// inline SVG app icon, no external fetch) because the callback server is
// short-lived and must work offline.
package authpage

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"html"
	"net/http"
	"strings"

	"supercli/internal/system/uilang"
)

// Page describes one callback page.
type Page struct {
	Language string // SuperCli UI language (uilang code)
	Provider string // "Claude", "ChatGPT"
	Accent   string // CSS colour of the provider (footer, error-free accents)
	Success  bool
	// Detail is an optional reason shown under a failed sign-in (escaped;
	// never a token or a provider response body).
	Detail string
}

// AutoCloseMS is how long a successful page stays before closing its tab.
const AutoCloseMS = 1500

// The SuperCli app icon (cmd/supercli-web/icon_generate.go): a dark rounded
// square with an orange prompt chevron and a white cursor bar.
const appIcon = `<svg class="app-icon" viewBox="0 0 100 100" width="40" height="40" aria-hidden="true"><rect width="100" height="100" rx="20" fill="#141418"/><path d="M28 30 48 50 28 70" fill="none" stroke="#ff7d2a" stroke-width="8.5" stroke-linecap="square" stroke-linejoin="miter"/><rect x="52" y="66" width="24" height="8.5" fill="#f5f5f7"/></svg>`

const successIcon = `<svg width="56" height="56" viewBox="0 0 24 24" fill="none" stroke="#34d399" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10" opacity="0.25"/><path d="M8 12.5l2.5 2.5L16 9"/></svg>`

const errorIcon = `<svg width="56" height="56" viewBox="0 0 24 24" fill="none" stroke="#f87171" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10" opacity="0.25"/><path d="M15 9l-6 6M9 9l6 6"/></svg>`

// Render returns the page. nonce (may be empty) marks the close script for a
// Content-Security-Policy that allows only that script.
func Render(p Page, nonce string) string {
	lang := uilang.Normalize(p.Language)
	esc := html.EscapeString
	provider := esc(p.Provider)
	accent := p.Accent
	if accent == "" || strings.ContainsAny(accent, `"<>;{}`) {
		accent = "#34d399"
	}
	icon, title, body, hint := successIcon, uilang.Text(lang, "auth.page.success.title"),
		uilang.Format(lang, "auth.page.success.body", p.Provider), uilang.Text(lang, "auth.page.success.hint")
	if !p.Success {
		icon, title, body, hint = errorIcon, uilang.Text(lang, "auth.page.error.title"),
			uilang.Format(lang, "auth.page.error.body", p.Provider), uilang.Text(lang, "auth.page.error.hint")
	}
	detail := ""
	if !p.Success && strings.TrimSpace(p.Detail) != "" {
		d := strings.TrimSpace(p.Detail)
		if len(d) > 200 {
			d = d[:200] + "…"
		}
		detail = `<p class="detail">` + esc(d) + `</p>`
	}
	script := ""
	if p.Success {
		attr := ""
		if nonce != "" {
			attr = ` nonce="` + esc(nonce) + `"`
		}
		// Browsers may refuse window.close() for a tab the user opened; the
		// hint above says the tab can be closed by hand.
		script = fmt.Sprintf(`<script%s>setTimeout(function(){try{window.close();}catch(e){}},%d);</script>`, attr, AutoCloseMS)
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="%s">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>SuperCli · %s</title>
<style>
  :root { color-scheme: dark; }
  * { box-sizing: border-box; }
  body {
    margin: 0; min-height: 100vh; padding: 16px;
    display: flex; align-items: center; justify-content: center;
    background: radial-gradient(1200px 600px at 50%% -10%%, #1b2130 0%%, #0d1017 60%%);
    font-family: ui-sans-serif, -apple-system, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
    color: #e6e8ee;
  }
  .card {
    width: min(100%%, 420px);
    background: #141925;
    border: 1px solid #232a39;
    border-radius: 16px;
    padding: 40px 36px;
    text-align: center;
    box-shadow: 0 20px 60px rgba(0,0,0,.45);
  }
  .icon { margin-bottom: 18px; line-height: 0; }
  h1 { margin: 0 0 8px; font-size: 22px; font-weight: 650; letter-spacing: -0.01em; }
  p { margin: 0 0 6px; color: #aab2c5; font-size: 15px; line-height: 1.5; overflow-wrap: anywhere; }
  .detail { color: #f19999; font-size: 13px; }
  .hint { margin-top: 18px; color: #6b7488; font-size: 13px; }
  .brand {
    margin-top: 26px; padding-top: 18px; border-top: 1px solid #232a39;
    display: flex; align-items: center; justify-content: center; gap: 10px;
    color: %s; font-size: 12px; font-weight: 600; letter-spacing: 0.08em; text-transform: uppercase;
  }
  .app-icon { width: 22px; height: 22px; border-radius: 5px; }
</style>
</head>
<body>
  <main class="card %s">
    <div class="icon">%s</div>
    <h1>%s</h1>
    <p>%s</p>
    %s
    <p class="hint">%s</p>
    <div class="brand">%s<span>SuperCli · %s</span></div>
  </main>
  %s
</body>
</html>`, esc(lang), provider, accent, map[bool]string{true: "success", false: "error"}[p.Success],
		icon, esc(title), esc(body), detail, esc(hint), appIcon, provider, script)
}

// Write serves the page with a per-response CSP nonce that allows only the
// page's own close script.
func Write(w http.ResponseWriter, p Page, status int) {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	nonce := base64.RawStdEncoding.EncodeToString(raw[:])
	page := Render(p, nonce)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; script-src 'nonce-"+nonce+"'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(page))
	_ = http.NewResponseController(w).Flush()
}
