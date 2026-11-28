//go:build !windows && !linux && !darwin

package diskfree

func free(string) (int64, bool) { return 0, false }
