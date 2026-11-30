package webgui

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/storage/session"
	"supercli/internal/testbrowser"
)

// User report: entering the app, the statistics panel appeared, then showed
// "—", then the values again. The real startup path, recorded on every
// frame from navigation start (before any app script): the early-painted
// panel, app init, session restore and the first stats response. With a
// warm cache and a large conversation reopened as the last one, no stat row
// that showed a value may show "—" afterwards.
func TestStatsBootNeverShowsDashesNativeBrowser(t *testing.T) {
	// Own engine, server and browser: runs alongside the other browser tests.
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	srv := newTestServer(t, false)
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create(srv.eng.Home(), "claude-opus-5-5", "minecraft-sized")
	if err != nil {
		t.Fatal(err)
	}
	w := session.NewWriter(store, sess.ID)
	for i := 0; i < 400; i++ {
		_ = w.AppendMessage(context.Background(), llm.Message{Role: llm.RoleUser, Content: fmt.Sprintf("turn %d %s", i, strings.Repeat("treść ", 30))})
		_ = w.AppendMessage(context.Background(), llm.Message{Role: llm.RoleAssistant, Content: fmt.Sprintf("answer %d %s", i, strings.Repeat("odpowiedź ", 60))})
	}
	for i := 0; i < 50; i++ {
		_ = store.AppendUsage(context.Background(), session.UsageRecord{SessionID: sess.ID, Provider: "anthropic", ProviderType: "claude",
			Model: "claude-opus-5-5", Input: 50000, Output: 3000, CachedInput: 43000, HasCachedInput: true, ContextWindow: 1000000,
			ContextSystem: 4000, ContextUser: 6000, ContextAssistant: 2500, ContextTool: 1000, ContextEstimateKnown: true,
			Source: "main", CreatedAt: time.Now(), DurationMS: 4000, HasTiming: true})
	}
	api := httptest.NewServer(srv.Handler())
	defer api.Close()
	browser, err := testbrowser.Start(ctx, testbrowser.Options{Width: 1400, Height: 900})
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
	var ok bool
	for i := 0; i < 200 && !ok; i++ {
		_ = page.Eval(ctx, `typeof resumeSession==='function'&&typeof saveUI==='function'`, &ok)
		time.Sleep(25 * time.Millisecond)
	}
	// First visit: reopen the last conversation on start, show the panel,
	// open the conversation and let its statistics arrive (warms the cache).
	var ignored any
	if err := page.Eval(ctx, `(async()=>{ui.resumeLastSession=true;ui.sidebarHidden=false;applyUI();saveUI();
await resumeSession(`+jsString(sess.ID)+`);await new Promise(r=>setTimeout(r,2500));return 1;})()`, &ignored); err != nil {
		t.Fatal(err)
	}
	// The real desktop window (WebView2) closes without a pagehide, so the
	// page cache is never written: every start is a cold localStorage.
	recorder := `(function(){try{localStorage.removeItem('supercli.statsCache.v1');localStorage.removeItem('supercli.statsHTML.v1');}catch(e){}
window.__frames=[];var t0=performance.now();
function snap(){var b=document.getElementById('stats-block');if(!b)return;var rows={};
 b.querySelectorAll('.stat-row').forEach(function(r){var l=r.firstChild&&r.firstChild.textContent,v=r.querySelector('.v');if(l&&v)rows[l]=v.textContent.trim();});
 b.querySelectorAll('.stats-note').forEach(function(n){var x=n.textContent.trim(),i=x.indexOf(':');if(i>0)rows[/kontekst|context/i.test(x.slice(0,i))&&!n.classList.contains('stats-active-context')?'ctx':x.slice(0,i)]=x.slice(i+1).trim();});
 window.__frames.push({t:Math.round(performance.now()-t0),s:b.dataset.statsSession||'',n:b.children.length,rows:rows});}
function raf(){snap();if(performance.now()-t0<9000)requestAnimationFrame(raf);}
var iv=setInterval(function(){snap();if(performance.now()-t0>9000)clearInterval(iv);},8);
document.addEventListener('readystatechange',snap);
requestAnimationFrame(raf);})();`
	if err := page.AddInitScript(ctx, recorder); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"warm start 1", "warm start 2"} {
		if err := page.Navigate(ctx, api.URL+"/"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(9500 * time.Millisecond)
		var frames []struct {
			T    int               `json:"t"`
			S    string            `json:"s"`
			N    int               `json:"n"`
			Rows map[string]string `json:"rows"`
		}
		if err := page.Eval(ctx, `window.__frames`, &frames); err != nil {
			t.Fatal(err)
		}
		if len(frames) < 50 {
			t.Fatalf("%s: only %d frames", name, len(frames))
		}
		placeholder := func(v string) bool {
			v = strings.TrimSpace(v)
			return v == "" || v == "—" || strings.Contains(v, "— /") || strings.HasSuffix(v, "· —") || strings.HasPrefix(v, "—")
		}
		// Rows that end with a value never show "—" or empty at any frame:
		// no empty render at boot, no skeleton phase.
		final := frames[len(frames)-1].Rows
		var problems []string
		for _, f := range frames {
			for k, v := range f.Rows {
				if end, ok := final[k]; ok && !placeholder(end) && placeholder(v) {
					problems = append(problems, fmt.Sprintf("%dms (%s): %q shows %q before %q", f.T, f.S, k, v, end))
				}
			}
		}
		if testing.Verbose() {
			prev := ""
			for _, f := range frames {
				line := fmt.Sprintf("%s|%d|%v", f.S, f.N, f.Rows)
				if line != prev {
					t.Logf("%dms %s", f.T, line)
					prev = line
				}
			}
		}
		// Nothing renders twice: a row that appeared never disappears again.
		shown := map[string]int{}
		for _, f := range frames {
			for k := range shown {
				if _, ok := f.Rows[k]; !ok && len(f.Rows) > 0 {
					problems = append(problems, fmt.Sprintf("%dms (%s): %q appeared at %dms and vanished", f.T, f.S, k, shown[k]))
					delete(shown, k)
				}
			}
			for k := range f.Rows {
				if _, ok := shown[k]; !ok {
					shown[k] = f.T
				}
			}
		}
		if len(final) == 0 {
			t.Fatalf("%s: the panel never showed values", name)
		}
		if len(problems) > 0 {
			t.Fatalf("%s: %d dashes at boot, e.g.\n%s", name, len(problems), strings.Join(problems[:min(8, len(problems))], "\n"))
		}
		// The first painted frame already has the values (early paint).
		first := -1
		for i, f := range frames {
			if len(f.Rows) > 0 {
				first = i
				break
			}
		}
		if first < 0 || frames[first].T > 1500 {
			t.Fatalf("%s: no early panel paint (first rows at frame %d)", name, first)
		}
	}
}
