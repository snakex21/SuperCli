package housekeeping

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"supercli/internal/system/config"
)

// Work-folder cleanup: SuperCli's own regenerable scratch folders, never
// project files or anything the user may want to keep.
//
// Included (each is a fixed path; only its DIRECT children are candidates):
//   - <project>/.supercli/zip-extracts   read_zip extraction cache; the archive
//     is the source of truth (internal/tools/office/read_zip.go).
//   - <dataDir>/.supercli/headless       profile-* WebDriver browser profiles
//     incl. disk cache and downloads of finished sessions
//     (internal/tools/headless/webdriver.go). Only profile-* children.
//   - <dataDir>/.supercli/headless-capture  QMP screenshot temp files left by a
//     crash (internal/tools/headless/qmp.go deletes them after each call).
//   - <dataDir>/.supercli/staging        portable import/export staging left
//     by an interrupted transfer (internal/webgui/portable_staging.go).
//
// Excluded, and why:
//   - .supercli/trash          backups of files the model deleted (user data).
//   - .supercli/scratchpad     model notes the user may keep and read.
//   - .supercli/attachments    referenced by transcripts.
//   - .supercli/snapshots      referenced by transcripts; already pruned with
//     reference checks (session.PruneSnapshotFiles).
//   - .supercli/attachment-thumbnails  size-bounded by its own pruning.
//   - skills, prompts, config, memory, logs (size-capped rotation), checkpoints
//     (own retention), mediagen output (user deliverables).
//   - %TEMP%/supercli-darwin   git worktrees registered in the user's repo;
//     deleting the folder leaves a stale worktree record and can lose an
//     unmerged candidate. Only git (worktree remove/prune) may clean them.
//   - %TEMP%/supercli-sess-*, supercli-mem-*, supercli-testbrowser-*,
//     supercli-evalsuite: test/dev-only fallbacks, not per-worker output, and
//     outside any root SuperCli owns exclusively.
//
// Safety: roots must exist as real directories (no symlink, junction or other
// reparse point on .supercli or the root itself); entries are read with Lstat
// and any link/irregular entry, or one containing a link anywhere inside, is
// skipped whole; age is the NEWEST mtime inside the entry; the walk is bounded
// and an entry it cannot finish is skipped; Clean refuses while busy and
// re-checks busy before every deletion.

// DefaultWorkdirMaxAgeDays is the retention when workdir_max_age_days is unset.
const DefaultWorkdirMaxAgeDays = config.DefaultWorkdirMaxAgeDays

// ErrWorkdirBusy: a worker or chat run is active; nothing was deleted.
var ErrWorkdirBusy = errors.New("a worker or conversation is running; work folders are not cleaned now")

// ErrWorkdirDisabled: workdir_max_age_days is negative.
var ErrWorkdirDisabled = errors.New("work folder cleanup is disabled (workdir_max_age_days < 0)")

// workdirWalkLimit bounds the files inspected per entry.
var workdirWalkLimit = 500000

// WorkdirRoot is one allow-listed folder whose direct children may be removed.
type WorkdirRoot struct {
	Base   string // project or data directory (owner of .supercli)
	Rel    string // fixed child under Base/.supercli
	Prefix string // optional required name prefix of a child
}

// Path is the root folder itself.
func (r WorkdirRoot) Path() string { return filepath.Join(r.Base, ".supercli", r.Rel) }

// WorkdirEntry is one removable direct child.
type WorkdirEntry struct {
	Path    string    `json:"path"`
	Bytes   int64     `json:"bytes"`
	ModTime time.Time `json:"mod_time"`
}

// WorkdirIssue is a skipped entry/root or a failed deletion (never fatal).
type WorkdirIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// WorkdirReport is a dry-run preview or the result of a cleanup.
type WorkdirReport struct {
	Entries    []WorkdirEntry `json:"entries"`
	TotalBytes int64          `json:"total_bytes"`
	Removed    int            `json:"removed"`
	FreedBytes int64          `json:"freed_bytes"`
	Skipped    []WorkdirIssue `json:"skipped,omitempty"`
	Errors     []WorkdirIssue `json:"errors,omitempty"`
}

// WorkdirRoots lists the allow-listed roots for the data directory and the
// given project directories (duplicates and empty paths dropped).
func WorkdirRoots(dataDir string, projects []string) []WorkdirRoot {
	var out []WorkdirRoot
	seen := map[string]bool{}
	add := func(r WorkdirRoot) {
		if strings.TrimSpace(r.Base) == "" || !filepath.IsAbs(r.Base) {
			return
		}
		r.Base = filepath.Clean(r.Base)
		key := r.Path()
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, r)
	}
	if strings.TrimSpace(dataDir) != "" {
		add(WorkdirRoot{Base: dataDir, Rel: "headless", Prefix: "profile-"})
		add(WorkdirRoot{Base: dataDir, Rel: "headless-capture"})
		add(WorkdirRoot{Base: dataDir, Rel: "staging"})
	}
	for _, p := range projects {
		add(WorkdirRoot{Base: p, Rel: "zip-extracts"})
	}
	return out
}

// WorkdirMaxAge returns the retention for a config value (0 = default 7
// days); ok=false when negative (disabled).
func WorkdirMaxAge(days int) (time.Duration, bool) {
	if days < 0 {
		return 0, false
	}
	if days == 0 {
		days = DefaultWorkdirMaxAgeDays
	}
	return clampDays(days), true
}

