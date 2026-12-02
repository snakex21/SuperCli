package webgui

import (
	"os"
	"path/filepath"
	"testing"

	"supercli/internal/llm"
)

// The real GUI: a role's Codex fast mode is a "Tryb szybki" section inside
// that role's thinking picker (side panel) and select (Tryby), like the main
// model's reasoning menu - never a row of its own. The worker model is a
// Codex model whose catalog carries no tier fields (as the live backend sends
// to SuperCli). SUPERCLI_FAST_SHOT=<file.png> saves a screenshot with the
// worker's picker open.
func TestFastModeInsideThinkingPickers(t *testing.T) {
	llm.RegisterCodexModels(llm.NewCapabilityRegistry(), "codex", "https://chatgpt.com/backend-api/codex",
		[]llm.CodexModel{{Slug: "gpt-6.2-sol", Visibility: "list", SupportedReasoningLevels: []llm.CodexReasoningLevel{{Effort: "medium"}}}})
	app := audit130StartApp(t, 1400, 1100)
	app.setLanguage("pl")
	var errText string
	app.eval(`(async()=>{
for (const [key,value] of [['task_model','codex/gpt-6.2-sol'],['task_reasoning_effort','xhigh'],['advisor_model','codex/gpt-6.2-sol'],['review_model','codex/gpt-6.2-sol'],['darwin','on'],['task_fast_mode','on']]) {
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
	type picker struct {
		Label, Button, Title string
		Levels, Fast         []string
		Active               string
	}
	var got []picker
	app.eval(`[...document.querySelectorAll('#stats-block .stat-row')].filter(r=>r.querySelector('.fast-opt')).map(r=>({
Label:r.firstChild.textContent.trim(), Button:r.querySelector('.orch-btn').textContent,
Title:(r.querySelector('.fast-title')||{}).textContent||'',
Levels:[...r.querySelectorAll('.effort-opt .pname')].map(n=>n.textContent),
Fast:[...r.querySelectorAll('.fast-opt .pname')].map(n=>n.textContent),
Active:(r.querySelector('.fast-opt.active')||{dataset:{}}).dataset.fast||''}))`, &got)
	want := map[string]string{"rozumowanie agentów pomocniczych": "on", "Rozumowanie doradcy": "default", "Rozumowanie przy weryfikacji": "default", "Rozumowanie Darwina": "default"}
	if len(got) != len(want) {
		t.Fatalf("thinking pickers with a fast section: %+v", got)
	}
	for _, p := range got {
		if want[p.Label] != p.Active || p.Title != "Tryb szybki" || len(p.Levels) != 8 ||
			len(p.Fast) != 3 || p.Fast[0] != "jak główny" || p.Fast[1] != "włączone" || p.Fast[2] != "wyłączone" {
			t.Errorf("picker %+v", p)
		}
	}
	if got[0].Button != "bardzo wysokie ⚡" {
		t.Errorf("worker button = %q, want the level with ⚡ while fast mode is on", got[0].Button)
	}
	var separate int
	app.eval(`document.querySelectorAll('#stats-block .fast-row').length`, &separate)
	if separate != 0 {
		t.Errorf("%d separate fast-mode rows left in the side panel", separate)
	}
	// Tryby: no separate row, a "Tryb szybki" group in the thinking select.
	var modes struct {
		Rows  int
		Group []string
	}
	app.eval(`(async()=>{openPanel('modes');for(let i=0;i<100&&!document.querySelector('#panel-content .knob-row[data-knob="task_reasoning_effort"]');i++)await new Promise(r=>setTimeout(r,25));
const sel=document.querySelector('#panel-content .knob-row[data-knob="task_reasoning_effort"] select');
return {Rows:['task','advisor','review','darwin'].filter(r=>document.querySelector('#panel-content .knob-row[data-knob="'+r+'_fast_mode"]')).length,
Group:[...sel.querySelectorAll('optgroup option')].map(o=>o.textContent)};})()`, &modes)
	if modes.Rows != 0 || len(modes.Group) != 3 || modes.Group[1] != "● włączone" {
		t.Errorf("Tryby: %+v", modes)
	}
	app.eval(`closePanel&&closePanel(),true`, nil)
	if path := os.Getenv("SUPERCLI_FAST_SHOT"); path != "" {
		app.eval(`(()=>{const r=[...document.querySelectorAll('#stats-block .stat-row')].find(r=>r.querySelector('.fast-opt'));r.scrollIntoView({block:'start'});r.querySelector('.orch-btn').click();return true;})()`, nil)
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
