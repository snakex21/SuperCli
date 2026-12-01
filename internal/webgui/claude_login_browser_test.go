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

	"supercli/internal/testbrowser"
)

// claudeAccountsTestServer serves a page with the Accounts (Konta) panel code
// as shipped (07a subscription usage, 11da Claude sign-in, 11e accounts) on
// top of small stubs for the app shell. The page defines claudeAccounts (what
// GET /api/claude/accounts returns), records every request, and leaves the
// sign-in and POST answers to the test (finishLogin, answers). Local only.
func claudeAccountsTestServer(t *testing.T, globals string) *httptest.Server {
	t.Helper()
	catalog, err := assetsFS.ReadFile("assets/locales/pl.json")
	if err != nil {
		t.Fatal(err)
	}
	var scripts []byte
	for _, name := range []string{"00b-error-text.js", "07a-subscription-usage.js", "11da-panel-claude.js", "11e-panel-accounts-mcp.js"} {
		b, err := assetsFS.ReadFile("assets/js/" + name)
		if err != nil {
			t.Fatal(err)
		}
		scripts = append(append(scripts, b...), '\n')
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app.css" {
			b, _ := assetsFS.ReadFile("assets/app.css")
			w.Header().Set("Content-Type", "text/css")
			w.Write(b)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/app.css"><style>body{display:block;margin:0;background:var(--bg)}#panel{max-width:660px;margin:30px auto;padding:0 16px}</style><main id="panel"></main><script>
var catalog=%s,panelContent=document.getElementById('panel'),ui={lang:'pl'};
%s
var sections={},currentSection='accounts',overlay={hidden:false},codexPollTimer=null;
function t(key){return catalog[key]||key;}function tnv(key,n,vars,shown){var s=t(key),f={},re=/(zero|one|two|few|many|other)\s*\{((?:[^{}]|\{[a-z_]+\})*)\}/g,m;while((m=re.exec(s)))f[m[1]]=m[2];var x=shown===undefined?String(n):String(shown),form=f[new Intl.PluralRules('pl').select(n)];if(form===undefined)form=f.other;s=form===undefined?s.replace('{n}',x):form.replace(/#/g,x);return s.replace(/\{([a-z_]+)\}/g,function(a,k){return vars&&Object.prototype.hasOwnProperty.call(vars,k)?String(vars[k]):a;});}
function el(tag,cls,text){var n=document.createElement(tag);n.className=cls||'';if(text)n.textContent=text;return n;}
function i18nEl(tag,cls,key){var n=el(tag,cls,t(key));n.dataset.i18nText=key;return n;}
function statsFormatter(){return new Intl.NumberFormat('pl-PL',{maximumFractionDigits:1});}function fmtInteger(n){return String(n);}function fmtDateTime(value){return new Date(value).toLocaleString('pl-PL');}
var requests=[],posts=[],answers=[],notices=[],finishLogin=null,modelsLoaded=0,statsRenders=0,panelsOpened=[];
function clone(v){return JSON.parse(JSON.stringify(v));}
function j(url,opts){requests.push(url+' '+(opts&&opts.method||'GET'));
 if(url==='/api/claude/accounts')return Promise.resolve({accounts:clone(claudeAccounts)});
 if(url==='/api/codex/accounts')return Promise.resolve({accounts:[]});
 if(url.indexOf('/api/claude/login')===0)return new Promise(function(resolve,reject){finishLogin=resolve;
  if(opts&&opts.signal)opts.signal.addEventListener('abort',function(){var e=new Error('aborted');e.name='AbortError';reject(e);});});
 return Promise.reject(new Error('unexpected '+url));}
function jpost(url,body){posts.push(url+' '+JSON.stringify(body));return new Promise(function(resolve){answers.push(resolve);});}
function toast(message,options){notices.push(message+(options&&options.detail?' ['+options.detail+']':''));}function loadModels(){modelsLoaded++;return Promise.resolve();}
function renderStats(){statsRenders++;return Promise.resolve();}function openPanel(name){panelsOpened.push(name);}
%s
</script>`, catalog, globals, scripts)
	}))
}

// Claude sign-in as the Accounts panel runs it: "Add account" and an
// account's "Sign in again" start the browser OAuth, the row says "logging
// in…" with Cancel, and when it finishes the account simply appears (toast,
// models and every account view reloaded).
func TestClaudeLoginNativeBrowser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	windows := []map[string]any{
		{"id": "five_hour", "window_seconds": 18000, "used_percent": 28, "remaining_percent": 72, "resets_at": time.Now().Add(2 * time.Hour)},
		{"id": "seven_day", "window_seconds": 604800, "used_percent": 15, "remaining_percent": 85, "resets_at": time.Now().Add(4 * 24 * time.Hour)},
	}
	fresh, _ := json.Marshal(map[string]any{"account": "account-2", "email": "bob@example.test", "logged_in": true,
		"usage": map[string]any{"captured_at": time.Now(), "windows": windows}})
	work, _ := json.Marshal(map[string]any{"account": "work", "email": "alice@example.test", "logged_in": false, "session_expired": true,
		"usage": map[string]any{"captured_at": time.Now().Add(-time.Hour), "windows": windows}})
	server := claudeAccountsTestServer(t, fmt.Sprintf("var fresh=%s,work=%s,claudeAccounts=[clone(work)];", fresh, work))
	defer server.Close()
	browser, err := testbrowser.Start(ctx, testbrowser.Options{Width: 1000, Height: 950})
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
 function row(label){return panelContent.querySelector('.claude-account-row[data-account="'+label+'"]');}
 function addButton(){return panelContent.querySelector('.accounts-add .accounts-add-button');}
 await sections.accounts();
 var relogin=row('work')&&Array.from(row('work').querySelectorAll('button')).find(function(b){return b.textContent===catalog['claude.relogin'];});
 check(relogin&&!relogin.disabled,'expired account lacks sign in again');
 check(addButton()&&!addButton().disabled,'add account missing');
 check(panelContent.querySelector('.claude-accounts-usage .claude-session-expired'),'expired session not said in usage');

 // Add account: one browser sign-in, the add row says "logging in" with Cancel.
 addButton().click();await settle();
 check(requests.filter(function(r){return r.indexOf('/api/claude/login')===0;}).join()==='/api/claude/login?lang=pl&add=1 POST','add did not start a new-account sign-in: '+requests.join());
 check(claudeLogin.busy&&claudeLogin.add,'login state not busy');
 var addRow=panelContent.querySelector('.accounts-add');
 check(addRow.textContent.includes(catalog['acct.loggingIn'])&&addButton().disabled,'add row does not show the running sign-in');
 check(Array.from(addRow.querySelectorAll('button')).some(function(b){return b.textContent===catalog['common.cancel'];}),'cancel missing');
 check(row('work').querySelector('button').disabled,'second sign-in allowed while one runs');
 startClaudeLogin({add:true});await settle();
 check(requests.filter(function(r){return r.indexOf('/api/claude/login')===0;}).length===1,'duplicate login allowed');
 var rendersBefore=statsRenders;
 claudeAccounts.push(clone(fresh));finishLogin({logged_in:true,account:'account-2'});await settle();
 check(!claudeLogin.busy,'login state stuck');
 check(notices.join('|')===catalog['claude.connected'],'missing success confirmation: '+notices.join('|'));
 check(modelsLoaded===1&&statsRenders>rendersBefore,'completion did not refresh models or statistics');
 check(row('account-2')&&row('account-2').textContent.includes('bob@example.test'),'new account not shown');
 check(!panelContent.querySelector('.accounts-add').textContent.includes(catalog['acct.loggingIn'])&&!addButton().disabled,'add row still busy');
 var card=panelContent.querySelector('.claude-accounts-usage [data-account="account-2"]');
 check(card&&card.textContent.includes('72%')&&card.textContent.includes('85%'),'remaining subscription not shown');
 check(card.querySelectorAll('[role="progressbar"]').length===2,'quota meters missing');
 check(!panelContent.textContent.includes('USD'),'subscription shown as API price');

 // Sign in again into one account, then cancel: no error toast, row back.
 Array.from(row('work').querySelectorAll('button')).find(function(b){return b.textContent===catalog['claude.relogin'];}).click();await settle();
 check(requests[requests.length-1]==='/api/claude/login?lang=pl&account=work POST'||requests.indexOf('/api/claude/login?lang=pl&account=work POST')>=0,'re-login did not target the account');
 check(row('work').textContent.includes(catalog['acct.loggingIn']),'account row does not show the running sign-in');
 var cancelButton=Array.from(row('work').querySelectorAll('button')).find(function(b){return b.textContent===catalog['common.cancel'];});
 check(cancelButton,'account cancel missing');
 cancelButton.click();await settle();
 check(!claudeLogin.busy&&notices.length===1,'cancel left the sign-in busy or showed an error: '+notices.join('|'));
 check(!row('work').textContent.includes(catalog['acct.loggingIn']),'account row still busy after cancel');

 // A sign-in that saved the account but could not finish setup says why.
 startClaudeLogin({add:true});await settle();finishLogin({logged_in:true,setup_error:'models unavailable'});await settle();
 check(notices.slice(-2).join('|')===catalog['claude.connected']+'|'+catalog['error.generic']+' [models unavailable]','setup error not shown: '+notices.join('|'));

 // Statistics' "sign in again" opens the Claude tab and starts the sign-in.
 overlay.hidden=true;
 var summary=renderSubscriptionSummary([{provider:'Claude',session_expired:true,windows:fresh.usage.windows}]);
 var link=summary.querySelector('.subscription-relogin[role="button"]');
 check(link&&summary.textContent.includes(catalog['claude.sessionExpired']),'statistics lack re-login');
 link.click();await settle();
 check(panelsOpened.join()==='accounts'&&accountsTab()==='claude'&&claudeLogin.busy,'statistics re-login did not open the Claude sign-in');
 check(requests[requests.length-1]==='/api/claude/login?lang=pl POST','statistics re-login did not start the sign-in');
 finishLogin({logged_in:true});await settle();overlay.hidden=false;
 check(!claudeLogin.busy,'login state stuck after statistics re-login');

 var summaryText=subscriptionCostPrimary({subscriptionUsage:[{provider:'ChatGPT',windows:fresh.usage.windows},{provider:'Claude',windows:fresh.usage.windows}]});
 check(summaryText.includes('ChatGPT')&&summaryText.includes('Claude')&&summaryText.includes('72%'),'both subscription summaries missing');
 var future=new Date(Date.now()+3600e3).toISOString(),past=new Date(Date.now()-60e3).toISOString();
 var old=subscriptionCostPrimary({subscriptionUsage:[{provider:'Claude',windows:[{id:'five_hour',window_seconds:18000,remaining_percent:64,stale:true,resets_at:future}]}]});
 check(old.includes('64%')&&old.includes(t('acct.usage.stale')),'saved unexpired snapshot hidden after restart: '+old);
 var gone=subscriptionCostPrimary({subscriptionUsage:[{provider:'Claude',windows:[{id:'five_hour',window_seconds:18000,remaining_percent:64,stale:true,resets_at:past}]}]});
 check(!gone.includes('64%')&&gone.includes('—'),'expired window shown as current: '+gone);
 check(subscriptionUsageNeedsRefresh([{windows:[]}])&&subscriptionUsageNeedsRefresh([{windows:[{stale:true,resets_at:future}]}])&&!subscriptionUsageNeedsRefresh([{windows:[{stale:false,resets_at:future}]}]),'refresh need misdetected');
 return '';
 }catch(e){return e.stack||String(e);}})()`, &failure)
	if err != nil || failure != "" {
		t.Fatalf("%v / %s", err, failure)
	}
	if out := os.Getenv("SUPERCLI_AUTH_PREVIEW_DIR"); out != "" {
		if err := os.MkdirAll(out, 0700); err != nil {
			t.Fatal(err)
		}
		png, err := page.Screenshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "claude-connected.png"), png, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
