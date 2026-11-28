// dir_size.go implements the dir_size tool: how much disk a folder takes and
// which subfolders take it. The audited session measured folders with
// PowerShell Get-ChildItem -Recurse pipelines through ctx_execute (minutes
// per call on a big build tree, no partial result when they timed out). This
// is a native Go walk: parallel, cancellable, bounded by a timeout, with live
// progress and partial results that say they are partial.
package files

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"supercli/internal/tools/core"
	"supercli/internal/tools/fileops"
)

// DirSizeTool measures folder sizes under the sandbox.
type DirSizeTool struct {
	BaseDir string
}

// NewDirSize returns a DirSizeTool rooted at baseDir.
func NewDirSize(baseDir string) *DirSizeTool {
	if baseDir == "" {
		baseDir = "."
	}
	return &DirSizeTool{BaseDir: baseDir}
}

const (
	dirSizeDefaultTimeout = 2 * time.Minute
	dirSizeMaxTimeout     = 30 * time.Minute
	dirSizeWorkers        = 16
)

// Spec returns the Tool descriptor.
func (t *DirSizeTool) Spec() Tool {
	return Tool{
		Name:     "dir_size",
		ReadOnly: true,
		Description: "Disk usage of a folder: total size, file count and the biggest subfolders and files. " +
			"Native and fast; use it instead of shell du/Get-ChildItem pipelines. Cancellable; a timeout returns partial (lower-bound) sizes.",
		Schema: `{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Folder; default working directory."},
    "depth": {"type": "integer", "minimum": 1, "maximum": 6, "description": "Subfolder levels ranked; default 2."},
    "top": {"type": "integer", "minimum": 1, "maximum": 200, "description": "Biggest subfolders and files listed; default 20."},
    "timeout_ms": {"type": "integer", "minimum": 1000, "maximum": 1800000, "description": "Stop and report partial sizes after this; default 120000."}
  }
}`,
		Fn: t.Execute,
	}
}

type dirSizeArgs struct {
	Path      string `json:"path"`
	Depth     int    `json:"depth"`
	Top       int    `json:"top"`
	TimeoutMS int64  `json:"timeout_ms"`
}

type dirSizeEntry struct {
	path  string
	bytes int64
	files int64
}

type dirSizeScan struct {
	ctx        context.Context
	root       string
	depth      int
	top        int
	sem        chan struct{}
	files      atomic.Int64
	dirs       atomic.Int64
	bytes      atomic.Int64
	unreadable atomic.Int64
	mu         sync.Mutex
	folders    []dirSizeEntry
	bigFiles   []dirSizeEntry
}

// Execute measures the folder named by args.Path.
func (t *DirSizeTool) Execute(ctx context.Context, raw json.RawMessage) (Result, error) {
	var p dirSizeArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			err = fmt.Errorf("dir_size: bad args: %w", err)
			return Result{Err: err}, err
		}
	}
	if p.Depth == 0 {
		p.Depth = 2
	}
	if p.Top == 0 {
		p.Top = 20
	}
	if p.Depth < 1 || p.Depth > 6 || p.Top < 1 || p.Top > 200 {
		err := fmt.Errorf("dir_size: depth must be 1-6 and top 1-200")
		return Result{Err: err}, err
	}
	timeout := dirSizeDefaultTimeout
	if p.TimeoutMS > 0 {
		timeout = min(time.Duration(p.TimeoutMS)*time.Millisecond, dirSizeMaxTimeout)
	}
	dir := t.BaseDir
	if path := strings.TrimSpace(p.Path); path != "" {
		resolved, err := resolveSandboxed(t.BaseDir, path)
		if err != nil {
			err = fmt.Errorf("dir_size: %w", err)
			return Result{Err: err}, err
		}
		dir = resolved
	}
	info, err := os.Stat(dir)
	if err != nil {
		err = fmt.Errorf("dir_size: %w", fileops.FileErr(err, dir))
		return Result{Err: err}, err
	}
	if !info.IsDir() {
		return Result{Text: fmt.Sprintf("%s is a file of %s.", dir, humanBytes(info.Size()))}, nil
	}
	scanCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s := &dirSizeScan{ctx: scanCtx, root: dir, depth: p.Depth, top: p.Top, sem: make(chan struct{}, dirSizeWorkers)}
	started := time.Now()
	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	go func() {
		defer close(progressDone)
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stopProgress:
				return
			case <-tick.C:
				core.ReportToolProgress(ctx, core.ToolProgress{Progress: float64(s.files.Load()),
					Message: fmt.Sprintf("%s in %d files", humanBytes(s.bytes.Load()), s.files.Load())})
			}
		}
	}()
	s.walk(dir, 0)
	close(stopProgress)
	<-progressDone
	partial := ""
	if err := scanCtx.Err(); err != nil {
		if ctx.Err() != nil {
			partial = "cancelled"
		} else {
			partial = fmt.Sprintf("timed out after %s", timeout)
		}
	}
	return Result{Text: s.report(time.Since(started), partial)}, nil
}

