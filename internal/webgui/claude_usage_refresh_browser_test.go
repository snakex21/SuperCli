package webgui

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"supercli/internal/testbrowser"
)

// The Claude usage in the Accounts panel (one card per account): "Refresh
// usage" updates the shown numbers in place (same nodes, no clearing), the
// account row's "Refresh token" renews that account, and an expired session
// shows its notice next to the last-known values.
func TestClaudeUsageRefreshPatchesInPlaceBrowser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	account := func(used float64) map[string]any {
		return map[string]any{"account": "default", "email": "alice@example.test", "logged_in": true, "rotation": "rotation",
			"usage": map[string]any{"captured_at": time.Now(), "windows": []map[string]any{
				{"id": "seven_day", "window_seconds": 604800, "used_percent": used, "remaining_percent": 100 - used, "resets_at": time.Now().Add(4 * 24 * time.Hour)},
			}}}
	}
	expired := account(42)
	expired["logged_in"], expired["session_expired"], expired["rotation"] = false, true, "reauth"
	before, _ := json.Marshal(account(21))
	afterToken, _ := json.Marshal(account(30))
	afterUsage, _ := json.Marshal(account(42))
	gone, _ := json.Marshal(expired)
	server := claudeAccountsTestServer(t, fmt.Sprintf("var before=%s,afterToken=%s,afterUsage=%s,gone=%s,claudeAccounts=[clone(before)];", before, afterToken, afterUsage, gone))
	defer server.Close()
	browser, err := testbrowser.Start(ctx, testbrowser.Options{Width: 900, Height: 700})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	page, err := browser.NewPage(ctx, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var failure string
	err = page.Eval(ctx, `(async()=>{try{
 function check(ok,why){if(!ok)throw Error(why);}
 async function settle(){for(var i=0;i<8;i++)await new Promise(function(r){setTimeout(r,0);});}
 await sections.accounts();
 var root=panelContent.querySelector('.claude-accounts-usage');
 var card=root&&root.querySelector('[data-account="default"]');
 check(card&&card.textContent.includes('79%'),'initial remaining not shown');
 var usage=card.querySelector('[data-usage-refresh="account"]');
 check(usage&&usage.textContent===catalog['acct.usage.refresh'],'refresh usage button missing');
 check(!root.querySelector('[data-claude-action]'),'old dashboard actions present');
 var meter=card.querySelector('[role="progressbar"]'),strong=card.querySelector('.codex-usage-window-values strong');
 check(meter&&strong,'bars missing');

 // Token renewal is in the account row; the usage card is patched in place.
 var row=panelContent.querySelector('.claude-account-row[data-account="default"]');
 var token=Array.from(row.querySelectorAll('button')).find(function(b){return b.textContent===catalog['acct.refreshTok'];});
 check(token,'refresh token missing in the account row');
 token.click();await settle();
 check(posts.join()==='/api/claude/refresh {"account":"default"}'&&token.disabled,'token refresh not sent for the account: '+posts.join());
 claudeAccounts=[clone(afterToken)];answers.shift()({ok:true});await settle();
 check(notices.join('|')===catalog['common.ok'],'token refresh not confirmed: '+notices.join('|'));
 check(panelContent.querySelector('.claude-accounts-usage')===root&&root.querySelector('[data-account="default"]')===card,'usage section rebuilt');
 check(card.querySelector('[role="progressbar"]')===meter&&card.querySelector('.codex-usage-window-values strong')===strong,'bars rebuilt (flicker)');
 check(strong.textContent.includes('70%'),'numbers not updated after token refresh: '+strong.textContent);

 // Refresh usage: one POST for the account, button busy until it answers.

 usage=card.querySelector('[data-usage-refresh="account"]');
 usage.click();await settle();
 check(posts[1]==='/api/claude/usage {"account":"default"}'&&usage.disabled,'usage refresh not sent: '+posts.join());
 usage.click();await settle();check(posts.length===2,'second refresh started while busy');
 claudeAccounts=[clone(afterUsage)];answers.shift()({ok:true});await settle();
 check(panelContent.querySelector('.claude-accounts-usage')===root&&root.querySelector('[data-account="default"]')===card,'usage refresh rebuilt the section');
 check(strong.textContent.includes('58%')&&card.querySelector('[role="progressbar"]')===meter,'usage refresh not patched in place');
 check(meter.getAttribute('aria-valuenow')==='58','meter not updated');
 check(!card.querySelector('[data-usage-refresh="account"]').disabled,'refresh button stuck');

 // The session expires: the card says so next to the last-known values.
 claudeAccounts=[clone(gone)];
 card.querySelector('[data-usage-refresh="account"]').click();await settle();
 answers.shift()({ok:false,logged_in:false,session_expired:true,usage_error:'Claude session expired'});await settle();
 check(notices[notices.length-1]===catalog['claude.sessionExpired']+' [Claude session expired]','expiry reason not shown: '+notices.join('|'));
 check(panelContent.querySelector('.claude-accounts-usage')===root&&root.querySelector('[data-account="default"]')===card,'expired state rebuilt the section');
 var notice=card.querySelector('.claude-session-expired');
 check(notice&&notice.textContent===catalog['claude.sessionExpired'],'session expired notice missing');
 check(card.textContent.includes('58%'),'last known values hidden');
 check(!card.querySelector('[data-usage-refresh]'),'refresh offered for an expired session');
 row=panelContent.querySelector('.claude-account-row[data-account="default"]');
 check(Array.from(row.querySelectorAll('button')).some(function(b){return b.textContent===catalog['claude.relogin'];}),'account row lacks sign in again');

 resetCreditAccounts=[{account:'default',provider_type:'codex',reset_credits:2,windows:[]}];
 check(addResetCreditButton(document.createElement('div'),null,'usage limit reached · claude-opus-5-5')===null,'ChatGPT reset offered for a Claude limit');
 check(addResetCreditButton(document.createElement('div'),null,'usage_limit_reached · gpt-5.5')!==null,'ChatGPT reset missing for a ChatGPT limit');
 return '';
}catch(e){return e.stack||String(e);}})()`, &failure)
	if err != nil {
		t.Fatal(err)
	}
	if failure != "" {
		t.Fatal(failure)
	}
}
