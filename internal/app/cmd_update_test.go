package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"supercli/internal/system/updater"
	"testing"
)

type fakeCLIUpdater struct {
	state updater.State
	err   error
	calls []string
}

func (f *fakeCLIUpdater) Check(context.Context) (updater.State, error) {
	f.calls = append(f.calls, "check")
	return f.state, f.err
}
func (f *fakeCLIUpdater) Download(context.Context) (updater.State, error) {
	f.calls = append(f.calls, "download")
	return f.state, f.err
}
func (f *fakeCLIUpdater) Install(context.Context) (updater.State, error) {
	f.calls = append(f.calls, "install")
	return updater.State{Status: "installed", RestartRequired: true}, f.err
}
func TestCLIUpdateInstallsOnlyVerifiedPendingDownload(t *testing.T) {
	for _, tc := range []struct {
		status     string
		wantCalls  int
		wantStatus string
	}{
		{"current", 1, "current"}, {"installed", 1, "installed"}, {"downloaded", 2, "installed"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f := &fakeCLIUpdater{state: updater.State{Status: tc.status}}
			state, err := performCLIUpdate(context.Background(), f, "install")
			if err != nil || len(f.calls) != tc.wantCalls || state.Status != tc.wantStatus {
				t.Fatalf("state=%+v calls=%v err=%v", state, f.calls, err)
			}
		})
	}
	f := &fakeCLIUpdater{err: errors.New("checksum mismatch")}
	if _, err := performCLIUpdate(context.Background(), f, "install"); err == nil || len(f.calls) != 1 {
		t.Fatal("failed download reached installation")
	}
	f = &fakeCLIUpdater{state: updater.State{Status: "available"}}
	if _, err := performCLIUpdate(context.Background(), f, "check"); err != nil || len(f.calls) != 1 || f.calls[0] != "check" {
		t.Fatal("checking attempted a download")
	}
}

// A failed download names the reason in the UI language, keeps the cause and
// says how to retry; progress reads "x of y · speed" with a local decimal.
func TestUpdateFailureAndProgressAreLocalized(t *testing.T) {
	err := updateFailure("pl", "download", fmt.Errorf("read body: %w", updater.ErrStalled))
	text := err.Error()
	for _, want := range []string{"Aktualizacja nieudana", "zbyt wolne", "/update download", "no data received"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	if !errors.Is(err, updater.ErrStalled) {
		t.Fatal("cause lost")
	}
	got := updateProgressText("pl", updater.Progress{Done: 3 << 20, Total: 60 << 20, BytesPerSecond: 512 << 10})
	if got != "Pobieranie aktualizacji: 3,0 MB z 60,0 MB · 512 kB/s" {
		t.Fatalf("progress=%q", got)
	}
	if got := updateProgressText("en", updater.Progress{Retrying: true}); !strings.Contains(got, "resuming") {
		t.Fatalf("retrying=%q", got)
	}
}
