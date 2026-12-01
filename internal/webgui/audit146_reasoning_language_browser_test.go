package webgui

import "testing"

// audit-146 D11: the reasoning button in the top bar kept the label of the
// language it was first drawn in ("auto" in a Russian or German GUI, where
// the catalog says "авто" / "Auto") until the model state changed.
func TestAudit146ReasoningLabelFollowsLanguageSwitch(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	app.setLanguage("pl")
	var ready bool
	app.eval(`(async()=>{for(let i=0;i<200;i++){if(typeof lastReasoningState!=='undefined'&&lastReasoningState)return true;await new Promise(r=>setTimeout(r,50));}return false;})()`, &ready)
	if !ready {
		t.Fatal("reasoning state never rendered")
	}
	for _, lang := range []string{"ru", "de", "en"} {
		app.setLanguage(lang)
		var got struct{ Shown, Want string }
		app.eval(`({Shown:document.querySelector('#reasoning-level').textContent,Want:(lastReasoningState&&lastReasoningState.configured)?document.querySelector('#reasoning-level').textContent:t('model.auto')})`, &got)
		if got.Shown != got.Want {
			t.Errorf("%s: reasoning button shows %q, want %q", lang, got.Shown, got.Want)
		}
	}
}
