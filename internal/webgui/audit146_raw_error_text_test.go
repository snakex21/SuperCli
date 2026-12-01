package webgui

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// audit-146 R1: error texts from the server and from Go are English. Every
// place the GUI shows one must go through the localizing helpers
// (toastError, errorText, setErrorText, errorEl, localizeError), which map
// known errors to catalog keys and keep the raw text only in the details or
// the tooltip. This test fails on a new raw display of an error's message or
// of a server error field.
func TestAudit146NoRawErrorTextInTheGUI(t *testing.T) {
	rawMessage := regexp.MustCompile(`\b(e|err|error|ex)\.message\b`)
	serverField := regexp.MustCompile(`(toast\(|textContent\s*=|\bel\()[^;]*\b\w+\.(\w+_error|error|login_error|usage_error|scan_error|setup_error)\b`)
	// Uses that never reach the screen as the headline, or are not English
	// server text (each with its reason).
	allowed := []string{
		`JSON.parse(e.message)`,                      // parses a structured error
		`data.error.message || data.error.type`,      // provider's message inside the localized task.errorHttp line
		`"JSON: " + e.message`,                       // the browser's own SyntaxError, in the browser's language
		`String(error.message).trim().slice(0, 512)`, // detail line under the localized preview.failed
		`no snapshots (" + error.message`,            // a note attached for the model, not UI text
		`(typeof e === "string" ? e : e && e.message) ? errorText(e)`,
		`toastError(err && err.message ? err`,
		`(c.error ? " failed" : "")`,                      // a class name
		`queueEdit.error.textContent = t("common.error")`, // the editor's error node, localized text
		`catch (e) { toast(t("common.error")); }`,         // localized text only
	}
	entries, err := fs.ReadDir(assetsFS, "assets/js")
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".js") || entry.Name() == "00b-error-text.js" {
			continue
		}
		data, err := fs.ReadFile(assetsFS, "assets/js/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
	lines:
		for i, line := range strings.Split(string(data), "\n") {
			if !rawMessage.MatchString(line) && !serverField.MatchString(line) {
				continue
			}
			if strings.Contains(line, "toastError(") || strings.Contains(line, "errorEl(") ||
				strings.Contains(line, "setErrorText(") || strings.Contains(line, "errorText(") || strings.Contains(line, "localizeError(") {
				if !rawMessage.MatchString(line) || strings.Contains(line, "toastError(e") {
					continue
				}
			}
			for _, ok := range allowed {
				if strings.Contains(line, ok) {
					continue lines
				}
			}
			bad = append(bad, entry.Name()+":"+itoa(i+1)+": "+strings.TrimSpace(line))
		}
	}
	if len(bad) > 0 {
		t.Errorf("raw error text shown in the GUI (use toastError/errorText/setErrorText/errorEl):\n%s", strings.Join(bad, "\n"))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
