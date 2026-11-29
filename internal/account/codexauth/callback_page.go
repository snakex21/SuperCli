package codexauth

import (
	"net/http"
	"strings"

	"supercli/internal/account/authpage"
	"supercli/internal/system/uilang"
)

// chatGPTAccent is ChatGPT's colour on the shared callback page.
const chatGPTAccent = "#34d399"

// writeCallbackPage serves the shared SuperCli sign-in page (same design as
// Claude's) in the UI language. detail is the provider's OAuth error text
// on a failed sign-in (escaped by the page).
func writeCallbackPage(w http.ResponseWriter, opts Options, success bool, detail string) {
	lang := opts.Language
	if strings.TrimSpace(lang) == "" {
		lang = uilang.Resolve("")
	}
	status := http.StatusOK
	if !success {
		status = http.StatusBadRequest
	}
	authpage.Write(w, authpage.Page{Language: lang, Provider: "ChatGPT", Accent: chatGPTAccent, Success: success, Detail: detail}, status)
}
