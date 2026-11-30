package webgui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/storage/session"
	"supercli/internal/testbrowser"
)

// Minecraft-session audit: a running worker's tool history vanished from its
// card on every live refresh (the card was rebuilt from the saved snapshot,
// which lags the live run), and a long run's journal showed only 256 rows.
func TestRunningWorkerCardSurvivesLiveRefreshesNativeBrowser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	srv := newTestServer(t, false)
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create(srv.eng.Home(), "fixture", "running worker card")
	if err != nil {
		t.Fatal(err)
	}
	writer := session.NewWriter(store, sess.ID)
	add := func(m llm.Message) {
		t.Helper()
		if err := writer.AppendMessage(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	add(llm.Message{Role: llm.RoleUser, Content: "turn 0: przygotuj build"})
	add(llm.Message{Role: llm.RoleAssistant, Content: "Gotowe."})
	add(llm.Message{Role: llm.RoleUser, Content: "turn 1: uruchom workera"})
	args, _ := json.Marshal(map[string]string{"agent": "code", "prompt": "Cel: długi build"})
	add(llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "task-1", Name: "task", Arguments: string(args)}}})
	add(llm.Message{Role: llm.RoleTool, ToolCallID: "task-1", Name: "task", Content: `<task-notification><task-id>worker-900</task-id><agent>code</agent><status>running</status><summary>code running in background</summary></task-notification>`})
	add(llm.Message{Role: llm.RoleAssistant, Content: "Worker działa."})

	api := httptest.NewServer(srv.Handler())
	defer api.Close()
	browser, err := testbrowser.Start(ctx, testbrowser.Options{Width: 1200, Height: 900})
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
		_ = page.Eval(ctx, `typeof resumeSession==='function'&&typeof addWorkerProgress==='function'&&!!document.getElementById('stream')`, &ready)
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatal("GUI did not start")
	}
	run := func(name, body string) {
		t.Helper()
		var failure string
		script := `(async()=>{try{
var SID=` + fmt.Sprintf("%q", sess.ID) + `;
function check(ok,why){if(!ok)throw Error(why);}
` + body + `
return '';
}catch(e){return e.message;}})()`
		if err := page.Eval(ctx, script, &failure); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if failure != "" {
			t.Fatalf("%s: %s", name, failure)
		}
	}

	run("live activity", `
await resumeSession(SID);
var card=workerCardFor('worker-900');
check(card,'no card for the running worker');
card._taskStatus='running';
for(var i=0;i<5;i++){
  addWorkerProgress({id:'worker-900',name:'code',kind:'tool_call',call_id:'c'+i,tool:'read_lines',args:'{"file":"a'+i+'.go"}',parent_call_id:'task-1',run:1});
  addWorkerProgress({id:'worker-900',name:'code',kind:'tool_result',call_id:'c'+i,tool:'read_lines',output:'ok',parent_call_id:'task-1',run:1});
}
check(card._activity.querySelectorAll('.task-activity-item').length===5,'live rows: '+card._activity.querySelectorAll('.task-activity-item').length);
window.__liveCard=card;
`)
	for i := 0; i < 3; i++ {
		add(llm.Message{Role: llm.RoleAssistant, Content: fmt.Sprintf("live update %d", i)})
		run(fmt.Sprintf("live refresh %d", i+1), `
await resumeSession(SID,null,false,true);
var card=workerCardFor('worker-900');
check(card===window.__liveCard,'the running card was rebuilt from saved state');
check(card.isConnected,'the running card left the page');
var rows=card._activity.querySelectorAll('.task-activity-item').length;
check(rows===5,'activity rows after the refresh: '+rows);
check(document.body.textContent.indexOf('live update `+fmt.Sprint(i)+`')>=0,'the refresh did not show the new message');
`)
	}

	// The conversation's automatic-resume grant shows under the worker panel
	// with a toggle that revokes it.
	if err := store.SetAutoResumeGrant(context.Background(), sess.ID, true); err != nil {
		t.Fatal(err)
	}
	run("auto resume grant", `
autoResumeGrant.checked='';
updateWorkerOverview('worker-900','code','running','build',workerCardFor('worker-900'));
var bar=null;
for(var i=0;i<100&&!(bar&&!bar.hidden);i++){await new Promise(r=>setTimeout(r,20));bar=document.querySelector('.auto-resume-grant');}
check(bar&&!bar.hidden,'grant not shown');
check(/automatic|Automatyczne/i.test(bar.textContent),'grant text: '+bar.textContent);
bar.querySelector('.auto-resume-revoke').click();
for(var i=0;i<100&&!bar.hidden;i++)await new Promise(r=>setTimeout(r,20));
check(bar.hidden,'revoke did not hide the grant');
`)
	if on, _ := store.AutoResumeGrant(context.Background(), sess.ID); on {
		t.Fatal("revoke in the panel left the grant on")
	}

	// The measurement lock line must never move the chat or the composer
	// (it used to sit in the composer's flow: the whole GUI jumped when it
	// appeared, ticked or left). Positions must match to 0 px.
	shot := func(name string) {
		dir := os.Getenv("SUPERCLI_UI_SHOTS")
		if dir == "" {
			return
		}
		png, err := page.Screenshot(ctx)
		if err != nil {
			t.Fatalf("screenshot %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".png"), png, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("bench slot line", `
updateWorkerOverview('worker-900','code','running','bench',workerCardFor('worker-900'));
var st=await j('/api/bench-slot?session='+encodeURIComponent(SID));
check(st&&st.holder==='','free slot reported as held: '+JSON.stringify(st));
var settle=async function(){void document.body.offsetHeight;await new Promise(r=>setTimeout(r,30));};
var frame=function(){var r=function(q){var e=document.querySelector(q);if(!e)return 'none';var b=e.getBoundingClientRect();return [b.top,b.bottom,b.left,b.height].join(',');};
  return [r('#composer'),r('#stage'),r('#worker-overview'),r('.composer-wrap'),r('#stream'),document.getElementById('stage').scrollTop].join('|');};
await settle();
`)
	shot("bench-slot-before")
	run("bench slot line shown", `
var settle=async function(){void document.body.offsetHeight;await new Promise(r=>setTimeout(r,30));};
var frame=function(){var r=function(q){var e=document.querySelector(q);if(!e)return 'none';var b=e.getBoundingClientRect();return [b.top,b.bottom,b.left,b.height].join(',');};
  return [r('#composer'),r('#stage'),r('#worker-overview'),r('.composer-wrap'),r('#stream'),document.getElementById('stage').scrollTop].join('|');};
await settle();var before=frame();window.__benchBefore=before;
setBenchSlot(SID,'worker-527',Date.now()-220000);await settle();
var line=document.querySelector('.bench-slot-line');
check(line&&!line.hidden&&/worker-527/.test(line.textContent)&&/3:4\d/.test(line.textContent),'bench line: '+(line&&line.textContent));
check(line.getBoundingClientRect().height>0,'bench line is not visible');
check(frame()===window.__benchBefore,'the bench line moved the layout: '+window.__benchBefore+' -> '+frame());
var node=line;
setBenchSlot(SID,'worker-537',Date.now()-16000);await settle();
check(document.querySelector('.bench-slot-line')===node&&/worker-537/.test(node.textContent)&&/0:1\d/.test(node.textContent),'bench line was re-created or not updated: '+node.textContent);
check(frame()===window.__benchBefore,'updating the bench line moved the layout');
window.__benchNode=node;
`)
	shot("bench-slot-shown")
	run("bench slot line released", `
var settle=async function(){void document.body.offsetHeight;await new Promise(r=>setTimeout(r,30));};
var frame=function(){var r=function(q){var e=document.querySelector(q);if(!e)return 'none';var b=e.getBoundingClientRect();return [b.top,b.bottom,b.left,b.height].join(',');};
  return [r('#composer'),r('#stage'),r('#worker-overview'),r('.composer-wrap'),r('#stream'),document.getElementById('stage').scrollTop].join('|');};
check(workerProgressText('waiting for the bench slot of worker-527 (1:12)').indexOf('worker-527 (1:12)')>=0,'queue text');
await settle();window.__benchBefore=frame();
setBenchSlot(SID,'',0);await settle();
var line=window.__benchNode;
check(line.hidden,'line stayed after release');
check(frame()===window.__benchBefore,'releasing the bench line moved the layout');
setBenchSlot(SID,'worker-538',Date.now());await settle();
check(document.querySelector('.bench-slot-line')===line&&!line.hidden,'bench line re-created on the next lock');
check(frame()===window.__benchBefore,'a second lock moved the layout');
setBenchSlot(SID,'',0);
`)
	shot("bench-slot-after")

	run("waiting reports in the session list", `
await loadSessions();
var item=null;
for(var i=0;i<100&&!item;i++){item=document.querySelector('#session-list .side-item[data-session-id="'+SID+'"]');if(!item)await new Promise(r=>setTimeout(r,20));}
check(item,'session not listed');
syncWakeHeld[SID]={n:3,limit:20};
renderSessionBackground();
var chip=item.querySelector('.side-reports');
check(chip&&/3/.test(chip.textContent),'no waiting-reports chip: '+(chip&&chip.textContent));
check(item.classList.contains('background'),'session not shown as active');
delete syncWakeHeld[SID];
renderSessionBackground();
check(!item.querySelector('.side-reports')&&!item.classList.contains('background'),'chip stayed after the reports were read');
`)

	run("long journal pages", `
var calls=[];for(var i=0;i<450;i++)calls.push({id:'k'+i,tool:'ctx_execute',args:'{"command":["zig","build"]}',completed:true,output:'ok '+i});
var log=validWorkerActivity({version:1,id:'worker-901',run:1,calls:calls},'worker-901');
check(log,'a 450-call journal was rejected');
var box=document.createElement('div');document.body.appendChild(box);
fillRecordedWorkerActivity(box,log,null);
var items=function(){return box.querySelectorAll('.task-activity-item').length;};
check(items()===200,'first page rows: '+items());
check(box.querySelectorAll('.task-activity-item')[199].dataset.workerCallId==='k449','newest row not last');
var more=box.querySelector('.task-activity-earlier');
check(more&&/250/.test(more.textContent),'no show-earlier button: '+(more&&more.textContent));
more.click();
check(items()===400,'after one click: '+items());
check(box.querySelectorAll('.task-activity-item')[0].dataset.workerCallId==='k50','earlier page out of order');
more.click();
check(items()===450&&!box.querySelector('.task-activity-earlier'),'all rows after two clicks: '+items());
check(box.querySelectorAll('.task-activity-item')[0].dataset.workerCallId==='k0','oldest row not first');
box.remove();
`)
}
