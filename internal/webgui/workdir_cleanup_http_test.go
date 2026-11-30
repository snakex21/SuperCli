package webgui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func workdirRequest(t *testing.T, srv *Server, method string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.handleWorkdirCleanup(rec, httptest.NewRequest(method, "/api/housekeeping/workdirs", nil))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

func agedWorkdir(t *testing.T, dir string, size int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, p := range []string{filepath.Join(dir, "f"), dir} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkdirCleanupEndpoints(t *testing.T) {
	srv := newTestServer(t, false)
	home := srv.eng.Home()
	oldZip := filepath.Join(home, ".supercli", "zip-extracts", "a")
	agedWorkdir(t, oldZip, 1000)
	oldProfile := filepath.Join(srv.eng.DataDir(), ".supercli", "headless", "profile-x")
	agedWorkdir(t, oldProfile, 24)
	recent := filepath.Join(home, ".supercli", "zip-extracts", "fresh")
	if err := os.MkdirAll(recent, 0o700); err != nil {
		t.Fatal(err)
	}
	projectFile := filepath.Join(home, "main.go")
	if err := os.WriteFile(projectFile, []byte("package main"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, body := workdirRequest(t, srv, http.MethodGet)
	if code != http.StatusOK || body["total_bytes"] != float64(1024) || len(body["entries"].([]any)) != 2 || body["max_age_days"] != float64(7) {
		t.Fatalf("preview %d %+v", code, body)
	}
	if _, err := os.Stat(oldZip); err != nil {
		t.Fatal("preview must not delete")
	}

	// A running worker blocks the cleanup (simulated by an active chat run).
	srv.eng.sessionRunMu.Lock()
	if srv.eng.sessionRuns == nil {
		srv.eng.sessionRuns = map[string]chan struct{}{}
	}
	srv.eng.sessionRuns["busy"] = make(chan struct{})
	srv.eng.sessionRunMu.Unlock()
	code, body = workdirRequest(t, srv, http.MethodPost)
	if code != http.StatusConflict || body["busy"] != true {
		t.Fatalf("busy clean %d %+v", code, body)
	}
	if _, err := os.Stat(oldZip); err != nil {
		t.Fatal("busy cleanup deleted")
	}
	srv.eng.sessionRunMu.Lock()
	delete(srv.eng.sessionRuns, "busy")
	srv.eng.sessionRunMu.Unlock()

	code, body = workdirRequest(t, srv, http.MethodPost)
	if code != http.StatusOK || body["removed"] != float64(2) || body["freed_bytes"] != float64(1024) {
		t.Fatalf("clean %d %+v", code, body)
	}
	for _, gone := range []string{oldZip, oldProfile} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s not removed", gone)
		}
	}
	for _, kept := range []string{recent, projectFile} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s must stay: %v", kept, err)
		}
	}
	if code, _ := workdirRequest(t, srv, http.MethodDelete); code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE = %d", code)
	}
}

func TestWorkdirCleanupKnobs(t *testing.T) {
	srv := newTestServer(t, false)
	knobs := knobsGET(t, srv)
	if k := findKnob(t, knobs, "workdir_cleanup"); k.Kind != knobTri || k.Value != "off" || k.Source != "default" || k.Default != "off" || k.State != "default" {
		t.Errorf("workdir_cleanup must default to off: %+v", k)
	}
	if k := findKnob(t, knobs, "workdir_max_age_days"); k.Kind != knobInt || k.Default != "7" || k.Source != "default" {
		t.Errorf("workdir_max_age_days default: %+v", k)
	}
	for _, p := range []string{`{"key":"workdir_cleanup","value":"on"}`, `{"key":"workdir_max_age_days","value":"3"}`} {
		if rec := knobsPOST(t, srv, p); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body.String())
		}
	}
	knobs = knobsGET(t, srv)
	if k := findKnob(t, knobs, "workdir_cleanup"); k.Value != "on" || k.Source != "manual" {
		t.Errorf("after set: %+v", k)
	}
	if k := findKnob(t, knobs, "workdir_max_age_days"); k.Raw != "3" {
		t.Errorf("after set: %+v", k)
	}
	if _, body := workdirRequest(t, srv, http.MethodGet); body["max_age_days"] != float64(3) {
		t.Errorf("endpoint ignores retention: %+v", body)
	}
	if rec := knobsPOST(t, srv, `{"key":"workdir_max_age_days","value":"-2"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("negative via GUI must be refused: %d", rec.Code)
	}
	if rec := knobsPOST(t, srv, `{"reset_all":true}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	if k := findKnob(t, knobsGET(t, srv), "workdir_cleanup"); k.Value != "off" || k.Source != "default" {
		t.Errorf("reset all: %+v", k)
	}
}
