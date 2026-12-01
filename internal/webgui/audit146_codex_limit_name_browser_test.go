package webgui

import "testing"

// audit-146 D8 (GUI): a ChatGPT usage card names the limit ("codex · 5 h
// window") only when the account has several limits, like the Claude cards.
func TestAudit146CodexUsageCardNamesLimitOnlyWhenSeveral(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	app.setLanguage("en")
	var got struct{ One, Two string }
	app.eval(`(()=>{const reset=Math.floor(Date.now()/1000)+3600;const w=()=>({used_percent:35,remaining_percent:65,window_seconds:18000,resets_at:reset});
 const labels=limits=>[...renderCodexUsageDashboard({accounts:[{label:'default',email:'erin@example.test',logged_in:true,usage:{rate_limits:limits}}]}).querySelectorAll('.codex-usage-window-label')].map(n=>n.textContent).join('|');
 return {One:labels([{id:'codex',primary:w()}]),Two:labels([{id:'codex',primary:w()},{id:'codex_mini',primary:w()}])};})()`, &got)
	if got.One == "" || got.One != app.text(`codexUsageWindowLabel(18000,'primary')`) {
		t.Errorf("single limit label %q, want the bare window label", got.One)
	}
	if got.Two != "codex · "+got.One+"|codex_mini · "+got.One {
		t.Errorf("two limits read %q, want them named", got.Two)
	}
}

func (a *audit130App) text(expr string) string {
	a.t.Helper()
	var s string
	a.eval(expr, &s)
	return s
}
