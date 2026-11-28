package diskfree

import "testing"

func TestFreeOfTempDir(t *testing.T) {
	n, ok := Free(t.TempDir())
	if !ok || n <= 0 {
		t.Fatalf("free = %d, %v", n, ok)
	}
}
