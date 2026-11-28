//go:build !windows

package childproc

func treeActivity([]uint32) (DescendantActivity, bool) { return DescendantActivity{}, false }
