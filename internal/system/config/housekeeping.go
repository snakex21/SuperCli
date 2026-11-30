package config

// HousekeepingConfig zero values select conservative defaults. Negative values
// disable the corresponding retention/vacuum task. Enabled=false disables all.
type HousekeepingConfig struct {
	Enabled                  *bool `toml:"enabled"`
	CheckpointKeepPerSession int   `toml:"checkpoint_keep_per_session"`
	CheckpointMaxAgeDays     int   `toml:"checkpoint_max_age_days"`
	SnapshotMaxAgeDays       int   `toml:"snapshot_max_age_days"`
	SnapshotMaxBytes         int64 `toml:"snapshot_max_bytes"`
	VacuumIntervalDays       int   `toml:"vacuum_interval_days"`
	VacuumFreePercent        int   `toml:"vacuum_free_percent"`
	VacuumMinBytes           int64 `toml:"vacuum_min_bytes"`
	// WorkdirCleanup lets the daily idle pass delete SuperCli's own old work
	// folders (zip extracts, headless browser profiles, staging); nil = off.
	WorkdirCleanup *bool `toml:"workdir_cleanup,omitempty"`
	// WorkdirMaxAgeDays: folders untouched this long are removed (manual
	// "Clean now" and the automatic pass); 0 = default 7, negative = never.
	WorkdirMaxAgeDays int `toml:"workdir_max_age_days,omitzero"`
}

// DefaultWorkdirMaxAgeDays is the work-folder retention when unset.
const DefaultWorkdirMaxAgeDays = 7

// WorkdirCleanupOn reports workdir_cleanup (nil = off).
func (c HousekeepingConfig) WorkdirCleanupOn() bool {
	return c.WorkdirCleanup != nil && *c.WorkdirCleanup
}

func (c HousekeepingConfig) Defaults() HousekeepingConfig {
	if c.CheckpointKeepPerSession == 0 {
		c.CheckpointKeepPerSession = 20
	}
	if c.CheckpointMaxAgeDays == 0 {
		c.CheckpointMaxAgeDays = 14
	}
	if c.SnapshotMaxAgeDays == 0 {
		c.SnapshotMaxAgeDays = 30
	}
	if c.SnapshotMaxBytes == 0 {
		c.SnapshotMaxBytes = 512 << 20
	}
	if c.VacuumIntervalDays == 0 {
		c.VacuumIntervalDays = 7
	}
	if c.VacuumFreePercent == 0 {
		c.VacuumFreePercent = 25
	}
	if c.VacuumFreePercent > 100 {
		c.VacuumFreePercent = 100
	}
	if c.VacuumMinBytes == 0 {
		c.VacuumMinBytes = 64 << 20
	}
	if c.WorkdirMaxAgeDays == 0 {
		c.WorkdirMaxAgeDays = DefaultWorkdirMaxAgeDays
	}
	return c
}

func mergeHousekeeping(dst *HousekeepingConfig, src HousekeepingConfig) {
	if src.Enabled != nil {
		dst.Enabled = src.Enabled
	}
	if src.CheckpointKeepPerSession != 0 {
		dst.CheckpointKeepPerSession = src.CheckpointKeepPerSession
	}
	if src.CheckpointMaxAgeDays != 0 {
		dst.CheckpointMaxAgeDays = src.CheckpointMaxAgeDays
	}
	if src.SnapshotMaxAgeDays != 0 {
		dst.SnapshotMaxAgeDays = src.SnapshotMaxAgeDays
	}
	if src.SnapshotMaxBytes != 0 {
		dst.SnapshotMaxBytes = src.SnapshotMaxBytes
	}
	if src.VacuumIntervalDays != 0 {
		dst.VacuumIntervalDays = src.VacuumIntervalDays
	}
	if src.VacuumFreePercent != 0 {
		dst.VacuumFreePercent = src.VacuumFreePercent
	}
	if src.VacuumMinBytes != 0 {
		dst.VacuumMinBytes = src.VacuumMinBytes
	}
	if src.WorkdirCleanup != nil {
		dst.WorkdirCleanup = src.WorkdirCleanup
	}
	if src.WorkdirMaxAgeDays != 0 {
		dst.WorkdirMaxAgeDays = src.WorkdirMaxAgeDays
	}
}
