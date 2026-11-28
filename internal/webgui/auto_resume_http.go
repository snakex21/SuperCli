package webgui

import (
	"encoding/json"
	"net/http"
	"strings"

	"supercli/internal/agent"
)

// handleAutoResume shows and changes a conversation's grant for automatic
// worker resumes (auto_resume_workers). GET ?session= returns
// {"enabled","granted","per_day"}; POST {"session","granted"} sets it: the
// user's own toggle in the worker panel.
func (s *Server) handleAutoResume(w http.ResponseWriter, r *http.Request) {
	store, err := s.eng.sessionStore()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	sid := strings.TrimSpace(r.URL.Query().Get("session"))
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var req struct {
			Session string `json:"session"`
			Granted *bool  `json:"granted"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Granted == nil || strings.TrimSpace(req.Session) == "" {
			http.Error(w, "session and granted are required", http.StatusBadRequest)
			return
		}
		sid = strings.TrimSpace(req.Session)
		if err := store.SetAutoResumeGrant(r.Context(), sid, *req.Granted); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if sid == "" {
		http.Error(w, "session is required", http.StatusBadRequest)
		return
	}
	granted, err := store.AutoResumeGrant(r.Context(), sid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	enabled, perDay := agent.AutoResumeSettings()
	writeJSON(w, map[string]any{"enabled": enabled, "granted": granted, "per_day": perDay})
}

// handleBenchSlot reports who holds a conversation's bench slot:
// {"holder","since_ms","max_ms"} (holder "" = free).
func (s *Server) handleBenchSlot(w http.ResponseWriter, r *http.Request) {
	sid := strings.TrimSpace(r.URL.Query().Get("session"))
	if sid == "" {
		http.Error(w, "session is required", http.StatusBadRequest)
		return
	}
	st := agent.BenchSlotOf(sid)
	out := map[string]any{"holder": st.Holder, "max_ms": st.MaxHold.Milliseconds()}
	if st.Holder != "" {
		out["since_ms"] = st.Since.UnixMilli()
	}
	writeJSON(w, out)
}
