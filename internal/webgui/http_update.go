package webgui

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"

	"supercli/internal/system/updater"
)

type applicationUpdater interface {
	Check(context.Context) (updater.State, error)
	Download(context.Context) (updater.State, error)
	Install(context.Context) (updater.State, error)
}

// newApplicationUpdater builds the release updater (GitHub releases). Tests
// of this package replace it (netguard_test.go): a GUI booted in a test must
// not ask GitHub for the latest release.
var newApplicationUpdater = func() (applicationUpdater, error) { return updater.New() }

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	fail := func(status int, code string, err error) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		body := map[string]string{"code": code, "error": ""}
		if err != nil {
			body["error"] = err.Error()
			// The reason picks a localized explanation; the raw error stays
			// available as detail and in the log.
			if reason := updater.Reason(err); reason != "" {
				body["reason"] = "update.reason." + reason
			}
		}
		json.NewEncoder(w).Encode(body)
	}
	if s.runtimeAppName() != "SuperCli" {
		fail(http.StatusBadRequest, "update.unsupported", nil)
		return
	}
	action := "check"
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var body struct {
			Action string `json:"action"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF {
			fail(http.StatusBadRequest, "update.checkFailed", nil)
			return
		}
		action = strings.ToLower(strings.TrimSpace(body.Action))
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if action != "check" && action != "download" && action != "install" {
		fail(http.StatusBadRequest, "update.checkFailed", nil)
		return
	}
	if action == "install" {
		// New chat streams cannot start while the executable pair is replaced.
		if !s.eng.updateGate.TryLock() {
			fail(http.StatusConflict, "update.busy", nil)
			return
		}
		defer s.eng.updateGate.Unlock()
		if s.eng.HasActiveWork() {
			fail(http.StatusConflict, "update.busy", nil)
			return
		}
	}
	var manager applicationUpdater
	var err error
	if s.updateFactory != nil {
		manager, err = s.updateFactory()
	} else {
		manager, err = newApplicationUpdater()
	}
	code := map[string]string{"check": "update.checkFailed", "download": "update.downloadFailed", "install": "update.installFailed"}[action]
	if err != nil {
		log.Printf("webgui: update %s failed: %v", action, err)
		fail(http.StatusInternalServerError, code, err)
		return
	}
	var state updater.State
	switch action {
	case "check":
		state, err = manager.Check(r.Context())
	case "download":
		if reporter, ok := manager.(updateProgressReporter); ok {
			reporter.SetProgress(s.setUpdateProgress)
			defer s.setUpdateProgress(updater.Progress{Total: -1})
		}
		state, err = manager.Download(r.Context())
	case "install":
		state, err = manager.Install(r.Context())
	}
	if err != nil {
		log.Printf("webgui: update %s failed: %v", action, err)
		fail(http.StatusBadGateway, code, err)
		return
	}
	writeJSON(w, state)
}

// updateProgressReporter is implemented by the release updater; test fakes
// may leave it out.
type updateProgressReporter interface {
	SetProgress(func(updater.Progress))
}

// setUpdateProgress records the running download; a negative Total clears it.
func (s *Server) setUpdateProgress(progress updater.Progress) {
	s.updateProgressMu.Lock()
	defer s.updateProgressMu.Unlock()
	if progress.Total < 0 {
		s.updateProgress = nil
		return
	}
	s.updateProgress = &progress
}

// handleUpdateProgress reports the running bundle download for the About
// panel, which polls it while its download request is pending.
func (s *Server) handleUpdateProgress(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.updateProgressMu.Lock()
	var body struct {
		Active bool `json:"active"`
		updater.Progress
	}
	if s.updateProgress != nil {
		body.Active = true
		body.Progress = *s.updateProgress
	}
	s.updateProgressMu.Unlock()
	writeJSON(w, body)
}
