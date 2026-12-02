package webgui

import (
	"testing"

	"supercli/internal/system/config"
)

// The work limits that used to be fixed numbers are settings: each has a
// default shown in the panel, takes a number, resets with "" and refuses a
// value above its maximum.
func TestLimitKnobsAreSettings(t *testing.T) {
	keys := map[string]bool{}
	for _, d := range knobDefs() {
		keys[d.key] = true
	}
	for _, k := range config.LimitKnobs() {
		if !keys[k.Key] {
			t.Fatalf("%s is not in the settings panel", k.Key)
		}
		var c config.TomlConfig
		if v, src, _ := knobValue(&c, k.Key); src != "default" || v == "" || knobDefault(k.Key) == "" {
			t.Fatalf("%s default: %q %q %q", k.Key, v, src, knobDefault(k.Key))
		}
		if err := knobSet(&c, k.Key, "7"); err != nil || *k.Ptr(&c) != 7 || k.Effective(c) != 7 {
			t.Fatalf("%s set 7: %v %d", k.Key, err, *k.Ptr(&c))
		}
		if err := knobSet(&c, k.Key, ""); err != nil || *k.Ptr(&c) != 0 || k.Effective(c) != k.Default {
			t.Fatalf("%s reset: %v %d", k.Key, err, *k.Ptr(&c))
		}
		if err := knobSet(&c, k.Key, "-1"); err == nil {
			t.Fatalf("%s accepted -1", k.Key)
		}
	}
	var c config.TomlConfig
	if err := knobSet(&c, "loop_error_share_percent", "150"); err == nil {
		t.Fatal("loop_error_share_percent accepted 150%")
	}
}
