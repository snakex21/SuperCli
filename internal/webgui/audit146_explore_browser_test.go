package webgui

// audit-146 explorer: walks every control-panel section and sidebar tab of
// the real GUI in several languages against local mocks (Claude/ChatGPT
// OAuth and usage from accountsMock, echo model), saving screenshots and
// reporting English leaks, raw keys, idle DOM churn and idle layout shifts.
// Opt-in (SUPERCLI_AUDIT146_SHOTS=<dir>); the permanent regression tests for
// what it found live in their own files.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
	"supercli/internal/system/browser"
	"supercli/internal/testbrowser"
)

// audit146Probe is evaluated on a rendered view: it lists visible strings
// that are English catalog values with a different translation in the
// active language, raw i18n keys, and then watches the view while idle for
// removed nodes (re-created rows) and moved boxes (layout jumps).
const audit146Probe = `(async(rootSel,idleMs)=>{
const root=document.querySelector(rootSel);if(!root)return {missing:true};
const lang=normalizeLanguage(ui.lang)||'en';const en=I18N.en,tr=I18N[lang]||{};
const byVal=new Map();for(const k in en){if(!byVal.has(en[k]))byVal.set(en[k],k);}
const vis=n=>{const e=n.parentElement;if(!e)return false;const r=e.getClientRects();if(!r.length)return false;const s=getComputedStyle(e);return s.visibility!=='hidden'&&s.display!=='none';};
const leaks=[],raw=[];const w=document.createTreeWalker(root,NodeFilter.SHOW_TEXT);let n;
const attrs=[];root.querySelectorAll('[title],[placeholder],[aria-label]').forEach(e=>{['title','placeholder','aria-label'].forEach(a=>{const v=e.getAttribute(a);if(v)attrs.push(v.trim());});});
const texts=[];while((n=w.nextNode())){if(!vis(n))continue;const s=n.textContent.trim();if(s)texts.push(s);}
for(const s of texts.concat(attrs)){
 if(/^[a-z]+\.[A-Za-z_]+(\.[A-Za-z0-9_]+)*$/.test(s)&&en[s]!==undefined)raw.push(s);
 if(lang!=='en'&&byVal.has(s)){const k=byVal.get(s);if(tr[k]&&tr[k]!==s&&/[a-z]{3}/.test(s))leaks.push(k+'='+s);}
}
const rects=()=>Array.from(root.querySelectorAll('*')).filter(e=>e.getClientRects().length).slice(0,600).map(e=>{const r=e.getBoundingClientRect();return [e,Math.round(r.top),Math.round(r.left),Math.round(r.height),Math.round(r.width)];});
const before=rects();let removed=0,removedWhat=[];
const mo=new MutationObserver(ms=>{for(const m of ms){for(const x of m.removedNodes){if(x.nodeType===1){removed++;if(removedWhat.length<6)removedWhat.push((x.className||x.tagName)+'');}}}});
mo.observe(root,{childList:true,subtree:true});
await new Promise(r=>setTimeout(r,idleMs));mo.disconnect();
const after=new Map(rects().map(x=>[x[0],x]));let moved=[];
for(const b of before){const a=after.get(b[0]);if(!a)continue;if(Math.abs(a[1]-b[1])>1||Math.abs(a[3]-b[3])>1){if(moved.length<6)moved.push((b[0].className||b[0].tagName)+' '+b[1]+'->'+a[1]+' h'+b[3]+'->'+a[3]);}}
return {leaks:[...new Set(leaks)],raw:[...new Set(raw)],removed,removedWhat,moved};
})`

type audit146ProbeResult struct {
	Missing     bool     `json:"missing"`
	Leaks       []string `json:"leaks"`
	Raw         []string `json:"raw"`
	Removed     int      `json:"removed"`
	RemovedWhat []string `json:"removedWhat"`
	Moved       []string `json:"moved"`
}

