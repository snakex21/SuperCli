//go:build !windows

package childproc

func descendantActivity() (DescendantActivity, bool) { return DescendantActivity{}, false }
