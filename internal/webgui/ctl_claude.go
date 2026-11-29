package webgui

import (
	"context"
	"net/http"
	"time"

	"supercli/internal/account/claudeauth"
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
	mgr := claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{Language: language, ReturnURL: scheme + "://" + r.Host + "/"})
	if err := mgr.Login(r.Context(), browser.Open); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pm := s.eng.providerManager()
	name, err := pm.EnsureClaudeProvider()
	if err != nil {
		writeJSON(w, map[string]any{"ok": true, "logged_in": true, "setup_error": "Claude login saved; provider setup failed"})
		return
	}
	response := map[string]any{"ok": true, "logged_in": true, "provider": name}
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
	mgr := claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{})
	loggedIn := mgr.LoggedIn()
	out := map[string]any{"logged_in": loggedIn}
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
	_, err := claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{}).RefreshUsage(r.Context())
	s.writeClaudeRefreshResult(w, err)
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
	mgr := claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{})
	_, err := mgr.AccessToken(ctx, true)
	if err == nil {
		_, err = mgr.RefreshUsage(ctx)
	}
	s.writeClaudeRefreshResult(w, err)
}

// writeClaudeRefreshResult answers a user-requested refresh with the account
// view (numbers to patch in place) and records the outcome for statistics.
func (s *Server) writeClaudeRefreshResult(w http.ResponseWriter, err error) {
	s.eng.subUsage.NoteClaudeResult(claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{}).Identity(), err)
	out := s.claudeAccountView()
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
	if err := claudeauth.NewManager(s.eng.dataDir, claudeauth.Options{}).Logout(); err != nil {
		http.Error(w, "could not remove Claude credentials from the portable data directory", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}
