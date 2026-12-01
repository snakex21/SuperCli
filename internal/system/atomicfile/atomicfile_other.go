//go:build !windows

package atomicfile

import "os"

// replace: rename(2) atomically replaces dst; readers keep the old inode.
func replace(src, dst string) error { return os.Rename(src, dst) }

func retryable(error) bool { return false }

func readShared(path string) ([]byte, error) { return os.ReadFile(path) }

// syncDir makes the rename durable across a power loss.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
