package webgui

import "testing"

// audit-146 D4: after a language switch the reply actions kept the old
// language ("↶ Wróć tutaj" and "Kopiuj" in an English or German GUI) until
// the page was reloaded. The transcript's own buttons follow the switch.
func TestAudit146TranscriptActionsFollowLanguageSwitch(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	app.setLanguage("pl")
	var ready bool
	app.eval(`(async()=>{const p=document.querySelector('#prompt');p.value='hello audit';p.dispatchEvent(new Event('input',{bubbles:true}));document.querySelector('#send-btn').click();
 for(let i=0;i<200;i++){if(document.querySelector('#stream .msg-rewind')&&document.querySelector('#stream .msg-copy'))return true;await new Promise(r=>setTimeout(r,50));}return false;})()`, &ready)
	if !ready {
		t.Fatal("the reply did not get its rewind and copy actions")
	}
	for _, lang := range []string{"en", "de", "pl"} {
		app.setLanguage(lang)
		var got struct {
			Rewind, Copy, WantRewind, WantCopy, Aria string
		}
		app.eval(`({Rewind:document.querySelector('#stream .msg-rewind').textContent,Copy:document.querySelector('#stream .msg-copy').textContent,
 Aria:document.querySelector('#stream .msg-copy').getAttribute('aria-label'),WantRewind:'↶ '+t('workflow.rewind'),WantCopy:t('assistant.copy')})`, &got)
		if got.Rewind != got.WantRewind || got.Copy != got.WantCopy || got.Aria != got.WantCopy {
			t.Errorf("%s: rewind %q copy %q (aria %q), want %q and %q", lang, got.Rewind, got.Copy, got.Aria, got.WantRewind, got.WantCopy)
		}
	}
}
