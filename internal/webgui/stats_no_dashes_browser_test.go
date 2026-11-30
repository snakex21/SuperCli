package webgui

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"supercli/internal/testbrowser"
)

// The user's rule: once a statistics row shows a real value for a
// conversation, it is only ever replaced by another real value. Every frame
// for 30 s records every row while turns start and end, stats responses
// arrive slowly, out of order, partial, with turn-start zeros or fail, the
// model changes and the user switches conversation and back. No row may go
// from a real value to "—" or empty within the same conversation.
func TestStatsRowsNeverFallBackToDashesNativeBrowser(t *testing.T) {
	// Own engine, server and browser: runs alongside the other browser tests.
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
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
	if _, err := page.Screenshot(ctx); err != nil { // activate the target for rAF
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
var sleep=ms=>new Promise(r=>setTimeout(r,ms));
await sleep(1200);
ui.sidebarHidden=false;applyUI();
var realJ=j, box=document.getElementById('stats-block');
var t0=performance.now(), calls=0;
function full(sess,k){var big=sess==='A'?96900:51200;return {
  session:{provider:'anthropic',provider_type:'claude',model:'claude-opus-5-5'},
  tokens:{total:big+k*10,input:big,output:k*10},daily_tokens:204700000+k,
  context:{window:1000000,estimated_used:13500+k,percent:1,has_snapshot:true},
  active_context:{provider:'anthropic',model:'claude-opus-5-5',window:1000000,window_source:'model'},
  generation_speed:{scope:'session',tokens_per_second:226.2,samples:3,stream_ms:900,output_tokens:2000},
  cost:{state:'estimated',amount:1.04,currency:'PLN',calls:12},subscription_usage:[]};}
function variant(sess,k){
  var r=full(sess,k), kind=k%6;
  if(kind===1){r.context={window:1000000,estimated_used:0,has_snapshot:false};r.tokens={total:0};r.generation_speed={};} // turn start
  if(kind===2){delete r.context;delete r.tokens;delete r.generation_speed;} // partial
  if(kind===3){r.cost={};r.active_context={provider:'anthropic',model:'claude-opus-5-5',window:0,window_source:''};}
  return r;
}
window.j=async function(url,opts){
  if(String(url).indexOf('/api/stats')===0){
    var k=++calls, sess=activeSessionID;
    await sleep(50+((k*37)%9)*160); // slow and out of order
    if(k%7===0)throw Error('database busy');
    return variant(sess,k);
  }
  if(String(url).indexOf('/api/config')===0)return {knobs:[]};
  return realJ(url,opts);
};
// Recorder: every row, every frame.
var frames=[], recording=true;
function snap(){
  var s=box.dataset.statsSession||'', rows={};
  box.querySelectorAll('.stat-row').forEach(function(r){var l=r.firstChild&&r.firstChild.textContent,v=r.querySelector('.v');if(l&&v)rows[l]=v.textContent.trim();});
  box.querySelectorAll('.stats-note').forEach(function(n){var txt=n.textContent.trim(),i=txt.indexOf(':');if(i>0){var key=/kontekst|context/i.test(txt.slice(0,i))&&!n.classList.contains('stats-active-context')?'ctx':txt.slice(0,i);rows[key]=txt.slice(i+1).trim();}});
  frames.push({t:Math.round(performance.now()-t0),s:s,rows:rows});
}
(function loop(){if(!recording)return;snap();requestAnimationFrame(loop);})();
var tick=setInterval(function(){if(recording)snap();},16);
// The user's 30 s.
activeSessionID='A';box.dataset.statsSession='x';
var model0=activeModelID;
for(var step=0;step<75;step++){
  var ms=step*400;
  if(step===25)activeSessionID='B';
  if(step===38)activeSessionID='A';
  if(step===50)activeModelID='other-model';
  if(step===56)activeModelID=model0;
  if(step%10===3){lastTurn=null;}                  // a turn starts
  if(step%10===8){lastTurn={ev:{model:'claude-opus-5-5',tok_in:50000,tok_cached:43000,tok_out:3000,tools:9},sessionID:activeSessionID};} // and ends
  renderStats();
  await sleep(400);
}
await sleep(2000);recording=false;clearInterval(tick);window.j=realJ;
// No real value ever turns into a placeholder within one conversation.
function placeholder(v){v=String(v||'').trim();return !v||v==='—'||/(^|[:·/]\s*)—(\s*[/·]|\s*$)/.test(v);}
var last=Object.create(null), problems=[];
frames.forEach(function(f){
  if(!f.s||f.s==='x'||f.s==='__boot__')return;
  var seen=last[f.s]||(last[f.s]=Object.create(null));
  Object.keys(seen).forEach(function(k){
    if(!(k in f.rows))return;
    if(placeholder(f.rows[k])&&!placeholder(seen[k]))problems.push(f.t+'ms '+f.s+' "'+k+'": '+seen[k]+' -> '+f.rows[k]);
  });
  Object.keys(f.rows).forEach(function(k){if(!placeholder(f.rows[k]))seen[k]=f.rows[k];});
});
if(frames.length<300)return 'only '+frames.length+' frames recorded';
if(problems.length)return problems.length+' real values fell back to dashes, e.g.\n'+problems.slice(0,8).join('\n');
return '';}catch(e){return 'error: '+e.message;}})()`
	if err := page.Eval(ctx, script, &failure); err != nil {
		t.Fatal(err)
	}
	if failure != "" {
		t.Fatal(failure)
	}
}
