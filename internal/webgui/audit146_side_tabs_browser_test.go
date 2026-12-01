package webgui

import (
	"strings"
	"testing"
)

// audit-146 D5: at 1280 px the side panel is 310 px wide and the five tab
// labels wrapped to a second row in 16 of 27 languages ("ZIEL" alone under
// STATISTIKEN SITZUNGEN PROJEKTE AUFGABEN). Every language keeps one row,
// every label stays whole, and switching back to a short language restores
// the upper-case style.
func TestAudit146SideTabsOneRowInEveryLanguage(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	var langs []string
	app.eval(`UI_LANGUAGES.map(l=>l.code)`, &langs)
	if len(langs) != 27 {
		t.Fatalf("languages = %d, want 27", len(langs))
	}
	app.eval(`(()=>{const s=document.querySelector('#shell');if(s.classList.contains('sidebar-hidden'))document.querySelector('#toggle-sidebar').click();return true;})()`, nil)
	var failures []string
	for _, l := range append(langs, "en") {
		app.setLanguage(l)
		var r struct {
			Rows    int    `json:"rows"`
			Clipped string `json:"clipped"`
			Compact bool   `json:"compact"`
		}
		app.eval(`(()=>{const tabs=document.querySelector('#side-tabs');const bs=[...tabs.querySelectorAll('button[data-tab]')];
 const box=tabs.getBoundingClientRect();
 return {rows:new Set(bs.map(b=>b.offsetTop)).size,compact:tabs.classList.contains('compact'),
  clipped:bs.filter(b=>{const r=b.getBoundingClientRect();return b.scrollWidth>b.clientWidth+1||r.right>box.right+1||r.left<box.left-1;}).map(b=>b.textContent).join(',')};})()`, &r)
		if r.Rows != 1 {
			failures = append(failures, l+": side tabs on "+string(rune('0'+r.Rows))+" rows")
		}
		if r.Clipped != "" {
			failures = append(failures, l+": clipped side tabs "+r.Clipped)
		}
		if l == "en" && r.Compact {
			failures = append(failures, "en: compact labels kept after switching back from a long language")
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%s", strings.Join(failures, "\n"))
	}
}
