// Package diskfree reports the free space of the volume holding a path.
package diskfree

// Free returns the bytes available to this process on the volume that holds
// path; ok is false where it cannot be measured.
func Free(path string) (bytes int64, ok bool) { return free(path) }
