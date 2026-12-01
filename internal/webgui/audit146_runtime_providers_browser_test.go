package webgui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// audit-146 D12/D13: the Model servers screen showed "REMOTE"/"LOCAL" in
// every language, and a Russian provider row cut its address and account
// count ("2 аккаунта в …") because the action labels took the width.
func TestAudit146RuntimeScopeTranslatedAndProviderRowsNotClipped(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	// A provider with a long address on an unused loopback port (offline).
	cfg := `[[providers]]
name = "serwer-lokalny-testowy"
type = "openai"
base_url = "http://127.0.0.1:9/v1/long/path/for/the/layout/check"
api_key = "test-key"
`
	if err := os.WriteFile(filepath.Join(app.dataDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"ru", "de", "pl"} {
		app.setLanguage(lang)
		var got struct {
			Kinds   string
			Clipped string
		}
		app.eval(`(async()=>{const sleep=ms=>new Promise(r=>setTimeout(r,ms));
 openPanel('runtime');for(let i=0;i<200&&!document.querySelector('#panel-content .runtime-row');i++)await sleep(50);await sleep(200);
 const kinds=[...document.querySelectorAll('#panel-content .runtime-row')].map(r=>r.textContent).join('|');
 openPanel('providers');for(let i=0;i<200&&!document.querySelector('#panel-content .list-row[data-provider]');i++)await sleep(50);await sleep(200);
 const clipped=[...document.querySelectorAll('#panel-content .list-row[data-provider] .lr-sub, #panel-content .list-row[data-provider] .lr-act button')].filter(n=>n.scrollWidth>n.clientWidth+1).map(n=>n.textContent).join('|');
 return {Kinds:kinds,Clipped:clipped};})()`, &got)
		if strings.Contains(got.Kinds, "REMOTE") || strings.Contains(got.Kinds, "LOCAL") || strings.Contains(got.Kinds, "· remote") {
			t.Errorf("%s: untranslated endpoint scope in %q", lang, got.Kinds)
		}
		if got.Clipped != "" {
			t.Errorf("%s: clipped provider row text: %q", lang, got.Clipped)
		}
	}
}
