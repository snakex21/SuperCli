package webgui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"supercli/internal/checkpoint"
	"supercli/internal/storage/memory"
	"supercli/internal/system/childproc"
)

// projectView is the JSON shape the /api/projects endpoint returns for one
// named workspace.
type projectView struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Key    string `json:"key"`
	Model  string `json:"model,omitempty"`
	Active bool   `json:"active"`
	Cwd    bool   `json:"cwd"`
	// Running counts conversations with a run in progress in this project,
	// including runs left going after switching to another project.
	Running int `json:"running,omitempty"`
	// Workers: background workers running in this project's conversations;
	// Reports: finished reports waiting there for the user (automatic
	// wake-ups held). The list shows such a project as active.
	Workers int `json:"workers,omitempty"`
	Reports int `json:"reports,omitempty"`
}

var errProjectWorkActive = errors.New("stop the active task before changing projects or clearing checkpoints")

type projectActionOptions struct {
	DeleteCheckpoints *bool
	RememberCleanup   bool
}

type projectActionResult struct {
	Cleanup *checkpoint.WorkspaceCleanupPreview
}

// loadWorkspaceMerged loads the named-workspace store, lazily migrating any
// legacy projects.json path→key entries so nothing a user registered before
// the workspace feature disappears. Mirrors app.loadWorkspace so the web GUI
// and the TUI/CLI share one on-disk source of truth.
func (e *Engine) loadWorkspaceMerged() *memory.Workspace {
	ws := memory.LoadWorkspace(e.dataDir)
	have := map[string]bool{}
	for _, p := range ws.Projects {
		have[p.Path] = true
	}
	changed := false
	for path := range memory.LoadProjectsMap(e.dataDir) {
		if !have[path] {
			ws.Upsert(memory.Project{Name: filepath.Base(path), Path: path})
			changed = true
		}
	}
	if changed {
		_ = memory.SaveWorkspace(e.dataDir, ws)
	}
	return ws
}

