package webgui

import "testing"

// audit-146 D6: Zużycie's session details read "dostawca", "tokeny
// wejściowe"… next to "Tokeny dziś", and About's diagnostics listed
// "dostawca" among capitalised checks: shared lower-case catalog labels.
// Every label in both lists is shown with a capital first letter.
func TestAudit146UsageAndDiagnosticsLabelsStartCapitalised(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	app.setLanguage("pl")
	var bad []string
	app.eval(`(async()=>{const sleep=ms=>new Promise(r=>setTimeout(r,ms));const out=[];
 const shown=n=>{const s=n.textContent.trim();if(!s)return true;const c=s[0];if(c!==c.toLocaleLowerCase()||c===c.toLocaleUpperCase())return c===c.toLocaleUpperCase();return getComputedStyle(n,'::first-letter').textTransform==='uppercase';};
 openPanel('usage');for(let i=0;i<200&&!document.querySelector('#panel-content .usage-fact-label');i++)await sleep(50);
 const facts=[...document.querySelectorAll('#panel-content .usage-fact-label')];if(facts.length<5)out.push('usage details not rendered');
 facts.forEach(n=>{if(!shown(n))out.push('usage: '+n.textContent);});
 openPanel('about');for(let i=0;i<300&&!document.querySelector('#panel-content .doctor-row');i++)await sleep(50);
 const rows=[...document.querySelectorAll('#panel-content .doctor-row > span:first-child')];if(rows.length<5)out.push('diagnostics not rendered');
 rows.forEach(n=>{if(!shown(n))out.push('about: '+n.textContent);});
 return out;})()`, &bad)
	if len(bad) > 0 {
		t.Fatalf("labels shown lower-case: %q", bad)
	}
}
