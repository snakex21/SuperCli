package housekeeping

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"supercli/internal/maintenance"
	"supercli/internal/storage/session"
	"supercli/internal/system/config"
)

func writeAged(t *testing.T, path string, size int, age time.Duration, now time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := now.Add(-age)
	if err := os.Chtimes(path, ts, ts); err != nil {
		t.Fatal(err)
	}
}

func ageDir(t *testing.T, dir string, age time.Duration, now time.Time) {
	t.Helper()
	ts := now.Add(-age)
	if err := os.Chtimes(dir, ts, ts); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// workdirFixture: a data dir and a project with old/recent entries in the
// allow-listed roots and files that must never be touched.
type workdirFixture struct {
	data, project                                            string
	oldZip, newZip, oldProfile, otherHeadless, oldStage      string
	projectFile, trashFile, scratchFile, siblingOutside      string
	oldZipBytes, oldProfileBytes, oldStageBytes, mixedRecent string
}

func newWorkdirFixture(t *testing.T, now time.Time) workdirFixture {
	t.Helper()
	root := t.TempDir()
	f := workdirFixture{data: filepath.Join(root, "data"), project: filepath.Join(root, "project")}
	old, recent := 30*24*time.Hour, time.Hour
	f.oldZip = filepath.Join(f.project, ".supercli", "zip-extracts", "a-1")
	writeAged(t, filepath.Join(f.oldZip, "sub", "x.txt"), 100, old, now)
	ageDir(t, filepath.Join(f.oldZip, "sub"), old, now)
	ageDir(t, f.oldZip, old, now)
	f.newZip = filepath.Join(f.project, ".supercli", "zip-extracts", "b-2")
	writeAged(t, filepath.Join(f.newZip, "y.txt"), 50, recent, now)
	// Old folder with one recent file inside: newest mtime wins, kept.
	f.mixedRecent = filepath.Join(f.project, ".supercli", "zip-extracts", "c-3")
	writeAged(t, filepath.Join(f.mixedRecent, "old.txt"), 10, old, now)
	writeAged(t, filepath.Join(f.mixedRecent, "deep", "new.txt"), 10, recent, now)
	ageDir(t, filepath.Join(f.mixedRecent, "deep"), old, now)
	ageDir(t, f.mixedRecent, old, now)
	f.oldProfile = filepath.Join(f.data, ".supercli", "headless", "profile-123")
	writeAged(t, filepath.Join(f.oldProfile, "cache", "blob"), 200, old, now)
	ageDir(t, filepath.Join(f.oldProfile, "cache"), old, now)
	ageDir(t, f.oldProfile, old, now)
	// Only profile-* children of headless are SuperCli's.
	f.otherHeadless = filepath.Join(f.data, ".supercli", "headless", "keep.txt")
	writeAged(t, f.otherHeadless, 5, old, now)
	f.oldStage = filepath.Join(f.data, ".supercli", "staging", "export-9")
	writeAged(t, filepath.Join(f.oldStage, "part"), 300, old, now)
	ageDir(t, f.oldStage, old, now)
	// Never touched: project files, trash, scratchpad, files outside roots.
	f.projectFile = filepath.Join(f.project, "main.go")
	writeAged(t, f.projectFile, 7, old, now)
	f.trashFile = filepath.Join(f.project, ".supercli", "trash", "old.bak")
	writeAged(t, f.trashFile, 7, old, now)
	f.scratchFile = filepath.Join(f.data, ".supercli", "scratchpad", "notes.md")
	writeAged(t, f.scratchFile, 7, old, now)
	f.siblingOutside = filepath.Join(f.project, "zip-extracts", "old")
	writeAged(t, f.siblingOutside, 7, old, now)
	return f
}

func TestWorkdirPreviewAndCleanOnlyOldAllowListedChildren(t *testing.T) {
	now := time.Now()
	f := newWorkdirFixture(t, now)
	roots := WorkdirRoots(f.data, []string{f.project, f.project, ""})
	if len(roots) != 4 {
		t.Fatalf("roots=%+v", roots)
	}
	maxAge, ok := WorkdirMaxAge(0)
	if !ok || maxAge != 7*24*time.Hour {
		t.Fatalf("default retention = %v %v", maxAge, ok)
	}
	prev := PreviewWorkdirs(context.Background(), roots, now, maxAge)
	want := map[string]int64{f.oldZip: 100, f.oldProfile: 200, f.oldStage: 300}
	if len(prev.Entries) != len(want) || prev.TotalBytes != 600 {
		t.Fatalf("preview=%+v", prev)
	}
	for _, e := range prev.Entries {
		if want[e.Path] != e.Bytes {
			t.Fatalf("unexpected entry %+v", e)
		}
	}
	if !exists(f.oldZip) {
		t.Fatal("preview deleted")
	}
	rep, err := CleanWorkdirs(context.Background(), roots, now, maxAge, func() bool { return false })
	if err != nil || rep.Removed != 3 || rep.FreedBytes != 600 || len(rep.Errors) != 0 {
		t.Fatalf("clean=%+v err=%v", rep, err)
	}
	for _, gone := range []string{f.oldZip, f.oldProfile, f.oldStage} {
		if exists(gone) {
			t.Fatalf("%s not removed", gone)
		}
	}
	for _, kept := range []string{f.newZip, f.mixedRecent, f.otherHeadless, f.projectFile, f.trashFile, f.scratchFile, f.siblingOutside,
		filepath.Join(f.project, ".supercli", "zip-extracts"), filepath.Join(f.data, ".supercli", "staging")} {
		if !exists(kept) {
			t.Fatalf("%s must be kept", kept)
		}
	}
}

func TestWorkdirCleanRefusesWhileBusy(t *testing.T) {
	now := time.Now()
	f := newWorkdirFixture(t, now)
	rep, err := CleanWorkdirs(context.Background(), WorkdirRoots(f.data, []string{f.project}), now, 7*24*time.Hour, func() bool { return true })
	if !errors.Is(err, ErrWorkdirBusy) || rep.Removed != 0 || !exists(f.oldZip) {
		t.Fatalf("busy: rep=%+v err=%v", rep, err)
	}
	// Busy appearing mid-run stops before the next deletion.
	calls := 0
	rep, err = CleanWorkdirs(context.Background(), WorkdirRoots(f.data, []string{f.project}), now, 7*24*time.Hour, func() bool { calls++; return calls > 2 })
	if !errors.Is(err, ErrWorkdirBusy) || rep.Removed != 1 {
		t.Fatalf("mid-run busy: rep=%+v err=%v", rep, err)
	}
	if _, err := CleanWorkdirs(context.Background(), nil, now, time.Hour, nil); err == nil {
		t.Fatal("nil busy check must refuse")
	}
}

func TestWorkdirRetentionDisabledWhenNegative(t *testing.T) {
	if _, ok := WorkdirMaxAge(-1); ok {
		t.Fatal("negative retention must disable")
	}
	if d, ok := WorkdirMaxAge(3); !ok || d != 3*24*time.Hour {
		t.Fatalf("3 days = %v", d)
	}
}

func TestWorkdirSkipsLinks(t *testing.T) {
	now := time.Now()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	victim := filepath.Join(root, "victim")
	writeAged(t, filepath.Join(victim, "precious.txt"), 10, 60*24*time.Hour, now)
	ageDir(t, victim, 60*24*time.Hour, now)
	extracts := filepath.Join(project, ".supercli", "zip-extracts")
	if err := os.MkdirAll(extracts, 0o700); err != nil {
		t.Fatal(err)
	}
	// A link as a direct child, and a link nested inside an old entry.
	if err := os.Symlink(victim, filepath.Join(extracts, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	nested := filepath.Join(extracts, "old")
	writeAged(t, filepath.Join(nested, "f"), 1, 60*24*time.Hour, now)
	if err := os.Symlink(victim, filepath.Join(nested, "inner")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	ageDir(t, nested, 60*24*time.Hour, now)
	rep, err := CleanWorkdirs(context.Background(), WorkdirRoots("", []string{project}), now, 7*24*time.Hour, func() bool { return false })
	if err != nil || rep.Removed != 0 || len(rep.Skipped) != 2 {
		t.Fatalf("rep=%+v err=%v", rep, err)
	}
	if !exists(filepath.Join(victim, "precious.txt")) || !exists(nested) {
		t.Fatal("link target or entry with a link was touched")
	}
	// A linked root (.supercli itself is a link) is not verified: skipped.
	other := filepath.Join(root, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(project, ".supercli"), filepath.Join(other, ".supercli")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rep = PreviewWorkdirs(context.Background(), WorkdirRoots("", []string{other}), now, 7*24*time.Hour)
	if len(rep.Entries) != 0 || len(rep.Skipped) != 1 {
		t.Fatalf("linked root: %+v", rep)
	}
}

func TestWorkdirSkipsWindowsJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are Windows-only")
	}
	now := time.Now()
	root := t.TempDir()
	victim := filepath.Join(root, "victim")
	writeAged(t, filepath.Join(victim, "precious.txt"), 10, 60*24*time.Hour, now)
	extracts := filepath.Join(root, "project", ".supercli", "zip-extracts")
	if err := os.MkdirAll(extracts, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(extracts, "junction"), victim).CombinedOutput(); err != nil {
		t.Skipf("mklink /J: %v %s", err, out)
	}
	rep, err := CleanWorkdirs(context.Background(), WorkdirRoots("", []string{filepath.Join(root, "project")}), now, 7*24*time.Hour, func() bool { return false })
	if err != nil || rep.Removed != 0 || len(rep.Skipped) != 1 || !exists(filepath.Join(victim, "precious.txt")) {
		t.Fatalf("junction: rep=%+v err=%v", rep, err)
	}
}

func TestRunCleansWorkdirsOnlyWhenEnabled(t *testing.T) {
	s, err := session.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	project := t.TempDir()
	if _, err := s.Create(project, "m", "t"); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(project, ".supercli", "zip-extracts", "x")
	writeAged(t, filepath.Join(old, "f"), 10, 30*24*time.Hour, now)
	ageDir(t, old, 30*24*time.Hour, now)
	profile := filepath.Join(s.Root(), ".supercli", "headless", "profile-1")
	writeAged(t, filepath.Join(profile, "f"), 10, 30*24*time.Hour, now)
	ageDir(t, profile, 30*24*time.Hour, now)
	pass := func(c config.HousekeepingConfig) {
		t.Helper()
		maintenance.WhilePortableIdle(context.Background(), s.Root(), func(ctx context.Context) {
			if err := Run(ctx, s, c.Defaults(), now); err != nil {
				t.Fatal(err)
			}
		})
	}
	pass(config.HousekeepingConfig{})
	if !exists(old) || !exists(profile) {
		t.Fatal("automatic cleanup ran while off (default)")
	}
	on := true
	SetWorkdirBusy(func() bool { return true })
	pass(config.HousekeepingConfig{WorkdirCleanup: &on})
	if !exists(old) {
		t.Fatal("automatic cleanup ran while a worker was busy")
	}
	SetWorkdirBusy(nil)
	pass(config.HousekeepingConfig{WorkdirCleanup: &on, WorkdirMaxAgeDays: -1})
	if !exists(old) {
		t.Fatal("negative retention must disable")
	}
	pass(config.HousekeepingConfig{WorkdirCleanup: &on})
	if exists(old) || exists(profile) {
		t.Fatal("enabled automatic cleanup kept old work folders")
	}
}
