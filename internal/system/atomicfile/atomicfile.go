// Package atomicfile replaces configuration and state files in one step.
//
// WriteFile writes the new content to a temporary file in the same folder,
// flushes it to disk, and then replaces the target with it. A reader always
// sees either the old or the new complete file: never a missing, empty or
// half-written one, and the file is never deleted before the new one is in
// place. If the target stays locked, WriteFile returns an error and leaves
// the old file untouched (it never falls back to writing in place).
//
// ReadFile opens files with all share modes on Windows (so a writer can
// replace a file that is being read) and retries briefly while the file is
// being replaced.
package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// replaceAttempts bounds retries of a replace that another process blocks
// (a reader without delete sharing, an antivirus scan): about 3 s in all.
const replaceAttempts = 60

// WriteFile atomically replaces path with data. perm is used for a new file;
// an existing file keeps its permissions. A symlinked path stays a symlink
// (its target is replaced).
func WriteFile(path string, data []byte, perm os.FileMode) error {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(perm)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = Replace(tmpName, path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	syncDir(dir)
	return nil
}

// Replace moves src over dst in one step (dst never goes missing), retrying
// while another process blocks it.
func Replace(src, dst string) error {
	var err error
	delay := 2 * time.Millisecond
	for attempt := 0; attempt < replaceAttempts; attempt++ {
		if err = replace(src, dst); err == nil || !retryable(err) {
			return err
		}
		time.Sleep(delay)
		if delay < 100*time.Millisecond {
			delay *= 2
		}
	}
	return err
}

// ReadFile reads a file written by WriteFile, retrying briefly while it is
// being replaced. A missing file is reported at once (os.ErrNotExist).
func ReadFile(path string) ([]byte, error) {
	var data []byte
	var err error
	delay := 2 * time.Millisecond
	for attempt := 0; attempt < replaceAttempts; attempt++ {
		if data, err = readShared(path); err == nil || errors.Is(err, os.ErrNotExist) || !retryable(err) {
			return data, err
		}
		time.Sleep(delay)
		if delay < 100*time.Millisecond {
			delay *= 2
		}
	}
	return data, err
}
