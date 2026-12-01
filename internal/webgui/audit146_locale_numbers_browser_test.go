package webgui

import (
	"strings"
	"testing"
)

// audit146StaleFormatProbe lists visible text that still has the number
// format of another language: "0.3 s" or "4.0 KB" (English decimals) in a
// language with a decimal comma, "0,3 s" in English, and English thousands
// ("16,384") anywhere else. Only numbers followed by a unit count, so
// versions ("1.0.45"), file and model names are not matched.
const audit146StaleFormatProbe = `((lang)=>{
 const unit='(?:s|ms|min|h|KB|MB|GB|kB|B|tok/s|tok|k|%)';
 const dot=new RegExp('(^|[^\\d.,])\\d+\\.\\d+\\s?'+unit+'(?![\\w.])','u');
 const comma=new RegExp('(^|[^\\d.,])\\d+,\\d+\\s?'+unit+'(?![\\w.])','u');
 const thousands=/(^|[^\d.,])\d{1,3},\d{3}(?![\d,])/u;
 const decimalComma=new Intl.NumberFormat(lang).format(1.5).indexOf(',')>=0;
 const bad=[];
 const walker=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT);
 for(let n=walker.nextNode();n;n=walker.nextNode()){
  const p=n.parentElement;if(!p||!n.nodeValue.trim())continue;
  if(p.closest('script,style,textarea,pre,code,.msg-body,.md,.assistant-text,.user-text,[contenteditable]'))continue;
  if(!p.getClientRects().length)continue;
  const s=n.nodeValue;
  if((decimalComma&&dot.test(s))||(!decimalComma&&comma.test(s))||(lang!=='en'&&thousands.test(s)))bad.push(s.trim().slice(0,80));
 }
 return bad;})`

// audit-146 R2: after a language switch the composer status kept the old
// number format ("Gotowe · 0,3 s" in English) until the next reply. Every
// visible formatted number, size and duration now re-renders on a switch.
// The test makes a reply, opens the statistics and the About section (sizes),
// switches through languages with different separators and checks the whole
// visible page for a format of the previous language.
func TestAudit146LanguageSwitchLeavesNoStaleNumberFormat(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	app.setLanguage("en")
	var ok bool
	app.eval(`(async()=>{const sleep=ms=>new Promise(r=>setTimeout(r,ms));
 const p=document.querySelector('#prompt');p.value='hello numbers';p.dispatchEvent(new Event('input',{bubbles:true}));document.querySelector('#send-btn').click();
 for(let i=0;i<200&&(typeof streaming==='undefined'||streaming||!/\d/.test(document.querySelector('#run-status').textContent));i++)await sleep(50);
 const s=document.querySelector('#shell');if(s.classList.contains('sidebar-hidden'))document.querySelector('#toggle-sidebar').click();
 const tab=document.querySelector('#side-tabs button[data-tab="stats"]');if(tab)tab.click();await sleep(500);return true;})()`, &ok)
	for _, section := range []string{"", "about", "usage", "files", "memory"} {
		if section != "" {
			app.eval(`(async()=>{openPanel(`+jsString(section)+`);await new Promise(r=>setTimeout(r,1200));return true;})()`, &ok)
		}
		prev := "en"
		for _, lang := range []string{"pl", "en", "de", "en", "ru", "fr", "en"} {
			app.setLanguage(lang)
			app.eval(`new Promise(r=>setTimeout(()=>r(true),400))`, &ok)
			var bad []string
			app.eval(audit146StaleFormatProbe+`(`+jsString(lang)+`)`, &bad)
			if len(bad) > 0 {
				where := section
				if where == "" {
					where = "main view"
				}
				t.Errorf("%s, %s → %s: text in the previous language's number format: %s", where, prev, lang, strings.Join(bad, " | "))
			}
			prev = lang
		}
	}
}
