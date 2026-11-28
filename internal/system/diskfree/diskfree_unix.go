//go:build linux || darwin

package diskfree

import "golang.org/x/sys/unix"

func free(path string) (int64, bool) {
	var st unix.Statfs_t
	if unix.Statfs(path, &st) != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}
