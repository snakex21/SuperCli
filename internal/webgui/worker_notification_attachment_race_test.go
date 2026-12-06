package webgui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/llm"
	"supercli/internal/storage/session"
	"supercli/internal/testbrowser"
)

const raceReportMarker = "RACE_REPORT_MINECRAFT"

// attachmentRaceProvider: turn 1 delegates one async worker; the worker
// answers only after release. Every later parent request is recorded so the
// test can prove what the model actually received.
type attachmentRaceProvider struct {
	release     chan struct{}
	releaseOnce sync.Once
	workerDone  chan struct{}
	doneOnce    sync.Once
	parentCalls atomic.Int32
	onParent    func(call int32)
	mu          sync.Mutex
	requests    [][]llm.Message
}

func (*attachmentRaceProvider) Name() string { return "attachment-race-fixture" }

func (p *attachmentRaceProvider) releaseWorker() { p.releaseOnce.Do(func() { close(p.release) }) }

func (p *attachmentRaceProvider) Complete(ctx context.Context, messages []llm.Message, defs []llm.ToolDef) (<-chan llm.Delta, error) {
	parent := false
	for _, def := range defs {
		parent = parent || def.Name == "task"
	}
	if !parent {
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer p.doneOnce.Do(func() { close(p.workerDone) })
		return workerSteeringWireDeltas(llm.Delta{Content: raceReportMarker + ": the chunk loader drops entities", FinishReason: "stop"}), nil
	}
	call := p.parentCalls.Add(1)
	switch call {
	case 1:
		return workerSteeringWireCall("spawn-race", "task", map[string]any{"agent": "explore", "prompt": "Investigate the Minecraft bug.", "async": true})
	case 2:
		return workerSteeringWireDeltas(llm.Delta{Content: "Started a background worker.", FinishReason: "stop"}), nil
	}
	p.mu.Lock()
	p.requests = append(p.requests, append([]llm.Message(nil), messages...))
	hook := p.onParent
	p.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	return workerSteeringWireDeltas(llm.Delta{Content: fmt.Sprintf("Answer %d.", call), FinishReason: "stop"}), nil
}

// frameHookWriter is a streaming ResponseWriter that lets the test act at the
// exact moment a given SSE frame leaves the server.
type frameHookWriter struct {
	header http.Header
	mu     sync.Mutex
	body   bytes.Buffer
	onData func(frame string)
}

func (w *frameHookWriter) Header() http.Header { return w.header }
func (w *frameHookWriter) WriteHeader(int)     {}
func (w *frameHookWriter) Flush()              {}
func (w *frameHookWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	w.body.Write(b)
	w.mu.Unlock()
	if w.onData != nil {
		w.onData(string(b))
	}
	return len(b), nil
}

