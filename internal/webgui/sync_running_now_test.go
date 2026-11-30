package webgui

import (
	"context"
	"testing"
	"time"
)

// nextUpdate waits for the next run_updated frame of a subscriber.
func nextUpdate(t *testing.T, sub *syncSubscriber) syncFrame {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case frame := <-sub.events:
			if frame.Type == "run_updated" {
				return frame
			}
		case <-deadline:
			t.Fatal("no run_updated frame")
		}
	}
}

// "Running now": every view (any conversation) gets a run's current tool and
// its live steps/tokens, throttled, from memory; a reconnect snapshot has them.
func TestSyncHubPublishesRunProgressToEveryView(t *testing.T) {
	h := &syncHub{}
	other, _, closeOther := h.subscribe("another-conversation", "b")
	defer closeOther()
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := h.start("s", "hello", syncIdentity{"turn", "a"}, cancel, syncFrame{ProjectPath: "/a", ProjectName: "A", Title: "T"})
	h.event(run, wireEvent{Type: "tool_call", ID: "c1", Name: "bash"})
	if f := nextUpdate(t, other); f.Tool != "bash" || f.SessionID != "s" || f.ProjectPath != "/a" {
		t.Fatalf("tool update = %+v", f)
	}
	// Inside the throttle window several changes become one trailing frame
	// with the latest values.
	h.usage(run, 1000, 200)
	h.event(run, wireEvent{Type: "tool_call", ID: "c2", Name: "read_file"})
	h.event(run, wireEvent{Type: "tool_result", ID: "c2"})
	h.usage(run, 500, 100)
	f := nextUpdate(t, other)
	if f.Steps != 2 || f.TokIn != 1500 || f.TokOut != 300 || f.Tool != "bash" {
		t.Fatalf("trailing update = %+v", f)
	}
	h.event(run, wireEvent{Type: "tool_result", ID: "c1"})
	if f := nextUpdate(t, other); f.Tool != "" {
		t.Fatalf("tool still shown after its result: %+v", f)
	}
	_, snapshot, end := h.subscribe("x", "c")
	defer end()
	if len(snapshot.Runs) != 1 || snapshot.Runs[0].Steps != 2 || snapshot.Runs[0].TokIn != 1500 {
		t.Fatalf("snapshot runs = %+v", snapshot.Runs)
	}
	h.finish(run, nil)
	// A finished run publishes no late progress.
	h.usage(run, 1, 1)
	time.Sleep(50 * time.Millisecond)
	for {
		select {
		case frame := <-other.events:
			if frame.Type == "run_updated" && frame.Steps == 3 {
				t.Fatalf("progress after finish: %+v", frame)
			}
			continue
		default:
		}
		break
	}
}

// Workers-only conversations carry their project, title, start and counters;
// an unchanged update sends nothing; the snapshot lists them.
func TestSyncHubBackgroundWorkersDetails(t *testing.T) {
	h := &syncHub{}
	sub, _, closeSub := h.subscribe("", "v")
	defer closeSub()
	h.backgroundAgents("w", 2, syncFrame{ProjectPath: "/c", ProjectName: "C", Title: "Chat", Steps: 3, TokIn: 10, TokOut: 5})
	first := <-sub.events
	if first.Type != "background_agents" || first.Count != 2 || first.ProjectPath != "/c" || first.Title != "Chat" || first.Steps != 3 || first.StartedAtMS == 0 {
		t.Fatalf("first frame = %+v", first)
	}
	// Progress without a lookup keeps the project and title and the start.
	h.backgroundAgents("w", 2, syncFrame{Steps: 3, TokIn: 10, TokOut: 5})
	select {
	case frame := <-sub.events:
		t.Fatalf("unchanged update published: %+v", frame)
	default:
	}
	if !h.backgroundKnown("w") {
		t.Fatal("details forgotten")
	}
	h.backgroundAgents("w", 2, syncFrame{Steps: 4, TokIn: 20, TokOut: 9})
	next := <-sub.events
	if next.Steps != 4 || next.Title != "Chat" || next.StartedAtMS != first.StartedAtMS {
		t.Fatalf("progress frame = %+v", next)
	}
	_, snapshot, end := h.subscribe("", "w")
	defer end()
	if len(snapshot.Workers) != 1 || snapshot.Workers[0].SessionID != "w" || snapshot.Workers[0].Count != 2 || snapshot.Workers[0].ProjectName != "C" || snapshot.Workers[0].TokIn != 20 {
		t.Fatalf("snapshot workers = %+v", snapshot.Workers)
	}
	h.backgroundAgents("w", 0)
	if last := <-sub.events; last.Count != 0 || last.ProjectPath != "" {
		t.Fatalf("end frame = %+v", last)
	}
	if h.backgroundKnown("w") {
		t.Fatal("details kept after the workers ended")
	}
}
