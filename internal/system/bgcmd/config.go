// Package bgcmd keeps track of running commands and watches the ones that
// moved to the background. A command whose foreground wait ends is not
// killed: it keeps running, its output goes to a file, and its owner (a
// worker or the coordinator) is told once when it ends.
//
// The watchdog is plain code with no model calls. It samples the output
// growth and the CPU time of the command's process tree and produces a
// factual alert only when something looks wrong (no output and no CPU, a run
// far beyond its usual time, CPU-bound with no output for long). The alert
// never stops the command; the model decides. The only stop in code is the
// safety ceiling (a very high lifetime, announced before it acts) and the end
// of the owning worker run.
package bgcmd

import (
	"sync"
	"time"

	"supercli/internal/system/cmdhistory"
)

// Config holds every threshold. Defaults are conservative; where a command
// pattern has history (cmdhistory), the hang and anomaly thresholds come from
// that history and the defaults only bound them.
type Config struct {
	// ForegroundDefault is how long a call without its own timeout_ms waits
	// in the foreground before the command moves to the background
	// (command_timeout_ms).
	ForegroundDefault time.Duration
	// Ceiling is the safety lifetime of one command. The owner is warned
	// CeilingLead() before it is stopped.
	Ceiling time.Duration
	// HangQuiet: with no usable history, a command silent this long with
	// almost no CPU looks hung.
	HangQuiet time.Duration
	// HangQuietMin is the lower bound of the silence threshold derived from
	// history (a command that normally prints every second still gets this
	// much quiet before an alert).
	HangQuietMin time.Duration
	// QuietFactor scales the p90 of a pattern's longest silences into its
	// silence threshold.
	QuietFactor float64
	// IdleCPUPercent: below this share of one core the process tree counts
	// as idle ("roughly 0 CPU").
	IdleCPUPercent float64
	// BusyCPUPercent: at or above this share of one core it counts as busy.
	BusyCPUPercent float64
	// BusyQuiet: with no usable history, a busy command silent this long is
	// reported as busy without visible progress.
	BusyQuiet time.Duration
	// AnomalyFactor: a run longer than max(factor x median, p90) of its
	// pattern is anomalously long.
	AnomalyFactor float64
	// AnomalyMinRuns: history needs this many complete runs before it is
	// trusted (for the anomaly alert and for derived silence thresholds).
	AnomalyMinRuns int
	// WatchEvery is the sampling period of the watchdog.
	WatchEvery time.Duration
}

// DefaultConfig returns the built-in thresholds.
func DefaultConfig() Config {
	return Config{
		ForegroundDefault: 30 * time.Minute,
		Ceiling:           4 * time.Hour,
		HangQuiet:         10 * time.Minute,
		HangQuietMin:      2 * time.Minute,
		QuietFactor:       3,
		IdleCPUPercent:    2,
		BusyCPUPercent:    50,
		BusyQuiet:         30 * time.Minute,
		AnomalyFactor:     2,
		AnomalyMinRuns:    5,
		WatchEvery:        15 * time.Second,
	}
}

var (
	configMu sync.RWMutex
	current  = DefaultConfig()
)

// SetConfig installs thresholds; zero fields keep their defaults.
func SetConfig(c Config) {
	d := DefaultConfig()
	if c.ForegroundDefault <= 0 {
		c.ForegroundDefault = d.ForegroundDefault
	}
	if c.Ceiling <= 0 {
		c.Ceiling = d.Ceiling
	}
	if c.HangQuiet <= 0 {
		c.HangQuiet = d.HangQuiet
	}
	if c.HangQuietMin <= 0 {
		c.HangQuietMin = d.HangQuietMin
	}
	if c.QuietFactor <= 0 {
		c.QuietFactor = d.QuietFactor
	}
	if c.IdleCPUPercent <= 0 {
		c.IdleCPUPercent = d.IdleCPUPercent
	}
	if c.BusyCPUPercent <= 0 {
		c.BusyCPUPercent = d.BusyCPUPercent
	}
	if c.BusyQuiet <= 0 {
		c.BusyQuiet = d.BusyQuiet
	}
	if c.AnomalyFactor <= 0 {
		c.AnomalyFactor = d.AnomalyFactor
	}
	if c.AnomalyMinRuns <= 0 {
		c.AnomalyMinRuns = d.AnomalyMinRuns
	}
	if c.WatchEvery <= 0 {
		c.WatchEvery = d.WatchEvery
	}
	configMu.Lock()
	current = c
	configMu.Unlock()
}

// CurrentConfig returns the installed thresholds.
func CurrentConfig() Config {
	configMu.RLock()
	defer configMu.RUnlock()
	return current
}

// CeilingLead is how long before the ceiling the owner is warned: a tenth of
// the ceiling, at most ten minutes.
func (c Config) CeilingLead() time.Duration {
	return min(c.Ceiling/10, 10*time.Minute)
}

// Thresholds are the limits applied to one command, with their source.
type Thresholds struct {
	HangQuiet   time.Duration // silence + idle CPU before "looks hung"
	BusyQuiet   time.Duration // silence + busy CPU before "busy without output"
	Anomaly     time.Duration // runtime before "unusually long"; 0 = no trusted history
	FromHistory bool          // silence thresholds derived from the pattern's history
}

// Derive computes the thresholds of a command from its pattern's history.
func (c Config) Derive(stats cmdhistory.Stats, ok bool) Thresholds {
	t := Thresholds{HangQuiet: c.HangQuiet, BusyQuiet: c.BusyQuiet}
	if !ok {
		return t
	}
	if stats.QuietCount >= c.AnomalyMinRuns && stats.QuietP90 > 0 {
		q := time.Duration(c.QuietFactor * float64(stats.QuietP90))
		q = max(q, c.HangQuietMin)
		t.HangQuiet, t.BusyQuiet, t.FromHistory = q, q, true
	}
	if stats.Count >= c.AnomalyMinRuns && stats.Median > 0 {
		t.Anomaly = max(time.Duration(c.AnomalyFactor*float64(stats.Median)), stats.P90)
	}
	return t
}
