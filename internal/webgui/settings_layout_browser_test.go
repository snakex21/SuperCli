package webgui

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"supercli/internal/testbrowser"
)

// User screenshots: in Tryby a reasoning-effort select took the whole row
// and its label ran down the page one letter per line; the banked-reset
// button was glued to its text. Every settings label stays wider than tall
// and no control is wider than its row, at several window widths; the reset
// row keeps a gap and the Accounts panel shows it too.
func TestSettingsRowsAndResetRowLayoutNativeBrowser(t *testing.T) {
	// Own engine, server and browser: runs alongside the other browser tests.
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	srv := newTestServer(t, false)
	api := httptest.NewServer(srv.Handler())
	defer api.Close()
	browser, err := testbrowser.Start(ctx, testbrowser.Options{Width: 1280, Height: 900})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	page, err := browser.NewPage(ctx, api.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	var ready bool
	for i := 0; i < 200 && !ready; i++ {
		_ = page.Eval(ctx, `typeof openPanel==='function'&&typeof sections==='object'&&typeof renderResetCredits==='function'`, &ready)
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatal("GUI did not start")
	}
	run := func(name, body string) {
		t.Helper()
		var failure string
		script := `(async()=>{try{
function check(ok,why){if(!ok)throw Error(why);}
var sleep=ms=>new Promise(r=>setTimeout(r,ms));
` + body + `
return '';}catch(e){return e.message;}})()`
		if err := page.Eval(ctx, script, &failure); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if failure != "" {
			t.Fatalf("%s: %s", name, failure)
		}
	}
	for _, width := range []int{1280, 900, 560} {
		if err := page.SetViewport(ctx, width, 900); err != nil {
			t.Fatal(err)
		}
		for _, section := range []string{"modes", "settings"} {
			run(fmt.Sprintf("%s at %d px", section, width), `
openPanel(`+fmt.Sprintf("%q", section)+`);
var rows=[];for(var i=0;i<200&&rows.length<5;i++){await sleep(25);rows=Array.from(document.querySelectorAll('.knob-row'));}
check(rows.length>=5,'no settings rows');
await sleep(50);
var keys=['task_reasoning_effort','advisor_reasoning_effort','review_reasoning_effort'];
rows.forEach(function(row){
  var name=row.querySelector('.k-name');if(!name)return;
  var r=name.getBoundingClientRect(),rr=row.getBoundingClientRect();
  if(r.width===0&&r.height===0)return; // collapsed group
  check(r.width>r.height,'vertical label: '+name.textContent.slice(0,50)+' '+Math.round(r.width)+'x'+Math.round(r.height));
  row.querySelectorAll('select,input,.seg').forEach(function(c){
    var cr=c.getBoundingClientRect();
    check(cr.width<=rr.width+1,'control wider than its row: '+name.textContent.slice(0,40));
    if(c.tagName==='SELECT')check(cr.width<rr.width*0.9||rr.width<500,'select takes the whole row: '+name.textContent.slice(0,40));
  });
});
`)
		}
	}
	// Visual QA: side tabs never clip, stats pickers never cut their value,
	// the About diagnostics never overflow, at 1280, 900 and 560 px.
	for _, width := range []int{1280, 900, 560} {
		if err := page.SetViewport(ctx, width, 900); err != nil {
			t.Fatal(err)
		}
		run(fmt.Sprintf("side tabs and pickers at %d px", width), `
if(document.querySelector('.overlay:not([hidden])')&&typeof closePanel==='function')closePanel();
ui.sidebarHidden=false;if(typeof applyUI==='function')applyUI();
await sleep(100);
var nav=document.getElementById('side-tabs');
var tabs=Array.from(nav.querySelectorAll('button')).filter(b=>b.offsetParent!==null);
if(tabs.length){
  var nr=nav.getBoundingClientRect();
  tabs.forEach(function(b){var r=b.getBoundingClientRect();
    check(b.scrollWidth<=b.clientWidth+1,'tab clipped: '+b.textContent);
    check(r.left>=nr.left-1&&r.right<=nr.right+1,'tab outside the strip: '+b.textContent+' '+JSON.stringify([r.left,r.right,nr.left,nr.right]));});
}
renderStats();await sleep(600);
document.querySelectorAll('#stats-block .orch-btn').forEach(function(b){
  if(b.offsetParent===null)return;
  check(b.scrollWidth<=b.clientWidth+1,'picker value cut: '+b.textContent);
});
openPanel('about');
for(var i=0;i<100&&!document.querySelector('.doctor-row');i++)await sleep(50);
var content=document.getElementById('panel-content');
if(content)check(content.scrollWidth<=content.clientWidth+1,'About overflows horizontally: '+content.scrollWidth+' > '+content.clientWidth);
document.querySelectorAll('.doctor-row .note').forEach(function(n){
  var r=n.getBoundingClientRect();
  if(n.textContent)check(r.width>0&&r.right<=content.getBoundingClientRect().right+1,'diagnostic value hidden: '+n.textContent.slice(0,40));
});
if(typeof closePanel==='function')closePanel();
`)
	}
	// User feedback: the Orchestrator/Modes controls form one right-aligned
	// column and every value stays on one line, at panel widths 320-480 px.
	if err := page.SetViewport(ctx, 1600, 900); err != nil {
		t.Fatal(err)
	}
	for _, panel := range []int{320, 380, 480} {
		run(fmt.Sprintf("stats controls at a %d px panel", panel), `
if(document.querySelector('.overlay:not([hidden])')&&typeof closePanel==='function')closePanel();
ui.sidebarHidden=false;applyUI();
var sb=document.getElementById('sidebar');sb.style.width='`+fmt.Sprint(panel)+`px';sb.style.flex='none';
renderStats();await sleep(700);
var box=document.getElementById('stats-block');
var controls=[];
box.querySelectorAll('.stat-row').forEach(function(row){
  var c=row.querySelector(':scope > .orch-pick, :scope > .seg');
  if(c&&c.offsetParent!==null)controls.push([row,c]);
});
check(controls.length>=3,'too few controls: '+controls.length);
var rights=controls.map(function(p){return Math.round(p[1].getBoundingClientRect().right);});
var maxR=Math.max.apply(null,rights),minR=Math.min.apply(null,rights);
check(maxR-minR<=2,'controls not aligned to one right edge: '+JSON.stringify(rights));
var lefts=controls.map(function(p){return Math.round(p[1].getBoundingClientRect().left);});
check(Math.max.apply(null,lefts)-Math.min.apply(null,lefts)<=2,'controls differ in width: '+JSON.stringify(lefts));
box.querySelectorAll('.orch-btn').forEach(function(b){
  if(b.offsetParent===null)return;
  var lh=parseFloat(getComputedStyle(b).lineHeight)||14;
  check(b.getBoundingClientRect().height<=lh*1.8+8,'value wraps: '+b.textContent+' '+b.getBoundingClientRect().height);
  check(b.scrollWidth<=b.clientWidth+1,'value cut: '+b.textContent);
});
box.querySelectorAll('.stat-row > span:first-child').forEach(function(l){
  var r=l.getBoundingClientRect();if(r.width&&r.height)check(r.width>r.height,'vertical label: '+l.textContent);
});
sb.style.width='';sb.style.flex='';
`)
	}
	if err := page.SetViewport(ctx, 1280, 900); err != nil {
		t.Fatal(err)
	}
	run("claude conversation with codex workers", `
var future=new Date(Date.now()+86400000).toISOString();
var stats=normalizeStats({session:{provider_type:'claude'},cost:{state:'estimated',amount:1.5,currency:'USD',calls:3},provider_types_used:['claude','codex'],
  subscription_usage:[{provider:'Claude',provider_type:'claude',windows:[{id:'five_hour',window_seconds:18000,used_percent:20,remaining_percent:80,resets_at:future}]},
    {provider:'ChatGPT',provider_type:'codex',account:'main',reset_credits:2,windows:[{id:'secondary',window_seconds:604800,used_percent:93,remaining_percent:7,resets_at:future}]}]});
var box=document.createElement('div');document.body.appendChild(box);
appendSidebarCost(box,stats.cost,[stats.session.providerType].concat(stats.providerTypesUsed));
check(/ChatGPT/.test(box.textContent),'no ChatGPT plan bars: '+box.textContent);
check(/Claude/.test(box.textContent),'no Claude bar');
check(box.querySelector('.reset-credit-use'),'no reset row for the ChatGPT account');
box.remove();
`)

	run("reset row", `
var future=new Date(Date.now()+86400000).toISOString();
[300,180].forEach(function(w){
  var box=document.createElement('div');box.style.width=w+'px';document.body.appendChild(box);
  var row=renderResetCredits({account:'a',reset_credits:2,windows:[{window_seconds:604800,remaining_percent:7,resets_at:future}]});
  box.appendChild(row);
  var text=row.querySelector('.reset-credits-text').getBoundingClientRect(),btn=row.querySelector('.reset-credit-use').getBoundingClientRect();
  check(!btn.disabled,'button disabled under 80%');
  var gap=btn.top>=text.bottom-1?99:btn.left-text.right;
  check(gap>=6,'button glued to the text at '+w+'px: gap '+gap);
  check(btn.right<=box.getBoundingClientRect().right+1,'button overflows at '+w+'px');
  box.remove();
});
// Accounts panel: the same row per Codex account, separate from paid credits.
var dash=renderCodexUsageDashboard({accounts:[{label:'main',logged_in:true,usage:{plan_type:'plus',reset_credits:2,credits:{balance:'0'},
  rate_limits:[{id:'codex',primary:{window_seconds:18000,used_percent:40,remaining_percent:60,resets_at:Math.floor(Date.now()/1000)+3600},
  secondary:{window_seconds:604800,used_percent:93,remaining_percent:7,resets_at:Math.floor(Date.now()/1000)+86400}}]}}]});
document.body.appendChild(dash);
check(dash.querySelector('.reset-credit-use'),'no reset button in the Accounts panel');
check(dash.querySelectorAll('.codex-usage-window').length===2,'5-hour window not shown');
check(/\(/.test(Array.from(dash.querySelectorAll('.codex-usage-meta')).map(n=>n.textContent).join('|')),'paid credits not labelled');
dash.remove();
`)
}
