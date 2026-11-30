package webgui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"supercli/internal/testbrowser"
)

// The Claude usage section's "refresh token" / "refresh usage" buttons update
// the shown numbers in place (same nodes, no clearing), and an expired session
// turns the actions into "sign in again" next to the last-known values.
func TestClaudeUsageRefreshPatchesInPlaceBrowser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	catalog, _ := assetsFS.ReadFile("assets/locales/pl.json")
	js, _ := assetsFS.ReadFile("assets/js/11da-panel-claude.js")
	quotas, _ := assetsFS.ReadFile("assets/js/07a-subscription-usage.js")
	window := func(used float64) map[string]any {
		return map[string]any{"captured_at": time.Now(), "windows": []map[string]any{
			{"id": "seven_day", "window_seconds": 604800, "used_percent": used, "remaining_percent": 100 - used, "resets_at": time.Now().Add(4 * 24 * time.Hour)},
		}}
	}
	before, _ := json.Marshal(map[string]any{"logged_in": true, "usage": window(21)})
	afterToken, _ := json.Marshal(map[string]any{"ok": true, "logged_in": true, "usage": window(30)})
	afterUsage, _ := json.Marshal(map[string]any{"ok": true, "logged_in": true, "usage": window(42)})
	expired, _ := json.Marshal(map[string]any{"ok": false, "logged_in": false, "session_expired": true, "usage_error": "Claude session expired", "usage": window(42)})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app.css" {
			b, _ := assetsFS.ReadFile("assets/app.css")
			w.Header().Set("Content-Type", "text/css")
			w.Write(b)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><link rel="stylesheet" href="/app.css"><main id="panel"></main><script>
var catalog=%s,before=%s,afterToken=%s,afterUsage=%s,expired=%s,panelContent=document.getElementById('panel'),ui={lang:'pl'};
function t(key){return catalog[key]||key;}function tnv(key,n,vars,shown){var s=t(key),f={},re=/(zero|one|two|few|many|other)\s*\{((?:[^{}]|\{[a-z_]+\})*)\}/g,m;while((m=re.exec(s)))f[m[1]]=m[2];var x=shown===undefined?String(n):String(shown),form=f[new Intl.PluralRules(ui.lang||'en').select(n)];if(form===undefined)form=f.other;s=form===undefined?s.replace('{n}',x):form.replace(/#/g,x);return s.replace(/\{([a-z_]+)\}/g,function(a,k){return vars&&Object.prototype.hasOwnProperty.call(vars,k)?String(vars[k]):a;});}function el(tag,cls,text){var n=document.createElement(tag);n.className=cls||'';if(text)n.textContent=text;return n;}
function statsFormatter(){return new Intl.NumberFormat('pl-PL',{maximumFractionDigits:1});}function fmtInteger(n){return String(n);}function fmtDateTime(value){return new Date(value).toLocaleString('pl-PL');}
var posts=[],answers=[],notices=[],statsRenders=0,loginOpened=0;
function jpost(url,body){posts.push(url);return new Promise(function(resolve){answers.push(resolve);});}
var gets=[];function j(url,opts){gets.push(url+" "+(opts&&opts.method||"GET"));return Promise.resolve({ok:true,logged_in:true});}
function toast(m){notices.push(m);}function renderStats(){statsRenders++;return Promise.resolve();}
var overlay={hidden:false};function openPanel(){}
%s
%s
renderClaudeLogin=function(){loginOpened++;};var loadedModels=0;function loadModels(){loadedModels++;return Promise.resolve();}
</script>`, catalog, before, afterToken, afterUsage, expired, quotas, js)
	}))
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
 function tick(){return new Promise(function(r){setTimeout(r,0);});}
 var root=renderClaudeUsageDashboard(before);panelContent.appendChild(root);
 var token=root.querySelector('[data-claude-action="token"]'),usage=root.querySelector('[data-claude-action="usage"]');
 check(token&&usage&&token.textContent===catalog['acct.refreshTok'],'refresh token / usage buttons missing');
 check(root.textContent.includes('79%'),'initial remaining not shown');
 var meter=root.querySelector('[role="meter"]'),strong=root.querySelector('.subscription-window-line strong');
 token.click();await tick();
 check(posts.join()==='/api/claude/refresh','token refresh endpoint not called');
 check(token.disabled&&usage.disabled,'buttons not disabled while busy');
 usage.click();await tick();check(posts.length===1,'second action started while busy');
 answers.shift()(afterToken);await tick();await tick();
 check(root.isConnected&&panelContent.firstChild===root,'section replaced instead of patched');
 check(root.querySelector('[role="meter"]')===meter&&root.querySelector('.subscription-window-line strong')===strong,'bars rebuilt (flicker)');
 check(strong.textContent.includes('70%')&&!token.disabled&&!usage.disabled,'numbers or buttons not updated');
 check(statsRenders===1&&notices.length===1,'statistics not refreshed or no confirmation');
 usage.click();await tick();
 check(posts[1]==='/api/claude/usage','usage refresh endpoint not called');
 answers.shift()(afterUsage);await tick();await tick();
 check(strong.textContent.includes('58%')&&root.querySelector('[role="meter"]')===meter,'usage refresh not patched in place');
 token.click();await tick();answers.shift()(expired);await tick();await tick();
 check(root.isConnected,'expired state rebuilt the section');
 var notice=root.querySelector('.claude-session-expired');
 check(notice&&notice.textContent===catalog['claude.sessionExpired'],'session expired notice missing');
 check(notices[notices.length-1]==='Claude session expired','expiry reason not shown');
 var relogin=root.querySelector('[data-claude-action="login"]');
 check(relogin&&relogin.textContent===catalog['claude.relogin']&&!root.querySelector('[data-claude-action="token"]'),'re-login action missing');
 check(root.textContent.includes('58%')&&root.querySelector('[role="meter"]')===meter,'last known values hidden or rebuilt');
 var rendersBefore=statsRenders;relogin.click();await tick();await tick();await tick();
 check(loginOpened===0,'re-login opened a separate sign-in screen');
 check(gets.indexOf('/api/claude/login?lang=pl POST')>=0,'re-login did not start the browser sign-in');
 check(notices.indexOf(catalog['claude.connected'])>=0&&loadedModels===1&&statsRenders>rendersBefore,'finished sign-in not confirmed or views not refreshed');
 check(!claudeLogin.busy,'login state stuck');
 var summary=renderSubscriptionSummary([{provider:'Claude',session_expired:true,windows:before.usage.windows}]);
 check(summary.querySelector('.subscription-relogin[role="button"]')&&summary.textContent.includes(catalog['claude.sessionExpired']),'statistics lack re-login');
 resetCreditAccounts=[{account:'default',provider_type:'codex',reset_credits:2,windows:[]}];
 check(addResetCreditButton(document.createElement('div'),null,'usage limit reached · claude-opus-5-5')===null,'ChatGPT reset offered for a Claude limit');
 check(addResetCreditButton(document.createElement('div'),null,'usage_limit_reached · gpt-5.5')!==null,'ChatGPT reset missing for a ChatGPT limit');
 return '';
}catch(e){return String(e&&e.message||e);}})()`, &failure)
	if err != nil {
		t.Fatal(err)
	}
	if failure != "" {
		t.Fatal(failure)
	}
}
