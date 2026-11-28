package sandbox

import "sync/atomic"

// Files anywhere (after 1.0.42). File tools used to refuse paths outside the
// workspace ("path escapes home") unless allow-all was on, and asked before
// trashing or mass-editing outside it. Agents now read, write, edit, move and
// delete files anywhere, for the coordinator and workers alike, like commands
// do; only the catastrophic targets stay blocked: deleting or moving away a
// drive root, a system or program folder, the users' folder, a home folder
// or a folder directly in it (Documents, .ssh, ...), the whole project or
// its .git (CatastrophicTarget, the command guard's list), and writing into
// the OS-controlled roots (isSensitive). allow_all remains a knob for the
// other things it governs; it no longer changes the file boundary.

var filesBoundary atomic.Bool // false: files anywhere (the default)

// FilesAnywhere reports whether the file-changing tools may work outside the
// workspace (the default). Checkpoints record such edits in a separate
// scoped store. Reading tools, search, archive extraction and download
// grants keep their own boundaries (ResolveSafe).
func FilesAnywhere() bool { return !filesBoundary.Load() }

// SetFilesAnywhere restores the old workspace boundary for the file-changing
// tools when false (tests of the boundary itself).
func SetFilesAnywhere(on bool) { filesBoundary.Store(!on) }

// ResolveFile resolves a path for the file-changing tools (write, create,
// patch, edit, make_dir, move, copy, trash): anywhere, except the
// OS-controlled roots; with the boundary restored, exactly ResolveSafe.
func ResolveFile(home, rel string) (string, error) {
	if !FilesAnywhere() {
		return ResolveSafe(home, rel)
	}
	return resolvePath(home, rel, false)
}

// CatastrophicTarget names why deleting or moving away abs is refused (""
// when it is not a catastrophic target). base is the project folder.
func CatastrophicTarget(base, abs string) string {
	g := newGuard(base, base)
	if v, reason := g.judge(abs, false); v == CommandBlock {
		return reason
	}
	return ""
}
