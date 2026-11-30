package webgui

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/storage/session"
	"supercli/internal/testbrowser"
)

// User report: at startup the STATYSTYKI panel appeared, went blank while
// the conversation loaded, then appeared again. Recorded every frame from
// page load to settled, on a cold start (no cache) and a warm start (cached
// snapshot): the panel never goes visible -> hidden -> visible, its height
// never drops to 0 after the first paint, and a warm start paints the
// cached blocks at once.
func TestStatsPanelStartupHasNoBlankPhaseNativeBrowser(t *testing.T) {
	// Own engine, server and browser: runs alongside the other browser tests.
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	srv := newTestServer(t, false)
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create(srv.eng.Home(), "fixture", "startup stats")
	if err != nil {
		t.Fatal(err)
	}
	w := session.NewWriter(store, sess.ID)
	_ = w.AppendMessage(context.Background(), llm.Message{Role: llm.RoleUser, Content: "turn 0"})
	_ = w.AppendMessage(context.Background(), llm.Message{Role: llm.RoleAssistant, Content: "answer 0"})
	api := httptest.NewServer(srv.Handler())
	defer api.Close()
	browser, err := testbrowser.Start(ctx, testbrowser.Options{Width: 1280, Height: 900})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	page, err := browser.NewPage(ctx, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	// Frame recorder: visibility and height of the stats panel, and whether
	// it already shows the usage/cost block.
	recorder := `(function(){window.__statsFrames=[];var start=performance.now();
function tick(){var b=document.getElementById('stats-block');
 if(b){var r=b.getBoundingClientRect(),cs=getComputedStyle(b);
  window.__statsFrames.push({t:Math.round(performance.now()-start),vis:cs.display!=='none'&&cs.visibility!=='hidden'&&r.height>0,h:Math.round(r.height),cost:!!b.querySelector('[data-patch-key="side-cost"]'),rows:b.children.length,s:b.dataset.statsSession||''});}
 if(performance.now()-start<6000)setTimeout(tick,8);}
tick();})();`
	if err := page.AddInitScript(ctx, recorder); err != nil {
		t.Fatal(err)
	}
	type frame struct {
		T    int    `json:"t"`
		Vis  bool   `json:"vis"`
		H    int    `json:"h"`
		Cost bool   `json:"cost"`
		Rows int    `json:"rows"`
		S    string `json:"s"`
	}
	load := func(name string, prep string) []frame {
		t.Helper()
		if err := page.Navigate(ctx, api.URL+"/"); err != nil {
			t.Fatal(err)
		}
		var ok bool
		for i := 0; i < 200 && !ok; i++ {
			_ = page.Eval(ctx, `typeof resumeSession==='function'&&!!document.getElementById('stats-block')`, &ok)
			time.Sleep(20 * time.Millisecond)
		}
		if prep != "" {
			var ignored any
			_ = page.Eval(ctx, prep, &ignored)
		}
		// Open the conversation the way startup does, then let it settle.
		var frames []frame
		if err := page.Eval(ctx, `(async()=>{ui.sidebarHidden=false;applyUI();await resumeSession(`+jsString(sess.ID)+`);
await new Promise(r=>setTimeout(r,2500));return window.__statsFrames;})()`, &frames); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(frames) < 5 {
			t.Fatalf("%s: only %d frames recorded", name, len(frames))
		}
		return frames
	}
	check := func(name string, frames []frame, warm bool) {
		t.Helper()
		seenVisible, hidden := false, false
		for i, f := range frames {
			if f.Vis {
				if hidden {
					t.Fatalf("%s: panel visible -> hidden -> visible at frame %d (%dms): %+v", name, i, f.T, frames[max(0, i-3):i+1])
				}
				seenVisible = true
			} else if seenVisible {
				hidden = true
			}
			if seenVisible && f.H == 0 {
				t.Fatalf("%s: height dropped to 0 at %dms", name, f.T)
			}
		}
		if warm {
			// The first frame showing this conversation already has the
			// cached blocks: as many as when it settled.
			last := frames[len(frames)-1]
			for _, f := range frames {
				if f.S == sess.ID {
					if f.Rows < last.Rows || f.Cost != last.Cost {
						t.Fatalf("%s: first paint of the conversation lacks the cached blocks: first %+v settled %+v", name, f, last)
					}
					break
				}
			}
		}
	}
	// Cold start: no cache.
	cold := load("cold start", `try{localStorage.removeItem('supercli.statsCache.v1')}catch(e){}`)
	check("cold start", cold, false)
	// Warm start: the previous load cached this conversation's snapshot.
	warm := load("warm start", "")
	check("warm start", warm, true)
}

// Regression (user report after 8c812552): the panel stayed on its skeleton
// ("Bieżący kontekst: — / —", no usage, no cost). Renders started every
// second during a turn superseded each other while /api/stats took longer,
// so no render ever applied its data. Fresh data now always fills the panel:
// cold start, a warm start with an EMPTY cached snapshot, a warm start with
// an OLD cached snapshot, and renders that keep superseding each other.
func TestStatsPanelAlwaysFillsWithFreshDataNativeBrowser(t *testing.T) {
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
await sleep(1500);
ui.sidebarHidden=false;applyUI();
var realJ=j, delay=50, fresh=0;
function stats(tokens){return {session:{provider:'claude',provider_type:'claude',model:'claude-opus'},tokens:{total:tokens,input:tokens},
  context:{window:1000000,estimated_used:13500,percent:1,has_snapshot:true},cost:{state:'estimated',amount:1.04,currency:'PLN',calls:12},subscription_usage:[]};}
window.j=async function(url,opts){
  if(String(url).indexOf('/api/stats')===0){fresh++;await sleep(delay);return stats(96900);}
  if(String(url).indexOf('/api/config')===0)return {knobs:[]};
  return realJ(url,opts);
};
var box=document.getElementById('stats-block');
function filled(){return /96[\s,.]?9/.test(box.textContent)&&!!box.querySelector('[data-patch-key="side-cost"]');}
async function open(session,cached){
  statsCacheMem={sessions:{},order:[],height:0};
  if(cached!==undefined){statsCacheMem.sessions[session]=cached;statsCacheMem.order=[session];}
  activeSessionID=session;box.dataset.statsSession='other';
  await renderStats();await sleep(200);
}
// Cold start.
await open('cold');check(filled(),'cold start did not fill: '+box.textContent.slice(0,200));
// Warm start with an empty cached snapshot.
await open('empty',{});check(filled(),'empty cache blocked fresh data: '+box.textContent.slice(0,200));
// Warm start with an old cached snapshot (other numbers).
await open('old',stats(12345));check(filled()&&!/12[\s,.]?3/.test(box.textContent),'old cache not replaced: '+box.textContent.slice(0,200));
// Renders every 300 ms while each stats request takes 1 s.
delay=1000;activeSessionID='busy';box.dataset.statsSession='other';statsCacheMem={sessions:{},order:[],height:0};
// Checked while renders keep coming (a long turn never stops them).
var filledDuring=false;for(var i=0;i<12;i++){renderStats();await sleep(300);if(i>5&&filled())filledDuring=true;}
check(filledDuring,'superseding renders kept the skeleton: '+box.textContent.slice(0,200));
window.j=realJ;
return '';}catch(e){return e.message;}})()`
	if err := page.Eval(ctx, script, &failure); err != nil {
		t.Fatal(err)
	}
	if failure != "" {
		t.Fatal(failure)
	}
}
