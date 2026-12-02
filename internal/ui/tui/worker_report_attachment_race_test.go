package tui

import (
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"supercli/internal/agent"
	"supercli/internal/llm"
	"supercli/internal/storage/session"
)

const tuiRaceReport = "<task-notification>\n<task-id>worker-537</task-id>\n<agent>code</agent>\n<worker-model>fixture-model</worker-model>\n<reasoning-effort>xhigh</reasoning-effort>\n<status>done</status>\n<summary>Minecraft fix ready</summary>\n<result>long report</result>\n</task-notification>\n[Attached: worker tool observations (historical snapshots).]\n[stored tool output: 68316 bytes; handle=out_fixture]"

// raceWriterAgent persists like agent.Loop.Run: the prompt synchronously, and
// a worker report (user transport role) either just before the prompt or
// from the run goroutine before Run has even returned.
type raceWriterAgent struct {
	attachmentTestAgent
	store         *session.Store
	sessionID     string
	reportBefore  bool
	reportPartial bool
}

func (a *raceWriterAgent) Run(ctx context.Context, prompt string) (<-chan agent.Event, error) {
	report := llm.Message{Role: llm.RoleUser, Name: llm.WorkerNotificationName, Content: tuiRaceReport, Origin: &llm.ContextOrigin{Source: llm.SourceWorkerNotification}}
	writer := session.NewWriter(a.store, a.sessionID)
	if a.reportBefore {
		if err := writer.AppendMessage(ctx, report); err != nil {
			return nil, err
		}
	}
	parts := []llm.ContentPart{{Type: llm.PartTypeText, Text: prompt, Source: llm.SourceHuman}}
	for i := range a.images {
		image := a.images[i]
		parts = append(parts, llm.ContentPart{Type: llm.PartTypeImage, Image: &image})
	}
	if err := writer.AppendMessage(ctx, llm.Message{Role: llm.RoleUser, Parts: parts, Origin: &llm.ContextOrigin{Source: llm.SourceHuman}}); err != nil {
		return nil, err
	}
	if !a.reportBefore {
		if err := writer.AppendMessage(ctx, report); err != nil {
			return nil, err
		}
	}
	return a.attachmentTestAgent.Run(ctx, prompt)
}

func TestTUIWorkerReportRacingAttachedPrompt(t *testing.T) {
	for _, before := range []bool{false, true} {
		name := "report_after_prompt"
		if before {
			name = "report_before_prompt"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			store, err := session.OpenStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			sess, err := store.Create(home, "fixture", "race")
			if err != nil {
				t.Fatal(err)
			}
			shot := filepath.Join(home, "screenshot.png")
			file, err := os.Create(shot)
			if err != nil {
				t.Fatal(err)
			}
			if err = png.Encode(file, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
				t.Fatal(err)
			}
			file.Close()
			a := &raceWriterAgent{store: store, sessionID: sess.ID, reportBefore: before}
			m := New(Options{Home: home, Agent: a, SessionStore: store, SessionID: sess.ID, NoColor: true, Language: "en"})
			m.pendingAttachments = []string{shot}
			_, cmd := m.startPrompt("W Minecrafcie znika ekwipunek")
			event := cmd().(runStartMsg)
			if event.err != nil || event.attachmentWarning != "" {
				t.Fatalf("start: %v %q", event.err, event.attachmentWarning)
			}
			if len(a.sentImages) != 1 {
				t.Fatalf("model did not receive the screenshot: %d", len(a.sentImages))
			}
			ctx := context.Background()
			records, err := store.ReadMessageAttachmentsRange(ctx, sess.ID, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			promptSeq := 1
			if before {
				promptSeq = 2
			}
			if len(records) != 1 || len(records[promptSeq]) != 1 {
				t.Fatalf("attachments bound to %v, want only seq %d (the prompt)", records, promptSeq)
			}

			// Resume renders one user message with the file and the report as
			// a worker line, never the raw envelope.
			r := New(Options{Home: home, SessionStore: store, NoColor: true, Language: "en", Commands: map[string]SlashHandler{"resume": func(context.Context, string) (string, error) { return "", nil }}})
			r.width, r.height = 100, 30
			next, load := r.resumeConversation(sess.ID)
			r = next.(Model)
			next, _ = r.Update(load())
			r = next.(Model)
			users := 0
			for _, msg := range r.chat.msgs {
				if msg.role != roleUser {
					continue
				}
				users++
				if strings.Contains(msg.text, "task-notification") || !strings.Contains(msg.text, "Minecrafcie") || strings.Count(msg.text, "screenshot.png") != 1 {
					t.Fatalf("user message on resume: %q", msg.text)
				}
			}
			got := ansi.Strip(r.chat.render(r.palette))
			if users != 1 || strings.Contains(got, "<task-notification>") || strings.Contains(got, "[stored tool output:") || !strings.Contains(got, "worker-537") || strings.Count(got, "screenshot.png") != 1 {
				t.Fatalf("resumed transcript (users=%d):\n%s", users, got)
			}
		})
	}
}

// Sessions saved by builds that bound the files to the report still resume
// with the report as a worker line.
func TestTUIResumeLegacyMisboundReport(t *testing.T) {
	m := New(Options{NoColor: true, Language: "en"})
	m.width, m.height = 100, 30
	m.applyResumedTranscript(&resumedTranscript{ID: "legacy", Seqs: []int{1, 2, 3}, Attachments: map[int][]string{3: {"screenshot.png"}}, Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "W Minecrafcie znika ekwipunek", Origin: &llm.ContextOrigin{Source: llm.SourceHuman}},
		{Role: llm.RoleAssistant, Content: "Answer."},
		{Role: llm.RoleUser, Content: tuiRaceReport},
	}})
	users := 0
	for _, msg := range m.chat.msgs {
		if msg.role == roleUser {
			users++
		}
	}
	got := ansi.Strip(m.chat.render(m.palette))
	if users != 1 || strings.Contains(got, "<task-notification>") || !strings.Contains(got, "worker-537") || strings.Contains(got, "screenshot.png") {
		t.Fatalf("legacy resume (users=%d):\n%s", users, got)
	}
}
