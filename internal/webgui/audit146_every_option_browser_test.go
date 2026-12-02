package webgui

// audit-146: a generated "every option" test. It reads SuperCli's own knob
// registry (knobDefs, the list behind /api/config, Settings and Modes) and,
// for every entry, checks that it
//   - is translated in all 27 GUI catalogs (label and description, the same
//     keys the page uses: setting.<key>.*, modes.desc.<key>, effort.*),
//   - renders as a row in Settings or Modes,
//   - can be changed with its own control (segmented buttons, select,
//     model picker or text field + Enter) and is saved to config.toml,
//   - is updated in place: the same row node, no other row moves,
//   - survives a page reload and a server restart on the same data folder.
// A new knob is covered automatically; one that cannot be reached, changed
// or translated fails the test.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

// audit146TextValue is typed into a text/number knob. A knob that is not
// listed gets "3", which suits every count; text knobs that need a model or
// a list say so here (a new one that rejects "3" fails until it is listed).
// audit146InThinkingPicker: knobs without a row of their own - a role's
// fast mode is picked inside that role's thinking select.
var audit146InThinkingPicker = map[string]bool{"task_fast_mode": true, "advisor_fast_mode": true, "review_fast_mode": true, "darwin_fast_mode": true}

var audit146TextValue = map[string]string{
	"darwin_models":                    "echo/echo-test",
	"darwin_judge_model":               "echo/echo-test",
	"task_model":                       "echo/echo-test",
	"compact_model":                    "echo/echo-test",
	"fallback_models":                  "echo/echo-test",
	"max_parallel_agents_per_provider": "echo=1",
	"verify_commands":                  "go vet ./...",
}

var audit146EffortCopy = map[string][2]string{
	"advisor_reasoning_effort": {"effort.advisor", "effort.hint.advisor"},
	"review_reasoning_effort":  {"effort.review", "effort.hint.review"},
	"darwin_reasoning_effort":  {"effort.darwin", "effort.hint.darwin"},
}

