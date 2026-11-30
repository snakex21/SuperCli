package webgui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"supercli/internal/account/claudeauth"
	"supercli/internal/account/rotation"
	"supercli/internal/llm"
	"supercli/internal/system/browser"
	"supercli/internal/system/config"
)

// Login holds a single cancellable request until the OAuth callback arrives.
// The UI receives completion directly instead of polling an account endpoint.
func (s *Server) handleClaudeLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	language := r.URL.Query().Get("lang")
	if language == "" {
		language = s.eng.tomlConfig().Language
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	// ?account=<label> signs in again into a saved account; ?add=1 adds one
	// more account (never overwriting another); neither = the active account.
	label := claudeauth.ActiveAccount(s.eng.dataDir)
	if r.URL.Query().Get("add") == "1" {
		label = claudeauth.NewAccountLabel(s.eng.dataDir)
	} else if requested := strings.TrimSpace(r.URL.Query().Get("account")); requested != "" {
		label = requested
	}
	mgr := claudeauth.NewManagerFor(s.eng.dataDir, label, claudeauth.Options{Language: language, ReturnURL: scheme + "://" + r.Host + "/"})
	if err := mgr.Login(r.Context(), browser.Open); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The same Claude account signed in again under a new label replaces its
	// earlier login (the label, and whether it is active, stay).
	mgr = s.mergeDuplicateClaudeLogin(mgr)
	pm := s.eng.providerManager()
	name, err := pm.EnsureClaudeProvider()
	if err != nil {
		writeJSON(w, map[string]any{"ok": true, "logged_in": true, "account": mgr.Label(), "setup_error": "Claude login saved; provider setup failed"})
		return
	}
	response := map[string]any{"ok": true, "logged_in": true, "provider": name, "account": mgr.Label()}
	if name != "" {
		scan := pm.ScanProvider(name, s.eng.caps)
		response["models"] = scan.Models
		if scan.Err != nil {
			response["scan_error"] = scan.Err.Error()
		}
	}
	// A new sign-in starts clean: the previous login's failure ("session
	// expired") is dropped and the usage is fetched now for this login.
	usage, usageErr := mgr.RefreshUsage(r.Context())
	s.eng.subUsage.NoteClaudeResult(mgr.Identity(), usageErr)
	if usageErr == nil {
		response["usage"] = usage
	} else {
		response["usage_error"] = usageErr.Error()
	}
	writeJSON(w, response)
}

func (s *Server) handleClaudeAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, s.claudeAccountView())
}

func (s *Server) claudeAccountView() map[string]any {
	return s.claudeAccountViewFor(claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{}))
}

// claudeAccountViewFor is one account's state, usage and the Claude provider.
func (s *Server) claudeAccountViewFor(mgr *claudeauth.Manager) map[string]any {
	loggedIn := mgr.LoggedIn()
	out := map[string]any{"logged_in": loggedIn, "account": mgr.Label(), "email": mgr.Email(),
		"active": mgr.Label() == claudeauth.ActiveAccount(s.eng.dataDir)}
	state, until := claudeRotationState(s.eng.dataDir, mgr)
	out["rotation"] = state
	if !until.IsZero() {
		out["limited_until"] = until
	}
	if !loggedIn {
		// A login the server no longer renews: say so and keep the last
		// snapshot visible (marked stale) until the user signs in again.
		if mgr.SessionExpired() {
			out["session_expired"] = true
			out["usage_error"] = claudeauth.ErrSessionExpired.Error()
			if usage := mgr.Usage(); usage != nil {
				out["usage"] = expiredClaudeUsage(*usage)
			}
		}
		return out
	}
	if at := mgr.TokenExpiresAt(); !at.IsZero() {
		out["token_expires_at"] = at
	}
	out["usage"] = mgr.Usage()
	for _, p := range s.eng.providerManager().ListConfigured(s.eng.caps) {
		if p.Type != config.ProviderClaude {
			continue
		}
		out["provider"] = p.Name
		models := []string{}
		for _, m := range p.Models {
			models = append(models, m.ID)
		}
		out["models"] = models
		_, active, _ := s.eng.RuntimeSelection()
		out["active_model"] = active
		break
	}
	return out
}

func (s *Server) handleClaudeUsage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mgr := s.claudeManagerFromRequest(r)
	_, err := mgr.RefreshUsage(r.Context())
	s.writeClaudeRefreshResult(w, mgr, err)
}

// handleClaudeRefresh is the account's "refresh token" action: it renews the
// OAuth access token now (rotating the refresh token) and then re-reads the
// subscription usage with it. A rejected refresh token answers with
// session_expired so the UI offers a new sign-in.
func (s *Server) handleClaudeRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	mgr := s.claudeManagerFromRequest(r)
	_, err := mgr.AccessToken(ctx, true)
	if err == nil {
		_, err = mgr.RefreshUsage(ctx)
	}
	s.writeClaudeRefreshResult(w, mgr, err)
}

// writeClaudeRefreshResult answers a user-requested refresh with the account
// view (numbers to patch in place) and records the outcome for statistics.
func (s *Server) writeClaudeRefreshResult(w http.ResponseWriter, mgr *claudeauth.Manager, err error) {
	s.eng.subUsage.NoteClaudeResult(mgr.Identity(), err)
	out := s.claudeAccountViewFor(mgr)
	out["ok"] = err == nil
	if err != nil {
		out["usage_error"] = err.Error()
	}
	writeJSON(w, out)
}

