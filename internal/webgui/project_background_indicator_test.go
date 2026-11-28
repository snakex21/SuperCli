package webgui

import (
	"testing"

	"supercli/internal/system/config"
)

// Audit: a project whose conversations had workers running or reports
// waiting looked idle in the project list. It now shows both counts (the
// list marks such a project active).
func TestProjectsShowBackgroundWorkersAndWaitingReports(t *testing.T) {
	dataDir, projA, projB := t.TempDir(), t.TempDir(), t.TempDir()
	eng, err := NewEngine(config.Config{Provider: config.ProviderEcho, Model: "echo"}, projA, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	for _, p := range []string{projA, projB} {
		if err := eng.projectAction("add", p, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	// Project B is open; a conversation of project A has 2 workers running
	// and 3 reports held.
	eng.backgroundFor("sess-a", projA)
	eng.syncHub.backgroundAgents("sess-a", 2)
	eng.syncHub.backgroundWakeHeld("sess-a", 3, 20)
	var a, b *projectView
	views := eng.listProjects()
	for i := range views {
		switch views[i].Path {
		case projA:
			a = &views[i]
		case projB:
			b = &views[i]
		}
	}
	if a == nil || b == nil {
		t.Fatalf("projects = %+v", views)
	}
	if a.Workers != 2 || a.Reports != 3 {
		t.Fatalf("project A = %+v, want 2 workers and 3 reports", *a)
	}
	if b.Workers != 0 || b.Reports != 0 {
		t.Fatalf("project B = %+v, want idle", *b)
	}
	eng.syncHub.backgroundAgents("sess-a", 0)
	eng.syncHub.backgroundWakeHeld("sess-a", 0, 20)
	for _, v := range eng.listProjects() {
		if v.Workers != 0 || v.Reports != 0 {
			t.Fatalf("project still busy after its work ended: %+v", v)
		}
	}
}
