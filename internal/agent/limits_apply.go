package agent

import (
	"sync/atomic"
	"time"

	"supercli/internal/llm"
	"supercli/internal/system/config"
)

// Work limits that used to be fixed numbers (config.LimitKnobs). They are
// process-wide like the worker watchdog limits: ApplyLimits installs them at
// startup and after every settings save; tests set them directly.
var limits atomic.Pointer[config.TomlConfig]

// ApplyLimits installs the work-limit settings of tc.
func ApplyLimits(tc config.TomlConfig) {
	c := tc
	limits.Store(&c)
	llm.SetFastModeRetry(time.Duration(c.LimitValue("fast_mode_retry_minutes")) * time.Minute)
}

// LimitValue is the effective value of a limit setting (other packages:
// darwin).
func LimitValue(key string) int { return limitValue(key) }

// limitValue is the effective value of a limit setting.
func limitValue(key string) int {
	c := limits.Load()
	if c == nil {
		return config.TomlConfig{}.LimitValue(key)
	}
	return c.LimitValue(key)
}