// listProjects returns the named workspaces, sorted by path, with the active
// one and the current sandbox root flagged.
func (e *Engine) listProjects() []projectView {
	ws := e.loadWorkspaceMerged()
	home := e.Home()
	running := e.runningSessionCwds()
	background := e.backgroundByWorkspace()
	out := make([]projectView, 0, len(ws.Projects))
	for _, p := range ws.Projects {
		count := 0
		for _, cwd := range running {
			if sameSessionWorkspace(cwd, p.Path) {
				count++
			}
		}
		view := projectView{
			Name:    p.Name,
			Path:    p.Path,
			Key:     memory.ProjectStorageKey(e.dataDir, p.Path),
			Model:   p.Model,
			Active:  p.Path == ws.Active,
			Cwd:     p.Path == home,
			Running: count,
		}
		for _, b := range background {
			if sameSessionWorkspace(b.home, p.Path) {
				view.Workers += b.workers
				view.Reports += b.reports
			}
		}
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// projectAction performs use/add/relocate/remove on the workspace store. Storage mirrors
// the CLI /projects command (projects.json + workspace.json + project memory
// store), while the web GUI additionally hot-swaps Engine.home so future web
// requests use the selected sandbox immediately. name is an optional display
// name for "add"; when empty the directory basename is used.
func (e *Engine) projectAction(action, target, name, newPath string) error {
	_, err := e.projectActionContext(context.Background(), action, target, name, newPath, projectActionOptions{})
	return err
}

func (e *Engine) projectActionContext(ctx context.Context, action, target, name, newPath string, options projectActionOptions) (projectActionResult, error) {
	result := projectActionResult{}
	remove := action == "remove" || action == "delete"
	if options.RememberCleanup && (!remove || options.DeleteCheckpoints == nil) {
		return result, errors.New("remember_cleanup requires an explicit delete_checkpoints choice when removing a project")
	}
	if options.DeleteCheckpoints != nil && !remove {
		return result, errors.New("delete_checkpoints is only supported when removing a project")
	}
	switch action {
	case "use", "select", "add", "relocate", "edit", "remove", "delete", "clear_checkpoints", "checkpoint_preview":
	default:
		return result, fmt.Errorf("unknown action %q", action)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if action != "checkpoint_preview" {
		e.projectMu.Lock()
		defer e.projectMu.Unlock()
		// Selecting or adding a project only changes the workspace for future
		// requests; a running conversation keeps the one it started in. Moving,
		// removing or clearing checkpoints still refuses active work rather
		// than stopping it, and keeps new runs out until the action finishes.
		if action != "use" && action != "select" && action != "add" {
			if !e.updateGate.TryLock() {
				return result, errProjectWorkActive
			}
			defer e.updateGate.Unlock()
			if e.HasActiveWork() {
				return result, errProjectWorkActive
			}
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
	}
	if !remove && action != "clear_checkpoints" && action != "checkpoint_preview" {
		return result, e.projectRegistrationAction(action, target, name, newPath)
	}

	// Resolve only a registered project, before changing either registration
	// file. A browser-supplied directory cannot authorize unrelated cleanup.
	project, ok := e.loadWorkspaceMerged().Get(target)
	if !ok {
		return result, fmt.Errorf("no project matches %q", target)
	}
	if action == "checkpoint_preview" {
		preview, err := checkpoint.PreviewWorkspaceCleanup(ctx, project.Path, e.dataDir)
		result.Cleanup = &preview
		return result, err
	}
	cleanup := action == "clear_checkpoints"
	if remove {
		if options.DeleteCheckpoints != nil {
			cleanup = *options.DeleteCheckpoints
		} else {
			var err error
			cleanup, err = memory.LoadProjectCheckpointCleanup(e.dataDir)
			if err != nil {
				return result, fmt.Errorf("load project checkpoint preference: %w", err)
			}
		}
	}
	if options.RememberCleanup {
		if err := memory.SaveProjectCheckpointCleanup(e.dataDir, cleanup); err != nil {
			return result, fmt.Errorf("save project checkpoint preference: %w", err)
		}
	}
	if cleanup {
		if err := e.retryProjectCheckpointCompletions(ctx, project.Path); err != nil {
			return result, err
		}
		preview, err := checkpoint.ClearWorkspaceCheckpoints(ctx, project.Path, e.dataDir)
		result.Cleanup = &preview
		if err != nil {
			return result, err
		}
		e.forgetProjectCheckpointManagers(project.Path)
	}
	if remove {
		// A failed checkpoint cleanup leaves the project registered for retry.
		return result, e.projectRegistrationAction(action, project.Path, name, newPath)
	}
	return result, nil
}

func (e *Engine) retryProjectCheckpointCompletions(ctx context.Context, home string) error {
	e.checkpointMu.Lock()
	var managers []*checkpoint.Manager
	for key, manager := range e.checkpoints {
		if sameSessionWorkspace(key, home) {
			managers = append(managers, manager)
		}
	}
	e.checkpointMu.Unlock()
	for _, manager := range managers {
		if err := manager.RetryRecordedCompletions(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) forgetProjectCheckpointManagers(home string) {
	e.checkpointMu.Lock()
	defer e.checkpointMu.Unlock()
	for key := range e.checkpoints {
		if sameSessionWorkspace(key, home) {
			delete(e.checkpoints, key)
		}
	}
}

func (e *Engine) projectRegistrationAction(action, target, name, newPath string) error {
	ws := e.loadWorkspaceMerged()
	switch action {
	case "use", "select":
		p, ok := ws.SetActive(target)
		if !ok {
			return fmt.Errorf("no project matches %q", target)
		}
		fi, err := os.Stat(p.Path)
		if err != nil {
			return fmt.Errorf("%q does not exist", p.Path)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%q is not a directory", p.Path)
		}
		if err := memory.SaveWorkspace(e.dataDir, ws); err != nil {
			return err
		}
		e.setHome(p.Path)
		return nil
	case "add":
		if strings.TrimSpace(target) == "" {
			target = e.Home()
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			return fmt.Errorf("cannot resolve %q: %w", target, err)
		}
		fi, err := os.Stat(abs)
		if err != nil {
			return fmt.Errorf("%q does not exist", abs)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%q is not a directory", abs)
		}
		key := memory.ProjectKey(abs)
		m := memory.LoadProjectsMap(e.dataDir)
		m[abs] = key
		if err := memory.SaveProjectsMap(e.dataDir, m); err != nil {
			return fmt.Errorf("save project map: %w", err)
		}
		name = strings.TrimSpace(name)
		if name == "" {
			name = filepath.Base(abs)
		}
		ws.Upsert(memory.Project{Name: name, Path: abs})
		ws.SetActive(abs)
		if err := memory.SaveWorkspace(e.dataDir, ws); err != nil {
			return fmt.Errorf("save workspace: %w", err)
		}
		store, err := memory.OpenProjectStore(e.dataDir, abs)
		if err != nil {
			return fmt.Errorf("init project store: %w", err)
		}
		_ = store.Close()
		e.setHome(abs)
		return nil
	case "relocate", "edit":
		project, ok := ws.Get(target)
		if !ok {
			return fmt.Errorf("no project matches %q", target)
		}
		newPath = strings.TrimSpace(newPath)
		if newPath == "" {
			return fmt.Errorf("new project folder is required")
		}
		abs, err := filepath.Abs(newPath)
		if err != nil {
			return fmt.Errorf("cannot resolve %q: %w", newPath, err)
		}
		fi, err := os.Stat(abs)
		if err != nil {
			return fmt.Errorf("%q does not exist", abs)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%q is not a directory", abs)
		}
		if sameSessionWorkspace(project.Path, abs) {
			return nil
		}
		for _, existing := range ws.Projects {
			if existing.Path == abs {
				return fmt.Errorf("%q is already registered", abs)
			}
		}

		// Move the path→key registration without changing its key. The project
		// memory directory therefore survives drive-letter and mount changes.
		projects := memory.LoadProjectsMap(e.dataDir)
		key := memory.ProjectStorageKey(e.dataDir, project.Path)
		delete(projects, project.Path)
		projects[abs] = key
		if err := memory.SaveProjectsMap(e.dataDir, projects); err != nil {
			return fmt.Errorf("save project map: %w", err)
		}
		if _, _, ok := ws.Relocate(project.Path, abs); !ok {
			return fmt.Errorf("cannot relocate project %q", project.Name)
		}
		if err := memory.SaveWorkspace(e.dataDir, ws); err != nil {
			return fmt.Errorf("save workspace: %w", err)
		}
		if sessions, err := e.sessionStore(); err != nil {
			return fmt.Errorf("open sessions: %w", err)
		} else if err := sessions.ReassignCwd(project.Path, abs); err != nil {
			return fmt.Errorf("move project conversations: %w", err)
		}
		if e.schedules != nil {
			if err := e.schedules.ReassignWorkspace(project.Path, abs); err != nil {
				return fmt.Errorf("move project schedules: %w", err)
			}
		}
		if sameSessionWorkspace(e.Home(), project.Path) {
			e.setHome(abs)
		}
		return nil
	case "remove", "delete":
		removed, ok := ws.Remove(target)
		if !ok {
			return fmt.Errorf("no project matches %q", target)
		}
		// Drop the legacy projects.json entry too, mirroring the CLI's
		// /projects remove — otherwise loadWorkspaceMerged re-imports the
		// path on the next list and the project appears to come back.
		// Per-project memory.db is intentionally kept on disk so that
		// re-registering the same project later restores prior memory.
		m := memory.LoadProjectsMap(e.dataDir)
		if _, mapped := m[removed.Path]; mapped {
			delete(m, removed.Path)
			if err := memory.SaveProjectsMap(e.dataDir, m); err != nil {
				return fmt.Errorf("save project map: %w", err)
			}
		}
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	return memory.SaveWorkspace(e.dataDir, ws)
}

// handleFolderPicker opens a native Windows folder browser dialog via
// PowerShell and returns the selected path. The request blocks until the
// user picks a folder or cancels.
func (s *Server) handleFolderPicker(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ps := `$ErrorActionPreference = 'Stop'; [Console]::OutputEncoding = [System.Text.Encoding]::UTF8; Add-Type -AssemblyName System.Windows.Forms; [System.Windows.Forms.Application]::EnableVisualStyles(); $owner = New-Object System.Windows.Forms.Form; $owner.StartPosition = 'CenterScreen'; $owner.ShowInTaskbar = $false; $owner.TopMost = $true; $owner.Width = 1; $owner.Height = 1; $owner.Opacity = 0; $owner.Show(); $owner.Activate(); $d = New-Object System.Windows.Forms.FolderBrowserDialog; $d.Description = 'Wybierz folder'; $d.ShowNewFolderButton = $true; $r = $d.ShowDialog($owner); if ($r -eq [System.Windows.Forms.DialogResult]::OK) { [Console]::Write($d.SelectedPath) }; $owner.Close(); $owner.Dispose()`
	cmd := exec.Command("powershell", "-NoProfile", "-STA", "-ExecutionPolicy", "Bypass", "-Command", ps)
	childproc.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		http.Error(w, "dialog failed: "+string(out), http.StatusInternalServerError)
		return
	}
	raw := strings.TrimSpace(string(out))
	// Strip BOM if present
	raw = strings.TrimPrefix(raw, "\xEF\xBB\xBF")
	// Take only the last non-empty line (PowerShell may output extra lines)
	lines := strings.Split(raw, "\n")
	path := ""
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l != "" {
			path = l
			break
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"path": path})
}
