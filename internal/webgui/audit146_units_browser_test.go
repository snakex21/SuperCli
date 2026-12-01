package webgui

import (
	"strings"
	"testing"
)

// audit-146 D14-D16: sizes, durations and ages were built with English unit
// letters ("4.0KB", "0,3 s" in Russian, "4m" for minutes in the sessions
// list) and the side tabs were upper case in some languages only. Units come
// from the UI language and every language shows the same tab style.
func TestAudit146UnitsAndTabStyleFollowLanguage(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	for _, c := range []struct{ lang, kb, sec, min, age string }{
		{"ru", "кБ", "с", "мин", "мин"},
		{"pl", "KB", " s", "m", "min"},
		{"de", "KB", " s", "m", "Min"},
	} {
		app.setLanguage(c.lang)
		var got struct{ Size, Dur, Long, When, Doctor, Transform string }
		app.eval(`({Size:fmtSize(4096),Dur:fmtDuration(300),Long:fmtDuration(245000),When:fmtWhen(new Date(Date.now()-4*60000).toISOString()),
 Doctor:localizeSystemText('/data/supercli.db · 4.0KB · quick_check ok'),Transform:getComputedStyle(document.querySelector('#side-tabs button')).textTransform})`, &got)
		for _, part := range []struct{ name, text, want string }{
			{"size", got.Size, c.kb}, {"duration", got.Dur, c.sec}, {"long duration", got.Long, c.min},
			{"age", got.When, c.age}, {"diagnostics size", got.Doctor, c.kb},
		} {
			if !strings.Contains(part.text, part.want) {
				t.Errorf("%s %s = %q, want the %q unit", c.lang, part.name, part.text, part.want)
			}
		}
		if strings.Contains(got.Doctor, "4.0KB") || strings.HasSuffix(got.When, "m") {
			t.Errorf("%s: English unit left: %q / %q", c.lang, got.Doctor, got.When)
		}
		if got.Transform != "none" {
			t.Errorf("%s: side tabs text-transform %q, want sentence case in every language", c.lang, got.Transform)
		}
	}
}
