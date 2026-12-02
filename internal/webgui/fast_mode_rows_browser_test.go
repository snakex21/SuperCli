package webgui

import (
	"os"
	"path/filepath"
	"testing"

	"supercli/internal/llm"
)

// The real GUI side panel (Settings: Orkiestrator / Tryby) shows a fast-mode
// picker ("jak główny" / włączone / wyłączone) under each role's thinking row, with the worker model on a Codex
// model whose catalog carries no tier fields (as the live backend sends to
// SuperCli). SUPERCLI_FAST_SHOT=<file.png> saves a screenshot.
func TestFastModeRowsInSidePanel(t *testing.T) {
	llm.RegisterCodexModels(llm.NewCapabilityRegistry(), "codex", "https://chatgpt.com/backend-api/codex",
		[]llm.CodexModel{{Slug: "gpt-6.2-sol", Visibility: "list", SupportedReasoningLevels: []llm.CodexReasoningLevel{{Effort: "medium"}}}})
	app := audit130StartApp(t, 1400, 1100)
	app.setLanguage("pl")
	var errText string
	app.eval(`(async()=>{
for (const [key,value] of [['task_model','codex/gpt-6.2-sol'],['advisor_model','codex/gpt-6.2-sol'],['review_model','codex/gpt-6.2-sol'],['darwin','on']]) {
  const r=await fetch('/api/config',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({key,value})});
  if(!r.ok) return key+': '+await r.text();
}
if(ui.sidebarHidden) toggleSidebar();
document.querySelector('#side-tabs [data-tab="stats"]').click();
await renderStats();
return '';})()`, &errText)
	if errText != "" {
		t.Fatal(errText)
	}
	app.settle()
	var rows []string
	app.eval(`[...document.querySelectorAll('#stats-block .stat-row')].map(r=>r.firstChild.textContent.trim()+' | '+((r.querySelector('.orch-btn')||{}).textContent||'')+' ['+[...r.querySelectorAll('.prow')].map(p=>p.textContent).join('/')+']')`, &rows)
	want := map[string]string{
		"rozumowanie agentów pomocniczych": "tryb szybki agentów pomocniczych | jak główny [jak główny/włączone/wyłączone]",
		"Rozumowanie doradcy":              "Tryb szybki: doradca | jak główny [jak główny/włączone/wyłączone]",
		"Rozumowanie przy weryfikacji":     "Tryb szybki: sprawdzanie po pracy | jak główny [jak główny/włączone/wyłączone]",
		"Rozumowanie Darwina":              "Tryb szybki: Darwin | jak główny [jak główny/włączone/wyłączone]",
	}
	for i, r := range rows {
		for effort, fast := range want {
			if len(r) >= len(effort) && r[:len(effort)] == effort {
				if i+1 >= len(rows) || rows[i+1] != fast {
					t.Errorf("under %q want %q, rows: %q", effort, fast, rows)
				}
				delete(want, effort)
			}
		}
	}
	if len(want) > 0 {
		t.Errorf("missing thinking rows %v in %q", want, rows)
	}
	if path := os.Getenv("SUPERCLI_FAST_SHOT"); path != "" {
		app.eval(`document.querySelector('#stats-block .fast-row').scrollIntoView({block:'center'}),true`, nil)
		app.settle()
		png, err := app.page.Screenshot(app.ctx)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, png, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("screenshot: %s", path)
	}
}
