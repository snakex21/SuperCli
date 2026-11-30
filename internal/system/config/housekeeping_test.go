package config

import (
	"path/filepath"
	"testing"
)

func TestHousekeepingDefaultsAndToml(t *testing.T) {
	c := HousekeepingConfig{}.Defaults()
	if c.CheckpointKeepPerSession != 20 || c.CheckpointMaxAgeDays != 14 || c.SnapshotMaxAgeDays != 30 || c.SnapshotMaxBytes != 512<<20 || c.VacuumIntervalDays != 7 || c.VacuumFreePercent != 25 || c.VacuumMinBytes != 64<<20 {
		t.Fatalf("defaults=%+v", c)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	disabled := false
	want := TomlConfig{Housekeeping: HousekeepingConfig{Enabled: &disabled, CheckpointKeepPerSession: 5, VacuumIntervalDays: 3}}
	if err := SaveToml(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadToml(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Housekeeping.Enabled == nil || *got.Housekeeping.Enabled || got.Housekeeping.CheckpointKeepPerSession != 5 || got.Housekeeping.VacuumIntervalDays != 3 {
		t.Fatalf("config=%+v", got.Housekeeping)
	}
	merged := TomlConfig{Housekeeping: c}
	mergeToml(&merged, want)
	if merged.Housekeeping.CheckpointKeepPerSession != 5 || merged.Housekeeping.SnapshotMaxBytes != 512<<20 {
		t.Fatalf("merge=%+v", merged.Housekeeping)
	}
}

func TestHousekeepingWorkdirCleanupDefaultsAndRoundTrip(t *testing.T) {
	c := HousekeepingConfig{}.Defaults()
	if c.WorkdirCleanupOn() || c.WorkdirMaxAgeDays != 7 {
		t.Fatalf("workdir defaults: %+v", c)
	}
	if d := (HousekeepingConfig{WorkdirMaxAgeDays: -1}).Defaults(); d.WorkdirMaxAgeDays != -1 {
		t.Fatalf("negative retention must survive defaults: %+v", d)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := SaveToml(path, TomlConfig{}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadToml(path)
	if err != nil || got.Housekeeping.WorkdirCleanup != nil || got.Housekeeping.WorkdirMaxAgeDays != 0 {
		t.Fatalf("unset: %+v %v", got.Housekeeping, err)
	}
	on := true
	if err := SaveToml(path, TomlConfig{Housekeeping: HousekeepingConfig{WorkdirCleanup: &on, WorkdirMaxAgeDays: 3}}); err != nil {
		t.Fatal(err)
	}
	got, err = LoadToml(path)
	if err != nil || !got.Housekeeping.WorkdirCleanupOn() || got.Housekeeping.WorkdirMaxAgeDays != 3 {
		t.Fatalf("round trip: %+v %v", got.Housekeeping, err)
	}
	merged := TomlConfig{}
	mergeToml(&merged, got)
	if !merged.Housekeeping.WorkdirCleanupOn() || merged.Housekeeping.WorkdirMaxAgeDays != 3 {
		t.Fatalf("merge: %+v", merged.Housekeeping)
	}
}
