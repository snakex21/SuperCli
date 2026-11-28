package webgui

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"supercli/internal/testbrowser"
)

// User report: the STATYSTYKI panel kept jumping (normal, smaller, normal).
// Over 10 refresh cycles with delayed, out-of-order, incomplete, stale and
// failing stats responses, no usage block disappears, the usage block never
// gets shorter and bars never go back to an older snapshot.
func TestStatsPanelDoesNotFlickerNativeBrowser(t *testing.T) {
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
		_ = page.Eval(ctx, `typeof renderStats==='function'&&!!document.getElementById('stats-block')`, &ready)
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatal("GUI did not start")
	}
	var failure string
	script := `(async()=>{try{
function check(ok,why){if(!ok)throw Error(why);}
var sleep=ms=>new Promise(r=>setTimeout(r,ms));
await sleep(2000); // the startup renders are done
ui.sidebarHidden=false;
activeSessionID='flicker-session';
var base=Date.now(), realJ=j, cycle=0;
function account(remaining, capturedOffset, withChatGPT){
  var future=new Date(base+86400000).toISOString(), out=[{provider:'Claude',provider_type:'claude',captured_at:new Date(base).toISOString(),
    windows:[{id:'five_hour',window_seconds:18000,used_percent:30,remaining_percent:70,resets_at:future}]}];
  if(withChatGPT)out.push({provider:'ChatGPT',provider_type:'codex',account:'main',reset_credits:2,captured_at:new Date(base+capturedOffset).toISOString(),
    windows:[{id:'primary',window_seconds:18000,used_percent:100-remaining,remaining_percent:remaining,resets_at:future},
             {id:'secondary',window_seconds:604800,used_percent:40,remaining_percent:60,resets_at:future}]});
  return out;
}
window.j=async function(url,opts){
  if(String(url).indexOf('/api/stats')===0){
    var c=cycle, kind=c%4;
    await sleep(Math.floor(Math.random()*120));
    if(c===5)throw Error('database busy');
    var usage=kind===1?account(0,0,false):kind===2?account(99,-3600000,true):account(50-c,c*1000,true);
    return {session:{provider:'claude',provider_type:'claude',model:'claude-opus'},provider_types_used:kind===1?['claude']:['claude','codex'],
      cost:{state:'estimated',amount:1+c,currency:'USD',calls:10+c},subscription_usage:usage,tokens:{total:1000+c}};
  }
  if(String(url).indexOf('/api/config')===0){await sleep(Math.floor(Math.random()*80));return {knobs:[]};}
  return realJ(url,opts);
};
var box=document.getElementById('stats-block'), lastHeight=0;
for(cycle=0;cycle<10;cycle++){
  // Two refreshes racing (a turn end and the periodic one).
  var a=renderStats(), b=renderStats();
  await Promise.all([a,b]);
  await sleep(30);
  var cost=box.querySelector('[data-patch-key="side-cost"]');
  check(cost,'cycle '+cycle+': usage block gone');
  var text=cost.textContent;
  check(/Claude/.test(text)&&/ChatGPT/.test(text),'cycle '+cycle+': a plan block disappeared: '+text.slice(0,200));
  check(cost.querySelector('.reset-credit-use'),'cycle '+cycle+': reset row disappeared');
  check(!/99\s*%/.test(text),'cycle '+cycle+': bar went back to an older snapshot');
  var h=cost.getBoundingClientRect().height;
  check(h+0.5>=lastHeight,'cycle '+cycle+': usage block shrank '+lastHeight+' -> '+h);
  lastHeight=h;
}
window.j=realJ;
return '';}catch(e){return e.message;}})()`
	if err := page.Eval(ctx, script, &failure); err != nil {
		t.Fatal(err)
	}
	if failure != "" {
		t.Fatal(failure)
	}
}
