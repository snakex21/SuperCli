package tui

import "testing"

func TestSystemNoticeAddsTranscriptLineAndSettingRow(t *testing.T) {
	m := New(Options{Home: t.TempDir(), DataDir: t.TempDir(), Language: "pl"})
	next, _ := m.update(SystemNoticeMsgFrom("Dostępna jest wersja SuperCli 9.9.9 — wpisz /update."))
	got := next.(Model)
	n := len(got.chat.msgs)
	if n == 0 || got.chat.msgs[n-1].text != "Dostępna jest wersja SuperCli 9.9.9 — wpisz /update." || got.chat.msgs[n-1].role != roleSystem {
		t.Fatalf("notice not appended: %+v", got.chat.msgs)
	}
	found := false
	for _, row := range settingsRowsFor("pl") {
		if row.key == "update_notify" {
			found = row.label == "Powiadomienia o aktualizacjach"
		}
	}
	if !found {
		t.Fatal("update_notify settings row missing or untranslated")
	}
}

// Download progress replaces the working-row label in place and never reaches
// the transcript; the label clears when the command finishes.
func TestRunProgressUpdatesWorkingRowInPlace(t *testing.T) {
	m := New(Options{Home: t.TempDir(), DataDir: t.TempDir(), Language: "pl"})
	m.busy = true
	before := len(m.chat.msgs)
	next, _ := m.update(RunProgressMsgFrom("Pobieranie aktualizacji: 1,0 MB z 60,0 MB · 300 kB/s"))
	next, _ = next.(Model).update(RunProgressMsgFrom("Pobieranie aktualizacji: 2,0 MB z 60,0 MB · 310 kB/s"))
	got := next.(Model)
	if got.toolProgress != "Pobieranie aktualizacji: 2,0 MB z 60,0 MB · 310 kB/s" || len(got.chat.msgs) != before {
		t.Fatalf("progress=%q msgs=%d/%d", got.toolProgress, len(got.chat.msgs), before)
	}
	next, _ = got.update(slashResultMsg{Body: "ok", Document: true})
	if label := next.(Model).toolProgress; label != "" {
		t.Fatalf("progress label survived the result: %q", label)
	}
	idle := New(Options{Home: t.TempDir(), DataDir: t.TempDir(), Language: "pl"})
	next, _ = idle.update(RunProgressMsgFrom("late"))
	if next.(Model).toolProgress != "" {
		t.Fatal("a late progress message after the run set a label")
	}
}
