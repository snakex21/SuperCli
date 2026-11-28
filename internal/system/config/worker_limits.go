package config

import "time"

// WorkerLimitDurations returns worker_idle_minutes and worker_max_hours as
// durations; zero means the built-in default.
func (t TomlConfig) WorkerLimitDurations() (idle, max time.Duration) {
	if t.WorkerIdleMinutes > 0 {
		idle = time.Duration(t.WorkerIdleMinutes) * time.Minute
	}
	if t.WorkerMaxHours > 0 {
		max = time.Duration(t.WorkerMaxHours) * time.Hour
	}
	return idle, max
}

// AutoResumeWorkersOn reports auto_resume_workers (nil = off).
func (t TomlConfig) AutoResumeWorkersOn() bool {
	return t.AutoResumeWorkers != nil && *t.AutoResumeWorkers
}
