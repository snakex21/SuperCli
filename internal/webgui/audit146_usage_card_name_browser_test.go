package webgui

import (
	"strings"
	"testing"
)

// audit-146 D2: the usage cards under Konta and in Zużycie were titled with
// the raw account label ("default", "account-2") while the account list
// right above named the same account by e-mail with "Konto domyślne"
// underneath. A card is now named like its row, in the UI language; the
// automatic label "account-2" reads "Konto 2" (reviewer V13).
func TestAudit146UsageCardsNameAccountsLikeTheList(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	for _, lang := range []string{"pl", "de", "ru"} {
		app.setLanguage(lang)
		var got struct {
			Titles, Metas, Default, Second string
		}
		app.eval(`(()=>{const reset=Math.floor(Date.now()/1000)+3600;const usage={plan_type:'plus',rate_limits:[{id:'codex',primary:{used_percent:35,remaining_percent:65,window_seconds:18000,resets_at:reset}}]};
 const root=renderCodexUsageDashboard({accounts:[{label:'default',email:'erin@example.test',logged_in:true,usage},{label:'account-2',email:'frank@example.test',logged_in:true,usage}]});
 const cards=[...root.querySelectorAll('.account-usage-card')];
 return {Titles:cards.map(c=>c.querySelector('.codex-usage-account-head strong').textContent).join('|'),
  Metas:cards.map(c=>c.querySelector('.codex-usage-meta').textContent).join('|'),Default:t('acct.defaultName'),Second:t('acct.numberedName').replace('{n}','2')};})()`, &got)
		if got.Titles != "erin@example.test|frank@example.test" {
			t.Errorf("%s: card titles %q, want the e-mails like the account rows", lang, got.Titles)
		}
		if !strings.HasPrefix(got.Metas, got.Default+" · plus|"+got.Second+" · plus") || strings.Contains(got.Metas, "account-2") {
			t.Errorf("%s: card details %q, want %q and %q", lang, got.Metas, got.Default, got.Second)
		}
	}
}
