package claudeauth

import (
	"net/http"

	"supercli/internal/account/authpage"
)

// claudeAccent is Claude's brand colour on the shared callback page.
const claudeAccent = "#e8763d"

// writeCallbackPage serves the shared SuperCli sign-in page (same design as
// ChatGPT's) in the app's UI language; a successful page closes its tab.
func writeCallbackPage(w http.ResponseWriter, opts Options, success bool, status int) {
	authpage.Write(w, authpage.Page{Language: opts.Language, Provider: "Claude", Accent: claudeAccent, Success: success}, status)
}
