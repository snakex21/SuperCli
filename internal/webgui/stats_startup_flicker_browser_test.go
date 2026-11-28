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
