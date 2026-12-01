package webgui

import (
	"strings"
	"testing"
)

// audit-146 reviewer items V5, V6, V13, V15, V16, V17 and V18, checked in the
// real GUI in Polish, German and Russian.
func TestAudit146ReviewerItems(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	for _, lang := range []string{"pl", "de", "ru"} {
		app.setLanguage(lang)
		var got struct {
			// V17: no preset, so no form (typed text had nowhere to go) and no Delete.
			FormShown, RemoveShown bool
			HeadFont, LabelFont    string
			// V16: the reopen switch names its default value like the others.
			ResumeVal, OffText string
			// V15: the "(next run)" hints of the Modes rows start in one column.
			HintLefts []int
			// V6: the MCP env placeholder is an example, not untranslated words.
			EnvPlaceholder string
			// V13: automatic account labels in the UI language.
			Numbered, NumberedWant string
			// V5: memory kinds, tags and capsule headings in the UI language.
			MemMeta, MemContent, MemWant string
			// V18: the active model check is labelled "Model".
			DoctorModel, ModelLabel string
		}
		app.eval(`(async()=>{const sleep=ms=>new Promise(r=>setTimeout(r,ms));
 const wait=async f=>{for(let i=0;i<200&&!f();i++)await sleep(50);await sleep(150);};
 const out={};
 openPanel('workflow');await wait(()=>document.querySelector('#panel-content .uie-form'));
 const form=document.querySelector('#panel-content .uie-form');
 out.FormShown=!!form&&form.getClientRects().length>0;
 const rm=document.querySelector('#panel-content .uie-danger');
 out.RemoveShown=!!rm&&rm.getClientRects().length>0;
 const h3=document.querySelector('#panel-content .uie-head h3'), gl=document.querySelector('#panel-content .group > .g-label');
 out.HeadFont=getComputedStyle(h3).fontFamily+'|'+getComputedStyle(h3).fontSize;
 out.LabelFont=getComputedStyle(gl).fontFamily+'|'+getComputedStyle(gl).fontSize;
 openPanel('settings');await wait(()=>[...document.querySelectorAll('#panel-content .knob-row .k-name')].some(n=>n.textContent.indexOf(t('session.resumeLast'))===0));
 const resume=[...document.querySelectorAll('#panel-content .knob-row')].find(r=>r.querySelector('.k-name').textContent.indexOf(t('session.resumeLast'))===0);
 out.ResumeVal=resume?resume.querySelector('.k-val').textContent:'(no row)';out.OffText=t('set.value.off');
 openPanel('modes');await wait(()=>document.querySelectorAll('#panel-content .modes-panel .knob-row .k-next').length>3);
 out.HintLefts=[...new Set([...document.querySelectorAll('#panel-content .modes-panel .knob-row .k-next')].filter(n=>n.textContent).map(n=>Math.round(n.getBoundingClientRect().left)))];
 openPanel('mcp');await wait(()=>document.querySelector('#panel-content textarea.field-input'));
 out.EnvPlaceholder=document.querySelector('#panel-content textarea.field-input').placeholder;
 out.Numbered=accountLabelText('account-2')+'|'+accountLabelText('default')+'|'+accountLabelText('work');
 out.NumberedWant=t('acct.numberedName').replace('{n}','2')+'|'+t('acct.defaultName')+'|work';
 renderMemoryPanel([{id:'web-session-abc',scope:'task-log',tags:['session','cross-session'],updated_at:new Date().toISOString(),
  content:'Conversation abc1234567 — started: hello\nUser: hello\nAssistant result: hi'}]);
 out.MemMeta=document.querySelector('#panel-content .list-row .lr-sub').textContent;
 out.MemContent=document.querySelector('#panel-content .list-row .lr-title').textContent;
 out.MemWant=t('mem.capsule.started').replace('{id}','abc1234567')+' hello\n'+t('mem.capsule.user')+': hello\n'+t('mem.capsule.assistant')+': hi';
 out.DoctorModel=doctorCheckLabel({Name:'model'});out.ModelLabel=t('stats.model');
 closePanel();return out;})()`, &got)
		if got.FormShown || got.RemoveShown {
			t.Errorf("%s: with no instruction preset the form (%v) or Delete (%v) is shown", lang, got.FormShown, got.RemoveShown)
		}
		if got.HeadFont != got.LabelFont {
			t.Errorf("%s: instructions heading font %q, other group headings %q", lang, got.HeadFont, got.LabelFont)
		}
		if got.ResumeVal != got.OffText {
			t.Errorf("%s: reopen-last-session value column %q, want %q", lang, got.ResumeVal, got.OffText)
		}
		if len(got.HintLefts) != 1 {
			t.Errorf("%s: next-run hints start at %v, want one column", lang, got.HintLefts)
		}
		if got.EnvPlaceholder != "DEBUG=1" {
			t.Errorf("%s: MCP env placeholder %q", lang, got.EnvPlaceholder)
		}
		if got.Numbered != got.NumberedWant || strings.Contains(got.Numbered, "account-") {
			t.Errorf("%s: account labels %q, want %q", lang, got.Numbered, got.NumberedWant)
		}
		for _, raw := range []string{"task-log", "cross-session", "session,"} {
			if strings.Contains(got.MemMeta, raw) {
				t.Errorf("%s: memory meta %q shows the raw %q", lang, got.MemMeta, raw)
			}
		}
		if got.MemContent != got.MemWant {
			t.Errorf("%s: memory summary %q, want %q", lang, got.MemContent, got.MemWant)
		}
		if got.DoctorModel != got.ModelLabel {
			t.Errorf("%s: diagnostics label for the model check %q, want %q", lang, got.DoctorModel, got.ModelLabel)
		}
	}
}