// PreviewWorkdirs is the dry run: what CleanWorkdirs would remove now.
func PreviewWorkdirs(ctx context.Context, roots []WorkdirRoot, now time.Time, maxAge time.Duration) WorkdirReport {
	var rep WorkdirReport
	for _, root := range roots {
		if ctx.Err() != nil {
			break
		}
		scanRoot(ctx, root, now, maxAge, &rep, nil)
	}
	return rep
}

// CleanWorkdirs removes the entries PreviewWorkdirs reports. busy is checked
// first and before every deletion; when it reports true nothing more is
// removed and ErrWorkdirBusy is returned with what was done so far.
func CleanWorkdirs(ctx context.Context, roots []WorkdirRoot, now time.Time, maxAge time.Duration, busy func() bool) (WorkdirReport, error) {
	var rep WorkdirReport
	if busy == nil {
		return rep, errors.New("workdir cleanup: no busy check")
	}
	if busy() {
		return rep, ErrWorkdirBusy
	}
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if err := scanRoot(ctx, root, now, maxAge, &rep, busy); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

func clampDays(n int) time.Duration {
	if n > 36500 {
		n = 36500
	}
	return time.Duration(n) * 24 * time.Hour
}

// isLink reports a symlink, junction or other reparse point/irregular file.
func isLink(m fs.FileMode) bool {
	return m&(fs.ModeSymlink|fs.ModeIrregular|fs.ModeDevice|fs.ModeNamedPipe|fs.ModeSocket) != 0
}

// verifyRoot returns the root path when Base/.supercli and the root are real
// directories (not links) and the resolved root stays inside the resolved
// Base. A missing root is reported as ok=false without an issue.
func verifyRoot(root WorkdirRoot) (string, string, bool) {
	if root.Rel == "" || strings.ContainsAny(root.Rel, `/\`) || root.Rel == "." || root.Rel == ".." {
		return "", "invalid root", false
	}
	base, err := filepath.Abs(root.Base)
	if err != nil {
		return "", err.Error(), false
	}
	dot := filepath.Join(base, ".supercli")
	dir := filepath.Join(dot, root.Rel)
	for _, p := range []string{dot, dir} {
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", false
		}
		if err != nil {
			return "", err.Error(), false
		}
		if isLink(fi.Mode()) || !fi.IsDir() {
			return "", "not a plain directory (link or reparse point)", false
		}
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err.Error(), false
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err.Error(), false
	}
	want := filepath.Join(realBase, ".supercli", root.Rel)
	if !samePath(realDir, want) {
		return "", "resolves outside its project", false
	}
	return dir, "", true
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// scanRoot appends the old direct children of root to rep; with busy != nil
// it also removes them.
func scanRoot(ctx context.Context, root WorkdirRoot, now time.Time, maxAge time.Duration, rep *WorkdirReport, busy func() bool) error {
	dir, reason, ok := verifyRoot(root)
	if !ok {
		if reason != "" {
			rep.Skipped = append(rep.Skipped, WorkdirIssue{Path: root.Path(), Reason: reason})
		}
		return nil
	}
	children, err := os.ReadDir(dir)
	if err != nil {
		rep.Skipped = append(rep.Skipped, WorkdirIssue{Path: dir, Reason: err.Error()})
		return nil
	}
	sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := child.Name()
		if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			continue
		}
		if root.Prefix != "" && !strings.HasPrefix(name, root.Prefix) {
			continue
		}
		path := filepath.Join(dir, name)
		bytes, newest, why := measureEntry(ctx, path)
		if why != "" {
			rep.Skipped = append(rep.Skipped, WorkdirIssue{Path: path, Reason: why})
			continue
		}
		if now.Sub(newest) < maxAge {
			continue
		}
		entry := WorkdirEntry{Path: path, Bytes: bytes, ModTime: newest}
		rep.Entries = append(rep.Entries, entry)
		rep.TotalBytes += bytes
		if busy == nil {
			continue
		}
		if busy() {
			return ErrWorkdirBusy
		}
		// Re-check right before deleting: still a plain entry, not a link.
		fi, err := os.Lstat(path)
		if err != nil || isLink(fi.Mode()) {
			rep.Errors = append(rep.Errors, WorkdirIssue{Path: path, Reason: "changed before deletion"})
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			rep.Errors = append(rep.Errors, WorkdirIssue{Path: path, Reason: err.Error()})
			continue
		}
		rep.Removed++
		rep.FreedBytes += bytes
	}
	return nil
}

// measureEntry walks one entry without following links: total bytes and the
// newest mtime. A non-empty reason means the entry must be skipped.
func measureEntry(ctx context.Context, path string) (int64, time.Time, string) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, time.Time{}, err.Error()
	}
	if isLink(fi.Mode()) {
		return 0, time.Time{}, "link or reparse point"
	}
	if !fi.IsDir() {
		return fi.Size(), fi.ModTime(), ""
	}
	var total int64
	newest := fi.ModTime()
	count := 0
	errStop := errors.New("stop")
	reason := ""
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			reason = err.Error()
			return errStop
		}
		if count++; count > workdirWalkLimit {
			reason = "too many files to verify"
			return errStop
		}
		if count%1024 == 0 && ctx.Err() != nil {
			reason = ctx.Err().Error()
			return errStop
		}
		if isLink(d.Type()) {
			reason = "contains a link or reparse point"
			return errStop
		}
		info, err := d.Info()
		if err != nil {
			reason = err.Error()
			return errStop
		}
		if isLink(info.Mode()) {
			reason = "contains a link or reparse point"
			return errStop
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	if reason != "" {
		return 0, time.Time{}, reason
	}
	if err != nil {
		return 0, time.Time{}, err.Error()
	}
	return total, newest, ""
}
