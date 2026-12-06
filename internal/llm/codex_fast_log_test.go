package llm

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strings"
	"testing"
)

// The fast-mode pairs are logged once per model, role and session, and again
// when what they say changes, with the count of identical requests between;
// before, every request logged both lines (1896 identical pairs in a day).
func TestCodexFastLogOncePerStateWithRepeatCount(t *testing.T) {
	var buf bytes.Buffer
	savedOut, savedFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(savedOut); log.SetFlags(savedFlags) })
	fastLog.Lock()
	fastLog.last = nil
	fastLog.Unlock()

	ctx := context.Background()
	for i := 0; i < 5; i++ {
		logCodexFastSent(ctx, "gpt-5.5", 200, http.Header{})
		logCodexFastServed(ctx, "gpt-5.5", "")
	}
	logCodexFastServed(ctx, "gpt-5.5", "priority")
	logCodexFastSent(ctx, "gpt-5.5-mini", 200, http.Header{})

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	want := []string{
		"codex fast mode: sent service_tier=priority model=gpt-5.5 role=main; http 200; tier headers: []",
		"codex fast mode: response service_tier=(not reported) model=gpt-5.5 role=main",
		"codex fast mode: response service_tier=priority model=gpt-5.5 role=main (changed; the previous state held for 4 more request(s))",
		"codex fast mode: sent service_tier=priority model=gpt-5.5-mini role=main; http 200; tier headers: []",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("log =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}