func audit146ModeKeys(t *testing.T) map[string]bool {
	t.Helper()
	src, err := assetsFS.ReadFile("assets/js/11b-panel-settings.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	start := strings.Index(s, "var modeKeys = [")
	end := strings.Index(s[start:], "];")
	if start < 0 || end < 0 {
		t.Fatal("modeKeys not found in 11b-panel-settings.js")
	}
	out := map[string]bool{}
	for _, part := range strings.Split(s[start+len("var modeKeys = ["):start+end], ",") {
		if k := strings.Trim(strings.TrimSpace(part), `"`); k != "" {
			out[k] = true
		}
	}
	return out
}

// Every knob has its label and description in every GUI catalog.
func TestAudit146EveryKnobTranslatedInAllLocales(t *testing.T) {
	modes := audit146ModeKeys(t)
	entries, err := fs.ReadDir(assetsFS, "assets/locales")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 27 {
		t.Fatalf("GUI catalogs = %d, want 27", len(entries))
	}
	catalogs := map[string]map[string]string{}
	for _, e := range entries {
		raw, _ := assetsFS.ReadFile("assets/locales/" + e.Name())
		var c map[string]string
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		catalogs[strings.TrimSuffix(e.Name(), ".json")] = c
	}
	for _, d := range knobDefs() {
		keys := []string{"setting." + d.key + ".label", "setting." + d.key + ".desc"}
		if modes[d.key] {
			keys[1] = "modes.desc." + d.key
		}
		if e, ok := audit146EffortCopy[d.key]; ok {
			keys = e[:]
		}
		for lang, c := range catalogs {
			for _, k := range keys {
				if strings.TrimSpace(c[k]) == "" {
					t.Errorf("knob %s: %s missing in %s", d.key, k, lang)
				}
			}
		}
	}
}

const audit146ChangeKnob = `(async(key,text)=>{
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
const api=async()=>{const j=await (await fetch('/api/config')).json();return (j.knobs||[]).find(k=>k.key===key);};
const sig=k=>JSON.stringify([k.state||'',k.raw||'',k.value||'',k.source||'']);
const before=await api();if(!before)return {err:'not in /api/config'};
let sec='',row=null;
for(const s of ['settings','modes']){openPanel(s);
 for(let i=0;i<200;i++){row=document.querySelector('#panel-content .knob-row[data-knob="'+key+'"]');if(row||document.querySelector('#panel-content .knob-row'))break;await sleep(25);}
 row=document.querySelector('#panel-content .knob-row[data-knob="'+key+'"]');if(row){sec=s;break;}}
if(!row)return {err:'no row in Settings or Modes'};
const label=row.querySelector('.k-name').firstChild.textContent.trim();
if(!label||label===key)return {err:'row has no translated label: '+label};
if(before.kind==='readonly')return {sec,readonly:true,label};
// Late parts of the section (the memory status line…) load on their own;
// measure once the height has been stable for a few frames.
for(let i=0,last=-1,stable=0;i<120&&stable<4;i++){await new Promise(r=>requestAnimationFrame(r));const h=document.querySelector('#panel-content').scrollHeight;stable=h===last?stable+1:0;last=h;}
await sleep(100);
row.scrollIntoView({block:'center'});await sleep(80);
const rows=[...document.querySelectorAll('#panel-content .knob-row')];
const tops=rows.map(r=>Math.round(r.getBoundingClientRect().top));
const b0=sig(before);let how='';
const seg=[...row.querySelectorAll('.seg button')],sel=row.querySelector('select'),pick=row.querySelector('.orch-btn'),inp=row.querySelector('input.k-edit, input');
if(seg.length){const cur=seg.find(b=>b.classList.contains('on'));const tg=seg.find(b=>b!==cur&&b.dataset.state!=='default'&&b.dataset.state!=='auto')||seg.find(b=>b!==cur);tg.click();how='seg '+tg.dataset.state;}
else if(sel){const o=[...sel.options].find(o=>o.value&&o.value!==sel.value);if(!o)return {err:'select has no other value'};sel.value=o.value;sel.dispatchEvent(new Event('change',{bubbles:true}));how='select '+o.value;}
else if(pick){pick.click();await sleep(150);const p=[...row.querySelectorAll('.orch-pop .prow')].find(p=>!p.classList.contains('active'));if(!p)return {err:'picker offers no other choice'};p.click();how='picker';}
else if(inp){inp.focus();inp.value=text;inp.dispatchEvent(new Event('input',{bubbles:true}));inp.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}));how='text '+text;}
else return {err:'row has no control'};
let after=before;for(let i=0;i<200;i++){after=await api();if(sig(after)!==b0)break;await sleep(25);}
if(sig(after)===b0)return {err:'not saved after '+how};
await sleep(250);
const same=document.querySelector('#panel-content .knob-row[data-knob="'+key+'"]')===row;
const moved=[];rows.forEach((r,i)=>{if(r===row)return;const top=r.isConnected?Math.round(r.getBoundingClientRect().top):NaN;if(!(Math.abs(top-tops[i])<=1))moved.push(r.dataset.knob+' '+tops[i]+'->'+top);});
return {sec,how,label,same,moved,after:sig(after)};
})`

type audit146Change struct {
	Err      string   `json:"err"`
	Sec      string   `json:"sec"`
	Readonly bool     `json:"readonly"`
	How      string   `json:"how"`
	Label    string   `json:"label"`
	Same     bool     `json:"same"`
	Moved    []string `json:"moved"`
	After    string   `json:"after"`
}

func TestAudit146EveryKnobRendersChangesAndPersists(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	app.setLanguage("pl")
	// The allow_all confirmation is answered yes (its own test covers it).
	app.eval(`appConfirm=async()=>true`, nil)
	after := map[string]string{}
	for _, d := range knobDefs() {
		if audit146InThinkingPicker[d.key] {
			continue // no row: a "Tryb szybki" group of the role's thinking select (fast_mode_rows_browser_test.go)
		}
		text := audit146TextValue[d.key]
		if text == "" {
			text = "3"
		}
		var got audit146Change
		app.eval(audit146ChangeKnob+`(`+jsString(d.key)+`,`+jsString(text)+`)`, &got)
		switch {
		case got.Err != "":
			t.Errorf("%s: %s", d.key, got.Err)
			continue
		case got.Readonly:
			continue
		}
		if !got.Same {
			t.Errorf("%s (%s, %s): the row was re-created instead of updated in place", d.key, got.Sec, got.How)
		}
		if len(got.Moved) > 0 {
			t.Errorf("%s (%s, %s): other rows moved: %v", d.key, got.Sec, got.How, got.Moved)
		}
		after[d.key] = got.After
	}
	sigs := func() map[string]string {
		var list []knobView
		app.eval(`fetch('/api/config').then(r=>r.json()).then(j=>j.knobs)`, &list)
		out := map[string]string{}
		for _, k := range list {
			b, _ := json.Marshal([]string{k.State, k.Raw, k.Value, k.Source})
			out[k.Key] = string(b)
		}
		return out
	}
	app.reload()
	reloaded := sigs()
	for key, want := range after {
		if reloaded[key] != want {
			t.Errorf("%s after reload = %s, want %s", key, reloaded[key], want)
		}
	}
	// A new server on the same data folder reads the same values.
	eng, err := NewEngine(echoConfig(), app.dataDir, app.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	for _, k := range knobsGET(t, NewServer(eng, false)) {
		want, ok := after[k.Key]
		if !ok {
			continue
		}
		b, _ := json.Marshal([]string{k.State, k.Raw, k.Value, k.Source})
		if string(b) != want {
			t.Errorf("%s after restart = %s, want %s", k.Key, b, want)
		}
	}
	if len(after) < 40 {
		t.Fatalf("only %d knobs were changed; the registry walk is broken", len(after))
	}
	t.Logf("changed and verified %d knobs", len(after))
	_ = fmt.Sprint
}
