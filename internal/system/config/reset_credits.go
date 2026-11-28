package config

// AutoResetCreditsOn reports auto_reset_credits (nil = off).
func (t TomlConfig) AutoResetCreditsOn() bool {
	return t.AutoResetCredits != nil && *t.AutoResetCredits
}

// AutoResetThresholdPercent is auto_reset_threshold clamped to 1-79 (a
// banked reset only works below 80% remaining); 0 = the default 10.
func (t TomlConfig) AutoResetThresholdPercent() int {
	n := t.AutoResetThreshold
	if n <= 0 {
		return 10
	}
	if n > 79 {
		return 79
	}
	return n
}
