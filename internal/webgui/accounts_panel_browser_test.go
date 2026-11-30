package webgui

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
	"supercli/internal/system/browser"
	"supercli/internal/testbrowser"
)

// Accounts panel (Konta) driven in a real browser against the real GUI and
// API: two Claude sign-ins with "Add account", a switch of the active
// account and a removal, then two ChatGPT sign-ins, and Providers showing
// the account in use. Sign-in pages, tokens and usage come from the local
// mock only (accountsMock); nothing reaches a real service.
// SUPERCLI_UI_SHOTS_ACCOUNTS=<dir> saves screenshots of both tabs and Providers.
func TestAccountsPanelAddSwitchRemoveNativeBrowser(t *testing.T) {
	if codexauth.IsHeadless() {
		t.Skip("no desktop session for the ChatGPT OAuth flow")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	mock := newAccountsMock(t, "alice", "bob", "erin", "frank")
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
await until(()=>rows().length===1&&rows()[0].querySelector('.acct-badge.active')&&!addButton().disabled,'alice signed in and active');
check(rows()[0].textContent.includes('alice@example.test'),'alice e-mail: '+rows()[0].textContent);
window.__claudeGroup=document.querySelector('#panel-content .claude-accounts');
addButton().click();
await until(()=>addButton().disabled,'second sign-in started');
`)
	signIn(2)
	run("second Claude account, then switch", `
await until(()=>rows().length===2&&!addButton().disabled,'bob listed');
check(document.querySelector('#panel-content .claude-accounts')===window.__claudeGroup,'the list was re-rendered instead of patched');
var r=rows();
check(r[0].querySelector('.acct-badge.active')&&!r[1].querySelector('.acct-badge.active'),'adding changed the active account');
check(r[1].textContent.includes('bob@example.test'),'bob e-mail');
r[1].querySelector('.accounts-activate').click();
await until(()=>rows()[1].querySelector('.acct-badge.active')&&!rows()[0].querySelector('.acct-badge.active'),'bob active');
check(document.querySelectorAll('#panel-content .claude-usage').length===2,'usage per account');
`)
	var active map[string]any
	getJSON(t, api.URL, "/api/claude/account", &active)
	if active["email"] != "bob@example.test" {
		t.Fatalf("the switch did not reach the API: %v", active)
	}
	shot("konta-claude.png")
	run("remove the first Claude account", `
var alice=rows().find(r=>r.textContent.includes('alice@example.test'));
alice.querySelector('button.danger').click();
await until(()=>rows().length===1,'alice removed');
check(rows()[0].textContent.includes('bob@example.test')&&rows()[0].querySelector('.acct-badge.active'),'bob stays active');
check(document.querySelector('#panel-content .claude-accounts')===window.__claudeGroup,'re-rendered on removal');
document.querySelectorAll('#panel-content .accounts-tabs [role="tab"]')[1].click();
await until(()=>document.querySelector('#panel-content .codex-accounts'),'ChatGPT tab');
check(rows().every(r=>!r.querySelector('.acct-badge.rotation')),'ChatGPT account in rotation before any sign-in');
addButton().click();
await until(()=>rows().length===1&&rows()[0].getAttribute('data-account')==='default','pending ChatGPT sign-in listed');
`)
	signIn(3)
	run("first ChatGPT account", `
await until(()=>rows().length===1&&rows()[0].querySelector('.acct-badge.rotation'),'erin signed in',30000);
addButton().click();
await until(()=>rows().length===2,'second ChatGPT sign-in listed');
`)
	signIn(4)
	run("second ChatGPT account", `
await until(()=>rows().length===2&&rows().every(r=>r.querySelector('.acct-badge.rotation')),'frank signed in',30000);
var text=rows().map(r=>r.textContent).join(' | ');
check(text.includes('erin@example.test')&&text.includes('frank@example.test'),'ChatGPT e-mails: '+rows().map(r=>r.textContent).join(' | '));
check(!document.querySelector('#panel-content .acct-badge.active'),'a ChatGPT account marked active');
`)
	shot("konta-chatgpt.png")
	run("Providers summary and link", `
openPanel('providers');
var row=n=>Array.from(document.querySelectorAll('#panel-content .list-row')).find(r=>r.querySelector('.note')&&r.querySelector('.note').textContent===n);
await until(()=>row('claude')&&row('codex'),'OAuth provider rows');
check(row('claude').querySelector('.lr-sub').textContent.includes('Konto: bob@example.test'),'Claude row: '+row('claude').querySelector('.lr-sub').textContent);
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
	if len(labels) != 1 || claudeauth.ActiveAccount(srv.eng.dataDir) != labels[0] {
		t.Fatalf("Claude accounts after removal: %v active %s", labels, claudeauth.ActiveAccount(srv.eng.dataDir))
	}
	codexLabels, _ := codexauth.ListAccounts(srv.eng.dataDir)
	if len(codexLabels) != 2 {
		t.Fatalf("ChatGPT accounts: %v", codexLabels)
	}
}
