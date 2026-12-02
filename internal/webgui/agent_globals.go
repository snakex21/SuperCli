package webgui

import (
	"time"

	"supercli/internal/agent"
	"supercli/internal/system/bgcmd"
	"supercli/internal/system/config"
)

// ApplyAgentGlobals installs the worker run limits (no-progress watchdog and
// absolute cap) and the automatic-resume setting from config.toml. Called at
// startup and after every settings save.
func ApplyAgentGlobals(tc config.TomlConfig) {
	idle, max := tc.WorkerLimitDurations()
	agent.SetWorkerLimits(idle, max)
	agent.SetWorkerTimeBudget(time.Duration(tc.TaskMaxMinutes) * time.Minute)
	agent.SetAutoResume(tc.AutoResumeWorkersOn(), tc.AutoResumePerDay)
	agent.SetBenchSlotMaxHold(time.Duration(tc.BenchSlotMaxMinutes) * time.Minute)
	// Work limits that used to be fixed numbers (config.LimitKnobs).
	agent.ApplyLimits(tc)
	// Background-command monitor thresholds (bg_* settings).
	bgcmd.Apply(tc, "")
}
