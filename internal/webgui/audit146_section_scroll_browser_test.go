package webgui

import (
	"strings"
	"testing"
)

// audit-146 R3: once, a control-panel section opened at the previous
// section's scroll offset. Cause: showSection never reset scrollTop; it relied
// on the short "loading" note clamping it, which only happens when a layout
// runs before the content arrives. A render that completes without one (cached
// data, microtask-only awaits) kept the old offset. This stress test opens
// every section many times with random server delays (seeded, so a failure
// repeats), from a scrolled-down previous section, sometimes switching again
// before the previous one finished, and checks each settles at the top. It
// also checks a render with no layout in between (the root cause) and that a
// language-switch redraw keeps the reader's place.
func TestAudit146SectionsOpenAtTheTopUnderRandomDelays(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	var got struct {
		Opens    int
		Bad      []string
		Sync     int
		Kept     int
		KeptWant int
	}
	app.eval(`(async()=>{const sleep=ms=>new Promise(r=>setTimeout(r,ms));
 let seed=146;const rnd=()=>{seed=(seed*1103515245+12345)%2147483648;return seed/2147483648;};
 const realJ=j;let pending=0;
 j=async(url,opts)=>{pending++;try{await sleep(Math.floor(rnd()*160));return await realJ(url,opts);}finally{pending--;}};
 const settled=async()=>{for(let i=0;i<300;i++){await sleep(40);if(pending===0&&!panelContent.querySelector(':scope > .note:only-child'))break;}
  await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));await sleep(250);};
 const secs=[...document.querySelectorAll('#panel-nav button[data-sec]')].map(b=>b.dataset.sec);
 const out={Opens:0,Bad:[]};
 try{
  openPanel(secs[0]);await settled();
  for(let round=0;round<5;round++){
   for(const sec of secs){
    // The previous section scrolled to its end (or as far as it goes).
    panelContent.scrollTop=panelContent.scrollHeight;
    if(rnd()<0.3){const other=secs[Math.floor(rnd()*secs.length)];openPanel(other);await sleep(Math.floor(rnd()*60));}
    openPanel(sec);out.Opens++;await settled();
    if(currentSection!==sec)out.Bad.push(sec+': current '+currentSection);
    else if(panelContent.scrollTop!==0)out.Bad.push(sec+' (round '+round+'): scrollTop '+panelContent.scrollTop);
   }
  }
  // The root cause: content that arrives with no layout in between.
  let long='';for(let i=0;i<200;i++)long+='<div class="note">row '+i+'</div>';
  sections.__auditSync=async function(){await Promise.resolve();panelContent.innerHTML=long;};
  sections.__auditLong=function(){panelContent.innerHTML=long;};
  showSection('__auditLong');await settled();panelContent.scrollTop=2000;
  showSection('__auditSync');await settled();out.Sync=panelContent.scrollTop;
  // A redraw in place (language switch) keeps the reader's place.
  panelContent.scrollTop=1500;out.KeptWant=panelContent.scrollTop;
  refreshOpenPanelSection();await settled();out.Kept=panelContent.scrollTop;
 }finally{j=realJ;delete sections.__auditSync;delete sections.__auditLong;closePanel();}
 return out;})()`, &got)
	if got.Opens < 50 {
		t.Fatalf("only %d section opens ran", got.Opens)
	}
	if len(got.Bad) > 0 {
		t.Errorf("%d of %d opens did not settle at the top: %s", len(got.Bad), got.Opens, strings.Join(got.Bad, "; "))
	}
	if got.Sync != 0 {
		t.Errorf("a section rendered without a layout in between opened at scrollTop %d, want 0", got.Sync)
	}
	if got.KeptWant == 0 || got.Kept != got.KeptWant {
		t.Errorf("a redraw in place moved the reader from %d to %d", got.KeptWant, got.Kept)
	}
}
