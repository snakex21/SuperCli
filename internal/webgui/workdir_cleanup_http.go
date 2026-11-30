package webgui

import (
	"context"
	"errors"
	"net/http"
	"time"

	"supercli/internal/housekeeping"
	"supercli/internal/maintenance"
	"supercli/internal/system/config"
)

// workdirBusy reports a running or created worker or an active chat run in
// this process: work folders are never cleaned meanwhile.
func (e *Engine) workdirBusy() bool {
	if e == nil {
		return true
	}
	e.sessionRunMu.Lock()
	runs := len(e.sessionRuns)
	e.sessionRunMu.Unlock()
	if runs > 0 {
		return true
	}
	if e.workers != nil {
		for _, w := range e.workers.List() {
			if st := w.Snapshot().Status; st == "running" || st == "created" {
				return true
			}
		}
	}
	return false
}

// workdirRoots: the data directory plus every project with a recorded
// conversation and the current workspace.
func (e *Engine) workdirRoots(ctx context.Context) ([]housekeeping.WorkdirRoot, error) {
	projects := []string{e.Home()}
	store, err := e.sessionStore()
	if err != nil {
		return nil, err
	}
	cwds, err := store.HistoryWorkspaces(ctx)
	if err != nil {
		return nil, err
	}
	return housekeeping.WorkdirRoots(e.DataDir(), append(projects, cwds...)), nil
}

// handleWorkdirCleanup is the "Clean now" button of the work-folder settings.
//
//	GET  /api/housekeeping/workdirs -> dry run: what would be removed
//	POST /api/housekeeping/workdirs -> remove it (409 while a worker or
//	                                   conversation runs)
//
// Both use the configured retention (workdir_max_age_days, default 7).
func (s *Server) handleWorkdirCleanup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.eng.DataDir() == "" {
		http.Error(w, "no application data directory", http.StatusServiceUnavailable)
		return
	}
	global, _ := config.FindTomlPaths(s.eng.DataDir(), s.eng.Home())
	tc, err := config.LoadToml(global)
	if err != nil {
		http.Error(w, "load config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	c := tc.Housekeeping.Defaults()
	maxAge, ok := housekeeping.WorkdirMaxAge(c.WorkdirMaxAgeDays)
	out := map[string]any{"max_age_days": c.WorkdirMaxAgeDays, "disabled": !ok, "busy": s.eng.workdirBusy() || maintenance.IdleFor(time.Time{}) == 0}
	if !ok {
		out["entries"], out["total_bytes"] = []housekeeping.WorkdirEntry{}, 0
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	roots, err := s.eng.workdirRoots(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	var rep housekeeping.WorkdirReport
	if r.Method == http.MethodGet {
		rep = housekeeping.PreviewWorkdirs(ctx, roots, time.Now(), maxAge)
	} else {
		busy := func() bool { return s.eng.workdirBusy() }
		var cleanErr error = housekeeping.ErrWorkdirBusy
		// The portable lease also keeps other SuperCli processes' runs and the
		// daily pass out; a run that starts meanwhile cancels the cleanup.
		ran := !busy() && maintenance.WhilePortableIdle(ctx, s.eng.DataDir(), func(idle context.Context) {
			rep, cleanErr = housekeeping.CleanWorkdirs(idle, roots, time.Now(), maxAge, busy)
		})
		if !ran || errors.Is(cleanErr, housekeeping.ErrWorkdirBusy) || errors.Is(cleanErr, context.Canceled) {
			out["busy"] = true
			out["removed"], out["freed_bytes"] = rep.Removed, rep.FreedBytes
			writeJSONStatus(w, http.StatusConflict, out)
			return
		}
		if cleanErr != nil {
			http.Error(w, cleanErr.Error(), http.StatusInternalServerError)
			return
		}
	}
	entries := rep.Entries
	if entries == nil {
		entries = []housekeeping.WorkdirEntry{}
	}
	out["entries"], out["total_bytes"] = entries, rep.TotalBytes
	out["removed"], out["freed_bytes"] = rep.Removed, rep.FreedBytes
	out["skipped"], out["errors"] = len(rep.Skipped), len(rep.Errors)
	writeJSON(w, out)
}
