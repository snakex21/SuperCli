package session

import (
	"context"
	"strings"
	"testing"

	"supercli/internal/llm"
)

// A run's projection must never hide a row it does not contain. The 1.0.50
// CI flake: a detached loop saved a worker report after the newer run read
// its history and before that run became the conversation's live loop; the
// newer run's projection covered the report's sequence without holding it,
// and the model never saw the report again.

func appendText(t *testing.T, s *Store, sid string, role llm.Role, name, text string) {
	t.Helper()
	enc, err := FromMessage(llm.Message{Role: role, Name: name, Content: text})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendMessage(context.Background(), sid, enc); err != nil {
		t.Fatal(err)
	}
}

func foreignModelTexts(t *testing.T, s *Store, sid string) []string {
	t.Helper()
	msgs, err := s.ReadModelContext(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		out = append(out, m.TextOnly().Content)
	}
	return out
}

func TestProjectionKeepsRowSavedByAnotherLoop(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sess, err := s.Create(t.TempDir(), "m", "")
	if err != nil {
		t.Fatal(err)
	}
	appendText(t, s, sess.ID, llm.RoleUser, "", "turn 1")
	appendText(t, s, sess.ID, llm.RoleAssistant, "", "started a worker")

	// Turn 2 reads its history (boundary 2) ...
	history, base, err := s.ReadModelContextAt(ctx, sess.ID)
	if err != nil || base != 2 || len(history) != 2 {
		t.Fatalf("read = %d msgs, base %d, %v", len(history), base, err)
	}
	w := NewWriterAt(s, sess.ID, base)
	// ... then the earlier (detached) loop saves the worker report ...
	appendText(t, s, sess.ID, llm.RoleUser, llm.WorkerNotificationName, "REPORT: chunk loader drops entities")
	// ... while turn 2 writes its own rows and a projection without it.
	for _, m := range []llm.Message{{Role: llm.RoleUser, Content: "turn 2"}, {Role: llm.RoleAssistant, Content: "answer 2"}} {
		if err := w.AppendMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	view := append(history, llm.Message{Role: llm.RoleUser, Content: "turn 2"}, llm.Message{Role: llm.RoleAssistant, Content: "answer 2"})
	if err := w.SaveContextProjection(ctx, view); err != nil {
		t.Fatal(err)
	}

	got := foreignModelTexts(t, s, sess.ID)
	want := []string{"turn 1", "started a worker", "turn 2", "answer 2", "REPORT: chunk loader drops entities"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("model context = %q, want %q", got, want)
	}

	// The next run reads it into its history; its own projection then holds
	// the report, which must not be added a second time.
	history, base, err = s.ReadModelContextAt(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	w3 := NewWriterAt(s, sess.ID, base)
	if err := w3.AppendMessage(ctx, llm.Message{Role: llm.RoleUser, Content: "turn 3"}); err != nil {
		t.Fatal(err)
	}
	if err := w3.SaveContextProjection(ctx, append(history, llm.Message{Role: llm.RoleUser, Content: "turn 3"})); err != nil {
		t.Fatal(err)
	}
	got = foreignModelTexts(t, s, sess.ID)
	if n := strings.Count(strings.Join(got, "|"), "REPORT:"); n != 1 {
		t.Fatalf("report appears %d times after the next run: %q", n, got)
	}
}

func TestProjectionForeignRowAlreadyInViewIsNotDoubled(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sess, _ := s.Create(t.TempDir(), "m", "")
	appendText(t, s, sess.ID, llm.RoleUser, "", "turn 1")
	_, base, _ := s.ReadModelContextAt(ctx, sess.ID)
	w := NewWriterAt(s, sess.ID, base)
	appendText(t, s, sess.ID, llm.RoleUser, llm.WorkerNotificationName, "REPORT once")
	// The loop received the same report by another path (hand-off) and holds it.
	view := []llm.Message{{Role: llm.RoleUser, Content: "turn 1"}, {Role: llm.RoleUser, Name: llm.WorkerNotificationName, Content: "REPORT once"}}
	if err := w.SaveContextProjection(ctx, view); err != nil {
		t.Fatal(err)
	}
	if got := foreignModelTexts(t, s, sess.ID); len(got) != 2 {
		t.Fatalf("model context = %q", got)
	}
}

func TestProjectionWithoutKnownBaseKeepsEarlierBehaviour(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sess, _ := s.Create(t.TempDir(), "m", "")
	appendText(t, s, sess.ID, llm.RoleUser, "", "old")
	appendText(t, s, sess.ID, llm.RoleUser, "", "compacted away")
	// An unknown writer (NewWriter) records nothing foreign: a deliberately
	// compacted view stays exactly as saved.
	if err := NewWriter(s, sess.ID).SaveContextProjection(ctx, []llm.Message{{Role: llm.RoleUser, Content: "summary"}}); err != nil {
		t.Fatal(err)
	}
	if got := foreignModelTexts(t, s, sess.ID); strings.Join(got, "|") != "summary" {
		t.Fatalf("model context = %q", got)
	}
}

func TestProjectionForeignRowRemovedByRewindIsSkipped(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sess, _ := s.Create(t.TempDir(), "m", "")
	appendText(t, s, sess.ID, llm.RoleUser, "", "turn 1")
	_, base, _ := s.ReadModelContextAt(ctx, sess.ID)
	w := NewWriterAt(s, sess.ID, base)
	appendText(t, s, sess.ID, llm.RoleUser, llm.WorkerNotificationName, "REPORT gone")
	if err := w.SaveContextProjection(ctx, []llm.Message{{Role: llm.RoleUser, Content: "turn 1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM messages WHERE session_id = ? AND seq = 2`, sess.ID); err != nil {
		t.Fatal(err)
	}
	if got := foreignModelTexts(t, s, sess.ID); strings.Join(got, "|") != "turn 1" {
		t.Fatalf("model context = %q", got)
	}
}

func TestModelContextFromTranscriptAddsForeignRows(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sess, _ := s.Create(t.TempDir(), "m", "")
	appendText(t, s, sess.ID, llm.RoleUser, "", "turn 1")
	_, base, _ := s.ReadModelContextAt(ctx, sess.ID)
	w := NewWriterAt(s, sess.ID, base)
	appendText(t, s, sess.ID, llm.RoleUser, llm.WorkerNotificationName, "REPORT resume")
	if err := w.AppendMessage(ctx, llm.Message{Role: llm.RoleAssistant, Content: "answer"}); err != nil {
		t.Fatal(err)
	}
	if err := w.SaveContextProjection(ctx, []llm.Message{{Role: llm.RoleUser, Content: "turn 1"}, {Role: llm.RoleAssistant, Content: "answer"}}); err != nil {
		t.Fatal(err)
	}
	transcript := []llm.Message{{Role: llm.RoleUser, Content: "turn 1"}, {Role: llm.RoleUser, Name: llm.WorkerNotificationName, Content: "REPORT resume"}, {Role: llm.RoleAssistant, Content: "answer"}}
	got, err := s.ModelContextFromTranscript(ctx, sess.ID, transcript, []int{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[2].Content != "REPORT resume" {
		t.Fatalf("resume context = %+v", got)
	}
}

// A worker report handed to a run before Run commits the user's prompt is a
// user-role row too; the run's prompt receipt (attachments, checkpoint
// binding) must still be the prompt.
func TestWriterPromptReceiptSkipsWorkerReports(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	sess, _ := s.Create(t.TempDir(), "m", "")
	w := NewWriterAt(s, sess.ID, 0)
	if err := w.AppendMessage(ctx, llm.Message{Role: llm.RoleUser, Name: llm.WorkerNotificationName, Content: "<task-notification>REPORT</task-notification>"}); err != nil {
		t.Fatal(err)
	}
	if got := w.FirstUserReceipt(); got.Seq != 0 {
		t.Fatalf("a worker report became the prompt receipt: %+v", got)
	}
	if err := w.AppendMessage(ctx, llm.Message{Role: llm.RoleUser, Content: "the user's prompt"}); err != nil {
		t.Fatal(err)
	}
	if got := w.FirstUserReceipt(); got.Seq != 2 || got.ID == 0 {
		t.Fatalf("prompt receipt = %+v, want seq 2", got)
	}
}
