package bgcmd

import (
	"path/filepath"
	"time"

	"supercli/internal/system/config"
)

// Apply installs the thresholds from config.toml (zero = default) and the
// output directory under dataDir ("" keeps the current one). Called at
// startup and after every settings save.
func Apply(tc config.TomlConfig, dataDir string) {
	SetConfig(Config{
		ForegroundDefault: time.Duration(tc.CommandTimeout()) * time.Millisecond,
		Ceiling:           time.Duration(tc.BgCommandMaxHours) * time.Hour,
		HangQuiet:         time.Duration(tc.BgHangMinutes) * time.Minute,
		HangQuietMin:      time.Duration(tc.BgHangMinMinutes) * time.Minute,
		BusyQuiet:         time.Duration(tc.BgBusyMinutes) * time.Minute,
		QuietFactor:       tc.BgQuietFactor,
		IdleCPUPercent:    tc.BgIdleCPUPercent,
		BusyCPUPercent:    tc.BgBusyCPUPercent,
		AnomalyFactor:     tc.BgAnomalyFactor,
		AnomalyMinRuns:    tc.BgAnomalyMinRuns,
	})
	if dataDir != "" {
		SetOutputDir(filepath.Join(dataDir, "bg-commands"))
	}
}
