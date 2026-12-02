package webgui

import (
	"strconv"
	"time"

	"supercli/internal/system/bgcmd"
	"supercli/internal/system/config"
)

// bgKnobFields maps a bg_* knob to its config field (*int or *float64),
// whether it is a float, and its default as text.
func bgKnobFields(c *config.TomlConfig, key string) (dst any, float bool, def string) {
	d := bgcmd.DefaultConfig()
	switch key {
	case "bg_command_max_hours":
		return &c.BgCommandMaxHours, false, strconv.Itoa(int(d.Ceiling / time.Hour))
	case "bg_hang_minutes":
		return &c.BgHangMinutes, false, strconv.Itoa(int(d.HangQuiet / time.Minute))
	case "bg_hang_min_minutes":
		return &c.BgHangMinMinutes, false, strconv.Itoa(int(d.HangQuietMin / time.Minute))
	case "bg_busy_minutes":
		return &c.BgBusyMinutes, false, strconv.Itoa(int(d.BusyQuiet / time.Minute))
	case "bg_anomaly_min_runs":
		return &c.BgAnomalyMinRuns, false, strconv.Itoa(d.AnomalyMinRuns)
	case "bg_quiet_factor":
		return &c.BgQuietFactor, true, formatKnobFloat(d.QuietFactor)
	case "bg_idle_cpu_percent":
		return &c.BgIdleCPUPercent, true, formatKnobFloat(d.IdleCPUPercent)
	case "bg_busy_cpu_percent":
		return &c.BgBusyCPUPercent, true, formatKnobFloat(d.BusyCPUPercent)
	case "bg_anomaly_factor":
		return &c.BgAnomalyFactor, true, formatKnobFloat(d.AnomalyFactor)
	}
	return nil, false, ""
}

func formatKnobFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// bgKnob renders a bg_* knob like intKnob (zero = default).
func bgKnob(c *config.TomlConfig, key string) (value, source, raw string) {
	dst, float, def := bgKnobFields(c, key)
	if !float {
		return intKnob(*dst.(*int), def)
	}
	v := *dst.(*float64)
	if v == 0 {
		return "default (" + def + ")", "default", ""
	}
	return formatKnobFloat(v), "manual", formatKnobFloat(v)
}