func writeRacePNG(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, ".supercli", "attachments", "upload-race")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := 0; x < 4; x++ {
		img.Set(x, x, color.RGBA{R: 200, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "screenshot.png")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type raceCaseResult struct {
	name       string
	transcript []transcriptMsg
}

// The user sends a message with a screenshot while a worker completes: before
// (settled and still in flight), at the same moment (the turn's first frame)
// and just after (during the model call). Whatever the interleaving, the
// screenshot belongs to the user's message only, the report stays a worker
// report, and the model receives both.
func TestWorkerCompletionRacingUserAttachment(t *testing.T) {
	type offset struct {
		name string
		// before runs ahead of the POST; frame runs when the run's first
		// session_activity frame is written; parent runs inside turn 2's call.
		before func(p *attachmentRaceProvider, t *testing.T)
		frame  bool
		parent bool
		// read runs after turn 2 has read its saved history and before it
		// becomes the conversation's live loop: the earlier (detached) loop
		// then saves the report itself (the CI flake of 1.0.50, made exact).
		read bool
		live bool
	}
	waitWorker := func(p *attachmentRaceProvider, t *testing.T) {
		select {
		case <-p.workerDone:
		case <-time.After(10 * time.Second):
			t.Fatal("worker did not finish")
		}
	}
	offsets := []offset{
		{name: "worker_done_before_send", before: func(p *attachmentRaceProvider, t *testing.T) { p.releaseWorker(); waitWorker(p, t) }},
		{name: "worker_finishing_as_send_starts", before: func(p *attachmentRaceProvider, _ *testing.T) { p.releaseWorker() }},
		{name: "same_moment_as_prompt_commit", frame: true},
		{name: "worker_done_during_turn", parent: true},
		{name: "worker_saved_between_history_read_and_live", read: true},
		{name: "worker_handed_to_live_loop_before_prompt", live: true},
	}
	var results []raceCaseResult
	for _, tc := range offsets {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, false)
			home := t.TempDir()
			srv.eng.setHome(home)
			if err := os.WriteFile(filepath.Join(srv.eng.DataDir(), "config.toml"), []byte("orchestrator = true\npreflight_repo = false\nbackground_wake_debounce_ms = 600000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			provider := &attachmentRaceProvider{release: make(chan struct{}), workerDone: make(chan struct{})}
			defer provider.releaseWorker()
			srv.eng.mu.Lock()
			srv.eng.prov = provider
			srv.eng.mu.Unlock()
			sid := ""
			if err := srv.eng.runStream(context.Background(), "Delegate the Minecraft investigation.", "", "", func(ev wireEvent) {
				if ev.Type == "session" {
					sid = ev.SessionID
				}
			}); err != nil {
				t.Fatal(err)
			}
			if sid == "" {
				t.Fatal("no session")
			}
			if tc.parent {
				provider.mu.Lock()
				provider.onParent = func(call int32) {
					if call == 3 {
						provider.releaseWorker()
						waitWorker(provider, t)
						time.Sleep(150 * time.Millisecond) // the report is enqueued while this call runs
					}
				}
				provider.mu.Unlock()
			}
			if tc.before != nil {
				tc.before(provider, t)
			}
			if tc.read {
				var once sync.Once
				afterHistoryReadHook = func(id string) {
					if id != sid {
						return
					}
					once.Do(func() {
						provider.releaseWorker()
						waitWorker(provider, t)
						waitReportSaved(t, srv, sid)
					})
				}
				t.Cleanup(func() { afterHistoryReadHook = nil })
			}
			if tc.live {
				// The report reaches the new run as its live loop, before Run
				// commits the user's prompt (1 CPU stress: 10 in 1000).
				var once sync.Once
				afterLiveAttachHook = func(id string) {
					if id != sid {
						return
					}
					once.Do(func() {
						provider.releaseWorker()
						waitWorker(provider, t)
						waitReportSaved(t, srv, sid)
					})
				}
				t.Cleanup(func() { afterLiveAttachHook = nil })
			}
			shot := writeRacePNG(t, home)
			prompt := "W Minecrafcie znika ekwipunek po teleportacji, zobacz zrzut."
			body, _ := json.Marshal(map[string]any{"prompt": prompt, "session_id": sid, "attachments": []string{shot}})
			w := &frameHookWriter{header: http.Header{}}
			if tc.frame {
				w.onData = func(frame string) {
					if strings.Contains(frame, `"type":"session_activity"`) {
						provider.releaseWorker()
					}
				}
			}
			srv.handleChat(w, httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(body)))
			if out := w.body.String(); !strings.Contains(out, `"type":"done"`) {
				t.Fatalf("turn 2 did not finish: %s", out)
			}
			waitWorker(provider, t)

			store, err := srv.eng.sessionStore()
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			// The report may be saved after the turn (idle delivery): wait for it.
			waitReportSaved(t, srv, sid)

			// Exactly one attachment record, on the user's message.
			records, err := store.ReadMessageAttachmentsRange(ctx, sid, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != 1 {
				t.Fatalf("attachment records = %v", records)
			}
			for seq, paths := range records {
				row, err := store.ReadTranscriptMessageAt(ctx, sid, seq)
				if err != nil {
					t.Fatal(err)
				}
				msg, err := row.ToMessage()
				if err != nil {
					t.Fatal(err)
				}
				if !llm.IsConversationUserTurn(msg) || msg.Name == llm.WorkerNotificationName || !strings.Contains(msg.TextOnly().Content, "Minecrafcie") || len(paths) != 1 {
					t.Fatalf("screenshot recorded on seq %d (%+v), not on the user's message", seq, msg)
				}
			}

			transcript, err := srv.eng.transcript(ctx, sid)
			if err != nil {
				t.Fatal(err)
			}
			assertRaceTranscript(t, transcript)

			// The model receives both: the screenshot turn, then (on the next
			// request at the latest) the report. Neither is lost or doubled.
			if err := os.Remove(shot); err != nil {
				t.Fatal(err)
			}
			next, _ := json.Marshal(map[string]any{"prompt": "Co dalej?", "session_id": sid})
			rec := httptest.NewRecorder()
			srv.handleChat(rec, httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader(next)))
			if !strings.Contains(rec.Body.String(), `"type":"done"`) {
				t.Fatalf("turn 3 did not finish: %s", rec.Body.String())
			}
			provider.mu.Lock()
			requests := provider.requests
			provider.mu.Unlock()
			if len(requests) < 2 {
				t.Fatalf("parent requests after delegation = %d", len(requests))
			}
			assertModelSawBoth(t, requests[len(requests)-1])
			if first := requests[0]; !requestHasScreenshotTurn(first) {
				t.Fatal("turn 2 request lacked the user's screenshot message")
			}
			results = append(results, raceCaseResult{name: tc.name, transcript: transcript})
		})
	}
	if len(results) == len(offsets) {
		assertRaceTranscriptsInBrowser(t, results)
	}
}

