package webgui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
	"supercli/internal/account/rotation"
	"supercli/internal/llm"
	"supercli/internal/system/browser"
	"supercli/internal/testbrowser"
)

// Accounts panel (Konta) driven in a real browser against the real GUI and
// API: three Claude sign-ins with "Add account", one switched out of the
// rotation and back, the rotation states (in rotation, limited until, needs
// a new sign-in) and a removal, then two ChatGPT sign-ins with one switched
// off, and Providers counting the accounts in rotation. Sign-in pages,
// tokens and usage come from the local mock only (accountsMock); nothing
// reaches a real service.
// Both tabs show usage with the same dashboard (summary line, one card per
// account); "Refresh all accounts" asks for every Claude account's usage.
// SUPERCLI_UI_SHOTS_ACCOUNTS=<dir> saves screenshots of both tabs (with one
// and with three accounts) and Providers.
func TestAccountsPanelAddRotationRemoveNativeBrowser(t *testing.T) {
	if codexauth.IsHeadless() {
		t.Skip("no desktop session for the ChatGPT OAuth flow")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	mock := newAccountsMock(t, "alice", "bob", "carol", "erin", "frank", "gina")
	// ChatGPT usage (the standalone Codex usage path of backend_url) on the
	// same local mock.
	serveMock := mock.Config.Handler
	mock.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/backend/api/codex/usage" {
			reset := time.Now().Add(3 * time.Hour).Unix()
			fmt.Fprintf(w, `{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":35,"limit_window_seconds":18000,"reset_at":%d},"secondary_window":{"used_percent":12,"limit_window_seconds":604800,"reset_at":%d}}}`, reset, reset+5*86400)
			return
		}
		serveMock.ServeHTTP(w, r)
	})
	openLog := filepath.Join(t.TempDir(), "open.log")
	t.Setenv(claudeauth.DevAuthBaseEnv, mock.URL)
	t.Setenv(browser.DevOpenLogEnv, openLog)
	srv := newTestServer(t, false)
	cfg := fmt.Sprintf("[codex_auth]\nissuer = %q\nbackend_url = %q\nclient_id = \"fixture-client\"\n", mock.URL, mock.URL+"/backend")
	if err := os.WriteFile(filepath.Join(srv.eng.dataDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(srv.Handler())
	defer api.Close()

	b, err := testbrowser.Start(ctx, testbrowser.Options{Width: 1280, Height: 960})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	page, err := b.NewPage(ctx, api.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	var ready bool
	for i := 0; i < 400 && !ready; i++ {
		_ = page.Eval(ctx, `typeof openPanel==='function'&&typeof sections==='object'&&!!sections.accounts&&typeof loadLanguage==='function'`, &ready)
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatal("GUI did not start")
	}
	// run evaluates body in the page; it returns "" or why it failed.
	run := func(name, body string) {
		t.Helper()
		var failure string
		script := `(async()=>{try{
function check(ok,why){if(!ok)throw Error(why);}
async function until(fn,why,ms){var end=Date.now()+(ms||20000);for(;;){var v=fn();if(v)return v;if(Date.now()>end)throw Error('timeout: '+why);await new Promise(r=>setTimeout(r,40));}}
function rows(){return Array.from(document.querySelectorAll('#panel-content .claude-account-row, #panel-content .codex-account-row'));}
function addButton(){return document.querySelector('#panel-content .accounts-add-button');}
function state(r){var b=r.querySelector('.acct-state');return b&&b.getAttribute('data-rotation');}
function noActive(){check(!document.querySelector('#panel-content .acct-badge.active, #panel-content .accounts-activate')&&!/Ustaw jako aktywne|Aktywne/.test(document.querySelector('#panel-content').textContent),'an active account is still shown');}
` + body + `
return '';
}catch(e){return e.stack||String(e);}})()`
		if err := page.Eval(ctx, script, &failure); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if failure != "" {
			t.Fatalf("%s: %s", name, failure)
		}
	}
	shotDir := os.Getenv("SUPERCLI_UI_SHOTS_ACCOUNTS")
	shot := func(name string) {
		t.Helper()
		if shotDir == "" {
			return
		}
		if err := os.MkdirAll(shotDir, 0o755); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond) // fonts and the last patch settle
		png, err := page.Screenshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shotDir, name), png, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	signIn := func(n int) {
		t.Helper()
		followOpenedURL(t, openLog, n)
	}

	run("open Accounts in Polish", `
await loadLanguage('pl');ui.lang='pl';ui.theme='dark';applyUI();if(typeof applyI18n==='function')applyI18n();
openPanel('accounts');
await until(()=>document.querySelector('#panel-content .accounts-tabs'),'tabs');
var tabs=document.querySelectorAll('#panel-content .accounts-tabs [role="tab"]');
check(tabs.length===2&&tabs[0].getAttribute('aria-selected')==='true','Claude tab not first/selected');
check(rows().length===0&&addButton()&&!addButton().disabled,'empty Claude tab without "Dodaj konto"');
addButton().click();
await until(()=>document.querySelector('#panel-content .accounts-add .lr-title'),'pending sign-in row');
`)
	signIn(1)
	run("first Claude account", `
await until(()=>rows().length===1&&state(rows()[0])==='rotation'&&!addButton().disabled,'alice signed in and in rotation');
check(rows()[0].textContent.includes('alice@example.test'),'alice e-mail: '+rows()[0].textContent);
check(rows()[0].textContent.includes('W rotacji'),'state text: '+rows()[0].textContent);
noActive();
var usage=await until(()=>{var u=document.querySelector('#panel-content .account-usage[data-usage-provider="claude"]');return u&&u.querySelector('.account-usage-card .codex-usage-meter')&&u;},'Claude usage card');
check(usage.querySelectorAll('.account-usage-card').length===1,'one card per account');
check(usage.querySelector('.account-usage-summary').textContent.includes('Konta: 1'),'summary: '+usage.querySelector('.account-usage-summary').textContent);
check(!Array.from(usage.querySelectorAll('button')).some(b=>/Odśwież token|Odśwież wszystkie konta/.test(b.textContent)),'token or refresh-all button in the usage section of one account');
check(!usage.querySelector('.subscription-account-name'),'bare provider label above the bars');
`)
	shot("konta-claude-1.png")
	run("add a second Claude account", `
window.__claudeGroup=document.querySelector('#panel-content .claude-accounts');
addButton().click();
await until(()=>addButton().disabled,'second sign-in started');
`)
	signIn(2)
	run("second Claude account", `
await until(()=>rows().length===2&&!addButton().disabled,'bob listed');
check(document.querySelector('#panel-content .claude-accounts')===window.__claudeGroup,'the list was re-rendered instead of patched');
check(rows().every(r=>state(r)==='rotation'),'both accounts in rotation: '+rows().map(state));
check(rows()[1].textContent.includes('bob@example.test'),'bob e-mail');
addButton().click();
await until(()=>addButton().disabled,'third sign-in started');
`)
	signIn(3)
	run("third Claude account, then switch one out of rotation and back", `
await until(()=>rows().length===3&&!addButton().disabled,'carol listed');
var bob=rows()[1];
bob.querySelector('.accounts-rotation-toggle').click();
await until(()=>state(rows()[1])==='excluded','bob out of rotation');
check(rows()[1].textContent.includes('Wyłączone z rotacji')&&rows()[1].querySelector('.accounts-rotation-toggle').textContent.includes('Włącz do rotacji'),'excluded row: '+rows()[1].textContent);
check(document.querySelector('#panel-content .claude-accounts')===window.__claudeGroup,'re-rendered on the switch');
window.__excluded=true;
`)
	if !rotation.Excluded(srv.eng.dataDir, rotation.Claude)["account-2"] {
		t.Fatalf("the switch did not reach the rotation list: %v", rotation.Excluded(srv.eng.dataDir, rotation.Claude))
	}
	run("back into rotation", `
rows()[1].querySelector('.accounts-rotation-toggle').click();
await until(()=>state(rows()[1])==='rotation','bob back in rotation');
var usage=document.querySelector('#panel-content .claude-accounts-usage');
check(usage.querySelectorAll('.account-usage-card').length===3,'usage cards per account');
check(usage.querySelector('.account-usage-summary').textContent.includes('Konta: 3'),'summary: '+usage.querySelector('.account-usage-summary').textContent);
check(!Array.from(usage.querySelectorAll('button')).some(b=>/Odśwież token/.test(b.textContent)),'token button in the usage section');
window.__claudeCard=usage.querySelector('.account-usage-card');
`)
	shot("konta-claude-3.png")
	run("refresh all Claude accounts", `
var usage=document.querySelector('#panel-content .claude-accounts-usage');
var all=Array.from(usage.querySelectorAll('button')).find(b=>b.textContent.includes('Odśwież wszystkie konta'));
check(all,'no "Odśwież wszystkie konta" with three accounts');
var sent=[],post=jpost;jpost=function(url,body){sent.push(url+' '+JSON.stringify(body));return post.apply(this,arguments);};
try{all.click();
await until(()=>all.disabled,'refresh started');
await until(()=>!all.disabled,'refresh finished');}finally{jpost=post;}
check(sent.join('|')==='/api/claude/usage {"account":"default"}|/api/claude/usage {"account":"account-2"}|/api/claude/usage {"account":"account-3"}','refresh all posts: '+sent.join('|'));
check(document.querySelector('#panel-content .claude-accounts-usage')===usage&&usage.querySelector('.account-usage-card')===window.__claudeCard,'usage rebuilt instead of patched');
`)
	if len(rotation.Excluded(srv.eng.dataDir, rotation.Claude)) != 0 {
		t.Fatalf("still out of rotation: %v", rotation.Excluded(srv.eng.dataDir, rotation.Claude))
	}
	// Bob hits a limit (a 429 cooldown, as the router records it) and
	// carol's session can no longer be renewed.
	limitedUntil := time.Now().Add(90 * time.Minute)
	llm.NoteAccountCooldown(llm.ClaudeCooldownKey("account-2"), limitedUntil)
	t.Cleanup(func() { llm.NoteAccountCooldown(llm.ClaudeCooldownKey("account-2"), time.Now()) })
	markClaudeReauth(t, srv.eng.dataDir, "account-3")
	run("states: in rotation, limited, needs a new sign-in", `
document.querySelector('#panel-content .claude-accounts .g-act').click();
await until(()=>rows().map(state).join()==='rotation,limited,reauth','states: '+rows().map(state));
check(/Limit do [^·]*\d{1,2}:\d{2}/.test(rows()[1].textContent),'limited row: '+rows()[1].textContent); // a reset after midnight also names the day
check(rows()[2].textContent.includes('Wymaga ponownego logowania'),'reauth row: '+rows()[2].textContent);
check(!rows()[2].querySelector('.accounts-rotation-toggle'),'a switch on an account that needs a sign-in');
check(Array.from(rows()[2].querySelectorAll('button')).some(b=>b.textContent.includes('Zaloguj ponownie')||b.textContent.includes('Zaloguj')),'no sign-in-again action: '+rows()[2].textContent);
check(document.querySelector('#panel-content .claude-accounts')===window.__claudeGroup,'re-rendered on refresh');
noActive();
`)
	shot("konta-claude.png")
	run("remove the third Claude account", `
var carol=rows().find(r=>r.textContent.includes('carol@example.test'));
carol.querySelector('button.danger').click();
await until(()=>rows().length===2,'carol removed');
check(document.querySelector('#panel-content .claude-accounts')===window.__claudeGroup,'re-rendered on removal');
document.querySelectorAll('#panel-content .accounts-tabs [role="tab"]')[1].click();
await until(()=>document.querySelector('#panel-content .codex-accounts'),'ChatGPT tab');
check(rows().every(r=>!r.getAttribute('data-rotation')),'ChatGPT account in rotation before any sign-in');
addButton().click();
await until(()=>rows().length===1&&rows()[0].getAttribute('data-account')==='default','pending ChatGPT sign-in listed');
`)
	signIn(4)
	run("first ChatGPT account", `
await until(()=>rows().length===1&&rows()[0].getAttribute('data-rotation')==='rotation','erin signed in',30000);
var usage=await until(()=>{var u=document.querySelector('#panel-content .account-usage[data-usage-provider="codex"]');return u&&u.querySelector('.account-usage-card .codex-usage-meter')&&u;},'ChatGPT usage card',30000);
check(usage.querySelector('.account-usage-summary').textContent.includes('Konta: 1'),'summary: '+usage.querySelector('.account-usage-summary').textContent);
check(rows()[0].textContent.includes('Token odświeżony')&&!rows()[0].textContent.includes('Zaktualizowano'),'token time in the row: '+rows()[0].textContent);
check(usage.querySelector('.account-usage-captured').textContent.startsWith('Zaktualizowano'),'usage time on the card');
`)
	shot("konta-chatgpt-1.png")
	run("add a second ChatGPT account", `
addButton().click();
await until(()=>rows().length===2,'second ChatGPT sign-in listed');
`)
	signIn(5)
	run("second ChatGPT account, then out of rotation", `
await until(()=>rows().length===2&&rows().every(r=>r.getAttribute('data-rotation')==='rotation'),'frank signed in',30000);
var text=rows().map(r=>r.textContent).join(' | ');
check(text.includes('erin@example.test')&&text.includes('frank@example.test'),'ChatGPT e-mails: '+text);
addButton().click();
await until(()=>rows().length===3,'third ChatGPT sign-in listed');
`)
	signIn(6)
	run("third ChatGPT account, then one out of rotation", `
await until(()=>rows().length===3&&rows().every(r=>r.getAttribute('data-rotation')==='rotation'),'gina signed in',30000);
var usage=await until(()=>{var u=document.querySelector('#panel-content .codex-usage');return u&&u.querySelectorAll('.account-usage-card .codex-usage-meter').length>=6&&u;},'three ChatGPT usage cards',30000);
check(usage.querySelector('.account-usage-summary').textContent.includes('Konta: 3'),'summary: '+usage.querySelector('.account-usage-summary').textContent);
check(Array.from(usage.querySelectorAll('button')).some(b=>b.textContent.includes('Odśwież wszystkie konta')),'no refresh-all with three accounts');
`)
	shot("konta-chatgpt-3.png")
	run("frank out of rotation", `
var frank=rows().find(r=>r.textContent.includes('frank@example.test'));
frank.querySelector('.accounts-rotation-toggle').click();
await until(()=>rows().find(r=>r.textContent.includes('frank@example.test')).getAttribute('data-rotation')==='excluded','frank out of rotation');
noActive();
`)
	shot("konta-chatgpt.png")
	run("Providers summary and link", `
openPanel('providers');
var row=n=>Array.from(document.querySelectorAll('#panel-content .list-row')).find(r=>r.querySelector('.note')&&r.querySelector('.note').textContent===n);
await until(()=>row('claude')&&row('codex'),'OAuth provider rows');
check(row('claude').querySelector('.lr-sub').textContent.includes('1 konto w rotacji'),'Claude row: '+row('claude').querySelector('.lr-sub').textContent);
check(!row('claude').querySelector('.lr-sub').textContent.includes('Konto:'),'Claude row names one account');
check(row('codex').querySelector('.lr-sub').textContent.includes('2 konta w rotacji'),'ChatGPT row: '+row('codex').querySelector('.lr-sub').textContent);
check(row('claude').querySelector('.provider-accounts-link'),'no link to Konta');
`)
	shot("dostawcy.png")
	run("link opens the Claude tab", `
var row=n=>Array.from(document.querySelectorAll('#panel-content .list-row')).find(r=>r.querySelector('.note')&&r.querySelector('.note').textContent===n);
row('claude').querySelector('.provider-accounts-link').click();
await until(()=>document.querySelector('#panel-content .claude-accounts'),'Claude tab from Providers');
check(currentSection==='accounts','not on Konta');
`)
	labels, _ := claudeauth.ListAccounts(srv.eng.dataDir)
	if len(labels) != 2 {
		t.Fatalf("Claude accounts after removal: %v", labels)
	}
	codexLabels, _ := codexauth.ListAccounts(srv.eng.dataDir)
	if len(codexLabels) != 3 || !rotation.Excluded(srv.eng.dataDir, rotation.Codex)["account-2"] {
		t.Fatalf("ChatGPT accounts: %v, out of rotation %v", codexLabels, rotation.Excluded(srv.eng.dataDir, rotation.Codex))
	}
}

// markClaudeReauth makes a saved Claude login one that can no longer be
// renewed (as after a rejected refresh token): it needs a new sign-in.
func markClaudeReauth(t *testing.T, dataDir, label string) {
	t.Helper()
	path := filepath.Join(dataDir, "claude-auth-"+label+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tokens map[string]any
	if err := json.Unmarshal(b, &tokens); err != nil {
		t.Fatal(err)
	}
	tokens["reauth_required"] = true
	b, _ = json.Marshal(tokens)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