// walk returns the size and file count under dir. Folders at depth levels
// 1..s.depth are recorded for the ranking. Symlinks and junctions are not
// followed (counted as their own small entry).
func (s *dirSizeScan) walk(dir string, level int) (int64, int64) {
	if s.ctx.Err() != nil {
		return 0, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.unreadable.Add(1)
		return 0, 0
	}
	s.dirs.Add(1)
	var total, files atomic.Int64
	var wg sync.WaitGroup
	for _, d := range entries {
		if s.ctx.Err() != nil {
			break
		}
		path := filepath.Join(dir, d.Name())
		if d.IsDir() && d.Type()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
			sub := func() {
				b, n := s.walk(path, level+1)
				total.Add(b)
				files.Add(n)
			}
			select {
			case s.sem <- struct{}{}:
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-s.sem }()
					sub()
				}()
			default:
				sub()
			}
			continue
		}
		fi, err := d.Info()
		if err != nil {
			continue
		}
		size := fi.Size()
		if fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			size = 0 // a link or junction: its target is counted where it lives
		}
		total.Add(size)
		files.Add(1)
		s.files.Add(1)
		s.bytes.Add(size)
		s.noteFile(path, size)
	}
	wg.Wait()
	if level >= 1 && level <= s.depth {
		s.mu.Lock()
		s.folders = append(s.folders, dirSizeEntry{path: dir, bytes: total.Load(), files: files.Load()})
		s.mu.Unlock()
	}
	return total.Load(), files.Load()
}

func (s *dirSizeScan) noteFile(path string, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.bigFiles) == s.top && size <= s.bigFiles[len(s.bigFiles)-1].bytes {
		return
	}
	i := sort.Search(len(s.bigFiles), func(i int) bool { return s.bigFiles[i].bytes < size })
	s.bigFiles = append(s.bigFiles, dirSizeEntry{})
	copy(s.bigFiles[i+1:], s.bigFiles[i:])
	s.bigFiles[i] = dirSizeEntry{path: path, bytes: size}
	if len(s.bigFiles) > s.top {
		s.bigFiles = s.bigFiles[:s.top]
	}
}

func (s *dirSizeScan) rel(path string) string {
	if r, err := filepath.Rel(s.root, path); err == nil {
		return filepath.ToSlash(r)
	}
	return path
}

func (s *dirSizeScan) report(took time.Duration, partial string) string {
	total := s.bytes.Load()
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s in %d files, %d folders (scanned in %s)\n", s.root, humanBytes(total), s.files.Load(), s.dirs.Load(), took.Round(10*time.Millisecond))
	if partial != "" {
		fmt.Fprintf(&b, "PARTIAL: %s; sizes below are lower bounds.\n", partial)
	}
	if n := s.unreadable.Load(); n > 0 {
		fmt.Fprintf(&b, "Unreadable folders skipped: %d (access denied or gone).\n", n)
	}
	sort.Slice(s.folders, func(i, j int) bool { return s.folders[i].bytes > s.folders[j].bytes })
	if len(s.folders) > 0 {
		fmt.Fprintf(&b, "\nBiggest folders (up to %d levels down):\n", s.depth)
		for _, f := range s.folders[:min(len(s.folders), s.top)] {
			pct := 0.0
			if total > 0 {
				pct = float64(f.bytes) * 100 / float64(total)
			}
			fmt.Fprintf(&b, "  %10s  %5.1f%%  %s/  (%d files)\n", humanBytes(f.bytes), pct, s.rel(f.path), f.files)
		}
	}
	if len(s.bigFiles) > 0 {
		b.WriteString("\nBiggest files:\n")
		for _, f := range s.bigFiles {
			fmt.Fprintf(&b, "  %10s  %s\n", humanBytes(f.bytes), s.rel(f.path))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}