// waitReportSaved waits until the race worker's report is in the transcript.
func waitReportSaved(t *testing.T, srv *Server, sid string) {
	t.Helper()
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rows, err := store.ReadMessages(context.Background(), sid)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Name == llm.WorkerNotificationName && strings.Contains(row.Content, raceReportMarker) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("worker report was never saved")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// requestHasScreenshotTurn finds the user's message with its one image: the
// pixels on the turn it was sent, a load_session_image reference afterwards.
func requestHasScreenshotTurn(messages []llm.Message) bool {
	for _, m := range messages {
		if m.Role != llm.RoleUser || m.Name == llm.WorkerNotificationName {
			continue
		}
		images, text := 0, ""
		for _, part := range m.Parts {
			if part.Type == llm.PartTypeImage || part.Type == llm.PartTypeText && strings.HasPrefix(part.Text, "[image ") && strings.Contains(part.Text, `"screenshot.png"`) {
				images++
			} else if part.Type == llm.PartTypeText {
				text += part.Text
			}
		}
		if images == 1 && strings.Contains(text, "Minecrafcie") {
			return true
		}
	}
	return false
}

func assertModelSawBoth(t *testing.T, messages []llm.Message) {
	t.Helper()
	reports, screenshots := 0, 0
	for _, m := range messages {
		if m.Role != llm.RoleUser {
			continue
		}
		if strings.Contains(m.Content, raceReportMarker) {
			reports++
			if m.Name != llm.WorkerNotificationName {
				t.Fatalf("report reached the model without host provenance: %+v", m)
			}
			for _, part := range m.Parts {
				if part.Type == llm.PartTypeImage {
					t.Fatal("the user's screenshot was attached to the worker report")
				}
			}
		}
		if requestHasScreenshotTurn([]llm.Message{m}) {
			screenshots++
		}
	}
	if reports != 1 || screenshots != 1 {
		t.Fatalf("model context: reports=%d screenshot turns=%d", reports, screenshots)
	}
}

func assertRaceTranscript(t *testing.T, transcript []transcriptMsg) {
	t.Helper()
	sent, cards := 0, 0
	for _, m := range transcript {
		switch {
		case m.Role == "user" && strings.Contains(m.Content, "Minecrafcie"):
			sent++
			if len(m.Attachments) != 1 || m.MessageID == "" {
				t.Fatalf("user message: %+v", m)
			}
		case m.Role == "user":
			if strings.Contains(m.Content, "<task-notification>") || len(m.Attachments) != 0 {
				t.Fatalf("injected turn rendered as a user message: %+v", m)
			}
		case strings.Contains(m.Content, raceReportMarker):
			cards++
			if m.Role != "tool" || m.Name != "task" || len(m.Attachments) != 0 || m.MessageID != "" {
				t.Fatalf("worker report is not a worker card: %+v", m)
			}
		}
	}
	if sent != 1 || cards != 1 {
		t.Fatalf("user messages=%d worker cards=%d: %+v", sent, cards, transcript)
	}
}

// Transcripts saved by builds that bound a turn's files to its worker report
// render correctly on reload: the report is a card, the files return to the
// user's message.
func TestLegacyMisboundAttachmentOnWorkerReport(t *testing.T) {
	srv := newTestServer(t, false)
	ctx := context.Background()
	store, err := srv.eng.sessionStore()
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.Create(srv.eng.Home(), "fixture", "misbound attachment")
	if err != nil {
		t.Fatal(err)
	}
	report := strings.Replace(legacyWorkerNotice, "Review complete", raceReportMarker, 1) +
		"\n[Attached: worker tool observations (historical snapshots).]\n[stored tool output: 68316 bytes; handle=out_fixture; read_output {\"handle\":\"out_fixture\"}; saved for later turns; bounded retention]"
	for _, message := range []llm.Message{
		{Role: llm.RoleUser, Content: "W Minecrafcie znika ekwipunek.", Origin: &llm.ContextOrigin{Source: llm.SourceHuman}},
		{Role: llm.RoleAssistant, Content: "Answer."},
		{Role: llm.RoleUser, Name: llm.WorkerNotificationName, Content: report, Origin: &llm.ContextOrigin{Source: llm.SourceWorkerNotification}},
	} {
		if err := session.NewWriter(store, sess.ID).AppendMessage(ctx, message); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveMessageAttachments(ctx, sess.ID, 3, []string{"screenshot.png"}); err != nil {
		t.Fatal(err)
	}
	transcript, err := srv.eng.transcript(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertRaceTranscript(t, transcript)
	if transcript[0].Attachments[0] != "screenshot.png" {
		t.Fatalf("misbound file not returned to the user's message: %+v", transcript[0])
	}
	reader, _ := store.ReadTranscriptMessageAt(ctx, sess.ID, 3)
	msg, _ := reader.ToMessage()
	if notice, err := isStoredWorkerNotification(ctx, store, sess.ID, 3, msg); err != nil || !notice {
		t.Fatalf("host report with a misbound file became a rewind target: %v", err)
	}
	assertRaceTranscriptsInBrowser(t, []raceCaseResult{{name: "legacy", transcript: transcript}})
}

// Render with the production history renderer in a native browser: one user
// bubble with one image, one worker card, no raw envelope text in the DOM.
func assertRaceTranscriptsInBrowser(t *testing.T, cases []raceCaseResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	type wire struct {
		Name       string          `json:"name"`
		Transcript []transcriptMsg `json:"transcript"`
	}
	wired := make([]wire, len(cases))
	for i, c := range cases {
		// Turn statistics need the full GUI runtime; this check is about
		// which bubble or card each message becomes.
		transcript := append([]transcriptMsg(nil), c.transcript...)
		for j := range transcript {
			transcript[j].Turn = nil
		}
		wired[i] = wire{Name: c.name, Transcript: transcript}
	}
	data, err := json.Marshal(wired)
	if err != nil {
		t.Fatal(err)
	}
	en, err := assetsFS.ReadFile("assets/locales/en.json")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"></head><body><script>var fixtureCatalog=%s;</script><script src="/prelude.js"></script><script src="/04-transcript.js"></script><script src="/08-sessions.js"></script><script src="/ready.js"></script></body></html>`, en)
		case "/prelude.js":
			fmt.Fprint(w, queueEditBrowserPrelude+`
var superCliUI={fileMutationTools:{patch_file:true},mutationKind:function(){return '';}};var preferences={};
function registerLanguageRefresh(){} function toolDisclosureOpen(){return false;}
function thinkingDisclosureOpen(){return false;}function renderText(s){return s;}
function fmtInteger(n){return String(n);}function fmtCompactNumber(n){return String(n);}
function renderSentAttachments(node,paths){(paths||[]).forEach(function(p){var i=document.createElement('img');i.className='fixture-attachment';i.alt=p;node.appendChild(i);});}
function sentAttachmentsFor(){return [];}
function userMessageDisplayText(text){return text;}function updateWorkerOverview(){}
`)
		case "/ready.js":
			fmt.Fprint(w, `toolDisclosureOpen=function(){return false;};smartScroll=function(){};activeSessionID=transcriptSessionID='fixture';window.fixtureReady=true;`)
		default:
			b, err := assetsFS.ReadFile("assets/js" + r.URL.Path)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		}
	}))
	defer server.Close()
	browser, err := testbrowser.Start(ctx, testbrowser.Options{Width: 1000, Height: 800})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	page, err := browser.NewPage(ctx, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var failure string
	script := `(()=>{try{
function check(ok,why){if(!ok)throw Error(why);}
check(window.fixtureReady,'scripts not ready');
var cases=` + string(data) + `;
cases.forEach(function(c){
  var original=JSON.stringify(c.transcript);
  var host=document.createElement('div');host.appendChild(buildHistoryFragment(c.transcript,null,false));document.body.appendChild(host);
  // Every typed message is a bubble (the delegating prompt too); the race
  // message is exactly one of them and alone carries the screenshot.
  var typed=c.transcript.filter(function(m){return m.role==='user';}).length;
  var users=Array.from(host.querySelectorAll('.msg-user'));
  check(users.length===typed,c.name+': user bubbles='+users.length+' want '+typed);
  var raced=users.filter(function(u){return u.textContent.indexOf('Minecrafcie')>=0;});
  check(raced.length===1,c.name+': bubbles with the user message='+raced.length);
  check(raced[0].querySelectorAll('.fixture-attachment').length===1,c.name+': user bubble images='+raced[0].querySelectorAll('.fixture-attachment').length);
  check(host.querySelectorAll('.fixture-attachment').length===1,c.name+': screenshot duplicated');
  check(host.querySelectorAll('.msg-rewind').length===typed,c.name+': rewind buttons='+host.querySelectorAll('.msg-rewind').length);
  var cards=host.querySelectorAll('.task-row');
  check(cards.length===1,c.name+': worker cards='+cards.length);
  check(!cards[0].querySelector('.fixture-attachment'),c.name+': worker card carries the screenshot');
  check(host.textContent.indexOf('<task-notification>')<0&&host.innerHTML.indexOf('&lt;task-notification&gt;')<0,c.name+': raw envelope in the DOM');
  check(host.textContent.indexOf('[stored tool output:')<0,c.name+': internal plumbing text in the DOM');
  check(JSON.stringify(c.transcript)===original,c.name+': renderer modified the DTO');
  // A server that still sent the report as a user row with the file must
  // not produce a user bubble either (defence in the renderer).
  var forged=c.transcript.map(function(m){
    if(m.role==='tool'&&m.name==='task'&&m.content.indexOf('` + raceReportMarker + `')>=0)return Object.assign({},m,{role:'user',name:'supercli_worker_notification',attachments:['screenshot.png'],message_id:'99'});
    return m;
  });
  var again=document.createElement('div');again.appendChild(buildHistoryFragment(forged,null,false));
  check(again.querySelectorAll('.msg-user').length===typed&&again.querySelectorAll('.task-row').length===1&&again.querySelectorAll('.fixture-attachment').length===1,c.name+': renderer trusted a misclassified report');
  host.remove();
});
return '';
}catch(e){return e.stack||String(e);}})()`
	if err := page.Eval(ctx, script, &failure); err != nil {
		t.Fatal(err)
	}
	if failure != "" {
		t.Fatal(failure)
	}
}