// expiredClaudeUsage marks every window of a snapshot as stale: values from a
// login that can no longer be renewed are last-known, never current.
func expiredClaudeUsage(usage claudeauth.UsageSnapshot) claudeauth.UsageSnapshot {
	usage.Stale = true
	usage.Windows = append([]claudeauth.UsageWindow(nil), usage.Windows...)
	for i := range usage.Windows {
		usage.Windows[i].Stale = true
	}
	return usage
}

func (s *Server) handleClaudeLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	mgr := s.claudeManagerFromRequest(r)
	if err := mgr.Logout(); err != nil {
		http.Error(w, "could not remove Claude credentials from the portable data directory", http.StatusInternalServerError)
		return
	}
	// Another saved account takes over (ActiveAccount falls back); the
	// provider is not rebuilt: its token source resolves the active account
	// on every request.
	writeJSON(w, map[string]any{"ok": true, "account": mgr.Label(), "active": claudeauth.ActiveAccount(s.eng.dataDir)})
}

// claudeManagerFromRequest names the account of an action: {"account": label}
// in a JSON body or ?account=; none = the active account.
func (s *Server) claudeManagerFromRequest(r *http.Request) *claudeauth.Manager {
	label := strings.TrimSpace(r.URL.Query().Get("account"))
	if label == "" && r.Body != nil {
		var req struct {
			Account string `json:"account"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req)
		label = strings.TrimSpace(req.Account)
	}
	if label == "" {
		return claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{})
	}
	return claudeauth.NewManagerFor(s.eng.dataDir, label, claudeauth.Options{})
}

// handleClaudeAccounts lists every saved Claude account (Accounts panel):
// each with its state and usage, and which one is active.
func (s *Server) handleClaudeAccounts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	labels, err := claudeauth.ListAccounts(s.eng.dataDir)
	if err != nil {
		http.Error(w, "could not list Claude accounts", http.StatusInternalServerError)
		return
	}
	accounts := []map[string]any{}
	for _, label := range labels {
		mgr := claudeauth.NewManagerFor(s.eng.dataDir, label, claudeauth.Options{})
		view := s.claudeAccountViewFor(mgr)
		if mgr.LoggedIn() {
			if failure := s.eng.subUsage.LastClaudeError(mgr.Identity()); failure != "" {
				view["usage_error"] = failure
			}
		}
		accounts = append(accounts, view)
	}
	active := ""
	if len(labels) > 0 {
		active = claudeauth.ActiveAccount(s.eng.dataDir)
	}
	writeJSON(w, map[string]any{"accounts": accounts, "active": active})
}

// claudeRotationState is an account's place in the request rotation:
// "rotation", "limited" (until a reset or a 429 cooldown), "reauth" (needs a
// new sign-in) or "excluded" (switched off by the user).
func claudeRotationState(dataDir string, mgr *claudeauth.Manager) (string, time.Time) {
	now := time.Now()
	if !mgr.LoggedIn() {
		return "reauth", time.Time{}
	}
	if rotation.Excluded(dataDir, rotation.Claude)[mgr.Label()] {
		return "excluded", time.Time{}
	}
	if until, ok := llm.AccountCooldown(llm.ClaudeCooldownKey(mgr.Label()), now); ok {
		return "limited", until
	}
	if until, limited := mgr.UnavailableUntil(now); limited {
		return "limited", until
	}
	return "rotation", time.Time{}
}

// handleClaudeRotation switches a Claude account out of or back into the
// rotation ({"account", "excluded"}); the next request uses the new set.
func (s *Server) handleClaudeRotation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Account  string `json:"account"`
		Excluded bool   `json:"excluded"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req); err != nil || strings.TrimSpace(req.Account) == "" {
		http.Error(w, "account is required", http.StatusBadRequest)
		return
	}
	if err := rotation.SetExcluded(s.eng.dataDir, rotation.Claude, strings.TrimSpace(req.Account), req.Excluded); err != nil {
		http.Error(w, "could not save the rotation", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// handleClaudeActivate makes a saved Claude account the one used for
// requests ({"account": label}); the next request uses it.
func (s *Server) handleClaudeActivate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Account string `json:"account"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req); err != nil || strings.TrimSpace(req.Account) == "" {
		http.Error(w, "account is required", http.StatusBadRequest)
		return
	}
	if err := claudeauth.SetActiveAccount(s.eng.dataDir, req.Account); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "active": claudeauth.ActiveAccount(s.eng.dataDir)})
}

// mergeDuplicateClaudeLogin: a sign-in into a new label for a Claude account
// that is already saved under another label moves the fresh tokens to that
// label and drops the new one, so one Claude account is listed once.
func (s *Server) mergeDuplicateClaudeLogin(mgr *claudeauth.Manager) *claudeauth.Manager {
	uuid := mgr.AccountUUID()
	if uuid == "" {
		return mgr
	}
	labels, _ := claudeauth.ListAccounts(s.eng.dataDir)
	for _, label := range labels {
		if label == mgr.Label() {
			continue
		}
		other := claudeauth.NewManagerFor(s.eng.dataDir, label, claudeauth.Options{})
		if other.AccountUUID() != uuid {
			continue
		}
		if err := mgr.MoveTo(other); err != nil {
			return mgr
		}
		return other
	}
	return mgr
}
