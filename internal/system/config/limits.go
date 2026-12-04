package config

// Work limits that used to be fixed numbers in code. Each is an integer
// setting in config.toml where 0 (or absent) means the built-in default. The
// GUI settings panel and the TUI /settings panel list them from this table,
// so a new limit is one row here plus its translated label and description.

// LimitKnob is one integer work-limit setting.
type LimitKnob struct {
	Key     string // config.toml key
	Default int    // value used when the setting is 0
	Max     int    // largest accepted value (0 = no upper bound)
	Group   string // GUI settings group ("agent", "darwin", "safety")
	// Desc is the English description the GUI API returns (labels and
	// descriptions shown to people come from the locale catalogs).
	Desc  string
	field func(*TomlConfig) *int
}

// CatalogKey is the TUI catalog key of the setting's label or desc.
func (k LimitKnob) CatalogKey(part string) string { return "tui.setting_" + k.Key + "." + part }

// Ptr returns the setting's field in c.
func (k LimitKnob) Ptr(c *TomlConfig) *int { return k.field(c) }

// Effective is the value in force: the setting, or the default when unset.
func (k LimitKnob) Effective(c TomlConfig) int {
	if v := *k.field(&c); v > 0 {
		if k.Max > 0 && v > k.Max {
			return k.Max
		}
		return v
	}
	return k.Default
}

// Built-in defaults of the limits (the agent and llm packages read the
// effective values through LimitValue).
const (
	DefaultLoopEscalationResumes = 2
	DefaultLoopWindowSteps       = 30
	DefaultLoopWindowDistinct    = 2
	DefaultLoopErrorSharePercent = 50
	DefaultAutoStopPerDay        = 1
	DefaultAutoResumeFailedDay   = 2
	DefaultBenchSlotWaitMinutes  = 5
	DefaultBenchSlotIdleMinutes  = 3
	DefaultFastModeRetryMinutes  = 60
	DefaultDarwinMaxSteps        = 30
	DefaultDarwinMaxMinutes      = 10
)

// LimitKnobs lists the limit settings in their settings-panel order.
func LimitKnobs() []LimitKnob {
	return []LimitKnob{
		{"loop_escalation_resumes", DefaultLoopEscalationResumes, 0, "agent",
			"automatic resumes of a worker paused on a suspected loop, per task; real progress (file changes or new evidence) since the last pause resets the count; 0 = default 2",
			func(c *TomlConfig) *int { return &c.LoopEscalationResumes }},
		{"loop_window_steps", DefaultLoopWindowSteps, 0, "agent",
			"loop detection window in steps; long runs widen it to a tenth of their steps so far; 0 = default 30",
			func(c *TomlConfig) *int { return &c.LoopWindowSteps }},
		{"loop_window_distinct", DefaultLoopWindowDistinct, 0, "agent",
			"a window with no file change and at most this many distinct (call, result) combinations counts as a loop; 0 = default 2",
			func(c *TomlConfig) *int { return &c.LoopWindowDistinct }},
		{"loop_error_share_percent", DefaultLoopErrorSharePercent, 100, "agent",
			"a window with no file change where the same error is at least this % of the steps counts as a loop; 0 = default 50",
			func(c *TomlConfig) *int { return &c.LoopErrorSharePercent }},
		{"auto_resume_failed_per_day", DefaultAutoResumeFailedDay, 0, "agent",
			"an automatic turn may resume a worker that ended with an error (a broken connection, a server error or a failed task; it is told which) at most this many times per worker per day; 0 = default 2",
			func(c *TomlConfig) *int { return &c.AutoResumeFailedPerDay }},
		{"auto_stop_per_day", DefaultAutoStopPerDay, 0, "agent",
			"an automatic turn may stop a running worker when a watchdog or loop alert supports it, at most this many times per worker per day; 0 = default 1",
			func(c *TomlConfig) *int { return &c.AutoStopPerDay }},
		{"bench_slot_wait_minutes", DefaultBenchSlotWaitMinutes, 0, "agent",
			"longest wait of a bench_slot acquire, and of another worker's heavy command while the slot is held, before it returns with the queue position so the worker can do other work; 0 = default 5",
			func(c *TomlConfig) *int { return &c.BenchSlotWaitMinutes }},
		{"bench_slot_idle_minutes", DefaultBenchSlotIdleMinutes, 0, "agent",
			"the bench slot is released after its holder runs no heavy command for this many minutes; 0 = default 3",
			func(c *TomlConfig) *int { return &c.BenchSlotIdleMinutes }},
		{"darwin_max_steps", DefaultDarwinMaxSteps, 0, "darwin",
			"step budget of one Darwin candidate; reaching it ends the candidate with its work so far; 0 = default 30",
			func(c *TomlConfig) *int { return &c.DarwinMaxSteps }},
		{"darwin_max_minutes", DefaultDarwinMaxMinutes, 0, "darwin",
			"time budget of one Darwin run in minutes; 0 = default 10",
			func(c *TomlConfig) *int { return &c.DarwinMaxMinutes }},
		{"fast_mode_retry_minutes", DefaultFastModeRetryMinutes, 0, "safety",
			"after the backend rejects Codex fast mode for a model, it is off for that model for this many minutes, then tried again; 0 = default 60",
			func(c *TomlConfig) *int { return &c.FastModeRetryMinutes }},
	}
}

// LimitKnobByKey finds a limit setting.
func LimitKnobByKey(key string) (LimitKnob, bool) {
	for _, k := range LimitKnobs() {
		if k.Key == key {
			return k, true
		}
	}
	return LimitKnob{}, false
}

// LimitValue is the effective value of a limit setting in c (the default
// for an unknown key is 0).
func (c TomlConfig) LimitValue(key string) int {
	if k, ok := LimitKnobByKey(key); ok {
		return k.Effective(c)
	}
	return 0
}
