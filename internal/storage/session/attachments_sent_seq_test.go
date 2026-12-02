package session

import (
	"context"
	"testing"

	"supercli/internal/llm"
)

// Worker reports use the user transport role. Attachments sent with a prompt
// must be bound to the prompt, whether a report was saved before or after it.
func TestSentUserMessageSeqSkipsWorkerReports(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.Create(t.TempDir(), "echo", "sent seq")
	if err != nil {
		t.Fatal(err)
	}
	report := llm.Message{Role: llm.RoleUser, Name: llm.WorkerNotificationName, Content: "<task-notification><task-id>worker-1</task-id><agent>code</agent><status>done</status></task-notification>", Origin: &llm.ContextOrigin{Source: llm.SourceWorkerNotification}}
	legacy := llm.Message{Role: llm.RoleUser, Content: "<task-notification><task-id>worker-2</task-id><agent>code</agent><status>done</status></task-notification>"}
	prompt := llm.Message{Role: llm.RoleUser, Content: "look at the screenshot", Origin: &llm.ContextOrigin{Source: llm.SourceHuman}}
	writer := NewWriter(store, sess.ID)
	for _, msg := range []llm.Message{
		{Role: llm.RoleUser, Content: "earlier", Origin: &llm.ContextOrigin{Source: llm.SourceHuman}}, // 1
		report, // 2: report saved just before the prompt
		legacy, // 3
		prompt, // 4
		report, // 5: report saved during the prompt's turn
		{Role: llm.RoleAssistant, Content: "answer"}, // 6
	} {
		if err := writer.AppendMessage(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	if latest, _ := store.LatestMessageSeq(ctx, sess.ID, "user"); latest != 5 {
		t.Fatalf("fixture: latest user row = %d", latest)
	}
	if seq, err := store.SentUserMessageSeq(ctx, sess.ID, 1); err != nil || seq != 4 {
		t.Fatalf("SentUserMessageSeq = %d, %v; want the prompt (4)", seq, err)
	}
	if seq, err := store.SentUserMessageSeq(ctx, sess.ID, 4); err != nil || seq != 0 {
		t.Fatalf("SentUserMessageSeq after the prompt = %d, %v; want none", seq, err)
	}
}
