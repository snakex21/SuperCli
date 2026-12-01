package webgui

import (
	"strings"
	"testing"
)

// audit-146 R1: when Claude's model list was rejected right after a sign-in,
// the toast read "Claude model discovery rejected (HTTP 404)" in English in
// every language, with nothing to do about it. It now reads in the UI
// language, offers Retry (which scans again) and keeps the raw text under
// Details. Any other unknown English error gets a localized headline with the
// raw text only under Details. The sign-in and the scan are mocked.
func TestAudit146ErrorToastsAreLocalizedWithRetry(t *testing.T) {
	app := audit130StartApp(t, 1280, 900)
	for _, lang := range []string{"pl", "de", "ru"} {
		app.setLanguage(lang)
		var got struct {
			Text, Want, Retry, RetryWant, Detail string
			RetryText, RetryWantText, Calls      string
			Unknown, Generic, UnknownDetail      string
			Known, KnownWant                     string
		}
		app.eval(`(async()=>{const sleep=ms=>new Promise(r=>setTimeout(r,ms));const calls=[];const realJ=j;
 j=async(url,opts)=>{calls.push(url);
  if(url.indexOf('/api/claude/login')===0)return {ok:true,logged_in:true,provider:'claude',account:'default',models:[],scan_error:'Claude model discovery rejected (HTTP 404)'};
  if(url.indexOf('/api/provider/scan')===0)return {ok:true,provider:'claude',models:['claude-a','claude-b']};
  return realJ(url,opts);};
 try{
  await startClaudeLogin({});
  const box=document.querySelector('#toast');const out={};
  out.Text=box.querySelector('.toast-text').textContent;out.Want=t('error.claudeModels');
  const retry=box.querySelector('.toast-retry');out.Retry=retry?retry.textContent:'';out.RetryWant=t('error.retry');
  const det=box.querySelector('.toast-details .toast-detail');out.Detail=det?det.textContent:'';
  if(retry)retry.click();await sleep(300);
  out.RetryText=box.querySelector('.toast-text').textContent;out.RetryWantText=tn('prov.modelCount',2);
  out.Calls=calls.filter(u=>u.indexOf('/api/provider/scan')===0).join('|');
  toastError(new Error('provider verification failed: dial tcp: connection refused'));
  out.Unknown=box.querySelector('.toast-text').textContent;out.Generic=t('error.generic');
  out.UnknownDetail=(box.querySelector('.toast-detail')||{}).textContent||'';
  toastError(new Error('Failed to fetch'));out.Known=box.querySelector('.toast-text').textContent;out.KnownWant=t('error.network');
  return out;
 } finally { j=realJ; }})()`, &got)
		if got.Text != got.Want || strings.Contains(got.Text, "discovery") {
			t.Errorf("%s: model list toast %q, want %q", lang, got.Text, got.Want)
		}
		if got.Retry != got.RetryWant {
			t.Errorf("%s: retry button %q, want %q", lang, got.Retry, got.RetryWant)
		}
		if got.Detail != "Claude model discovery rejected (HTTP 404)" {
			t.Errorf("%s: details %q, want the raw text", lang, got.Detail)
		}
		if got.Calls != "/api/provider/scan?name=claude" || got.RetryText != got.RetryWantText {
			t.Errorf("%s: retry scanned %q and showed %q, want one scan and %q", lang, got.Calls, got.RetryText, got.RetryWantText)
		}
		if got.Unknown != got.Generic || got.UnknownDetail != "provider verification failed: dial tcp: connection refused" {
			t.Errorf("%s: unknown error toast %q (details %q), want %q with the raw text in details", lang, got.Unknown, got.UnknownDetail, got.Generic)
		}
		if got.Known != got.KnownWant {
			t.Errorf("%s: network error toast %q, want %q", lang, got.Known, got.KnownWant)
		}
	}
}