func TestAudit146Explore(t *testing.T) {
	dir := os.Getenv("SUPERCLI_AUDIT146_SHOTS")
	if dir == "" {
		t.Skip("set SUPERCLI_AUDIT146_SHOTS=<dir> to run the audit-146 explorer")
	}
	if codexauth.IsHeadless() {
		t.Skip("no desktop session for the ChatGPT OAuth flow")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	mock := newAccountsMock(t, "alice", "bob", "carol", "erin", "frank", "gina")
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
	width, height := 1280, 900
	if v := os.Getenv("SUPERCLI_AUDIT146_SIZE"); v != "" {
		fmt.Sscanf(v, "%dx%d", &width, &height)
	}
	b, err := testbrowser.Start(ctx, testbrowser.Options{Width: width, Height: height})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	page, err := b.NewPage(ctx, api.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = page.Screenshot(ctx)
	var ready bool
	for i := 0; i < 400 && !ready; i++ {
		_ = page.Eval(ctx, `typeof openPanel==='function'&&typeof sections==='object'&&!!sections.accounts&&typeof loadLanguage==='function'&&!!document.querySelector('#side-tabs button')`, &ready)
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatal("GUI did not start")
	}
	eval := func(expr string, out any) {
		t.Helper()
		if err := page.Eval(ctx, expr, out); err != nil {
			t.Fatalf("eval: %v\n%s", err, expr)
		}
	}
	shot := func(name string) {
		time.Sleep(250 * time.Millisecond)
		png, err := page.Screenshot(ctx)
		if err != nil {
			t.Logf("shot %s: %v", name, err)
			return
		}
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, name+".png"), png, 0o644)
	}
	waitJS := func(cond, why string) {
		t.Helper()
		var ok bool
		eval(`(async()=>{for(let i=0;i<600;i++){if(`+cond+`)return true;await new Promise(r=>setTimeout(r,50));}return false;})()`, &ok)
		if !ok {
			t.Fatalf("timeout: %s", why)
		}
	}
	rows := `document.querySelectorAll('#panel-content .claude-account-row, #panel-content .codex-account-row').length`
	addBtn := `document.querySelector('#panel-content .accounts-add-button')`
	// Three Claude and two ChatGPT accounts through the mock sign-in.
	eval(`openPanel('accounts')`, nil)
	waitJS(addBtn, "accounts tab")
	for i := 1; i <= 3; i++ {
		waitJS(addBtn+`&&!`+addBtn+`.disabled&&`+rows+`===`+fmt.Sprint(i-1), "add button ready")
		eval(addBtn+`.click()`, nil)
		followOpenedURL(t, openLog, i)
	}
	waitJS(rows+`===3`, "three claude accounts")
	eval(`document.querySelectorAll('#panel-content .accounts-tabs [role="tab"]')[1].click()`, nil)
	waitJS(`document.querySelector('#panel-content .codex-accounts')&&`+addBtn, "chatgpt tab")
	for i := 4; i <= 5; i++ {
		waitJS(addBtn+`&&!`+addBtn+`.disabled`, "add button ready")
		eval(addBtn+`.click()`, nil)
		followOpenedURL(t, openLog, i)
		waitJS(`Array.from(document.querySelectorAll('#panel-content .codex-account-row')).filter(r=>r.getAttribute('data-rotation')==='rotation').length===`+fmt.Sprint(i-3), "chatgpt signed in")
	}
	markClaudeReauth(t, srv.eng.dataDir, "account-3")
	eval(`closePanel()`, nil)
	// A short conversation so stats, sessions and usage have data.
	eval(`(async()=>{const p=document.querySelector('#prompt');p.value='hello audit';p.dispatchEvent(new Event('input',{bubbles:true}));document.querySelector('#send-btn').click();return true;})()`, nil)
	time.Sleep(2 * time.Second)

	langs := []string{"pl", "en", "de", "ru"}
	if v := os.Getenv("SUPERCLI_AUDIT146_LANGS"); v != "" {
		langs = strings.Split(v, ",")
	}
	var sectionsList []string
	eval(`Array.from(document.querySelectorAll('#panel-nav button[data-sec]')).map(b=>b.dataset.sec)`, &sectionsList)
	report := &strings.Builder{}
	probe := func(name, root string, idle int) {
		var res audit146ProbeResult
		eval(audit146Probe+`(`+jsString(root)+`,`+fmt.Sprint(idle)+`)`, &res)
		if res.Missing || len(res.Leaks) > 0 || len(res.Raw) > 0 || res.Removed > 0 || len(res.Moved) > 0 {
			fmt.Fprintf(report, "%s: missing=%v leaks=%v raw=%v removed=%d %v moved=%v\n", name, res.Missing, res.Leaks, res.Raw, res.Removed, res.RemovedWhat, res.Moved)
		}
	}
	for _, lang := range langs {
		eval(`(async()=>{ui.lang=`+jsString(lang)+`;await loadLanguage(ui.lang);applyUI();if(typeof saveUI==='function')saveUI();return true;})()`, nil)
		time.Sleep(300 * time.Millisecond)
		eval(`closePanel()`, nil)
		shot(lang + "-00-main")
		probe(lang+"/main", "#shell", 1500)
		var tabs []string
		eval(`Array.from(document.querySelectorAll('#side-tabs button[data-tab]')).map(b=>b.dataset.tab)`, &tabs)
		eval(`(()=>{const s=document.querySelector('#shell');if(s.classList.contains('sidebar-hidden'))document.querySelector('#toggle-sidebar').click();return true;})()`, nil)
		for _, tab := range tabs {
			eval(`document.querySelector('#side-tabs button[data-tab=`+jsString(tab)+`]').click()`, nil)
			time.Sleep(700 * time.Millisecond)
			shot(lang + "-01-side-" + tab)
			probe(lang+"/side-"+tab, "#sidebar", 2500)
		}
		for i, sec := range sectionsList {
			eval(`openPanel(`+jsString(sec)+`)`, nil)
			if sec == "accounts" {
				time.Sleep(800 * time.Millisecond)
				eval(`(()=>{const t=document.querySelectorAll('#panel-content .accounts-tabs [role="tab"]');if(t[0])t[0].click();return true;})()`, nil)
			}
			time.Sleep(1500 * time.Millisecond)
			shot(fmt.Sprintf("%s-%02d-%s", lang, 10+i, sec))
			probe(lang+"/"+sec, "#panel-content", 3000)
			if sec == "accounts" {
				eval(`document.querySelectorAll('#panel-content .accounts-tabs [role="tab"]')[1].click()`, nil)
				time.Sleep(1500 * time.Millisecond)
				shot(fmt.Sprintf("%s-%02d-%s-chatgpt", lang, 10+i, sec))
				probe(lang+"/accounts-chatgpt", "#panel-content", 3000)
			}
			if sec == "settings" {
				eval(`(()=>{const c=document.querySelector('#panel-content');c.scrollTop=c.scrollHeight;return true;})()`, nil)
				shot(fmt.Sprintf("%s-%02d-%s-bottom", lang, 10+i, sec))
			}
		}
		eval(`closePanel()`, nil)
	}
	_ = os.WriteFile(filepath.Join(dir, "probe-report.txt"), []byte(report.String()), 0o644)
	t.Logf("probe report:\n%s", report.String())
}
