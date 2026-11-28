package files

import (
	"os"
	"testing"

	"supercli/internal/tools/sandbox"
)

// The package's older tests exercise the workspace boundary itself; they run
// with it restored. Tests of the default (files anywhere) turn it off.
func TestMain(m *testing.M) {
	sandbox.SetFilesAnywhere(false)
	os.Exit(m.Run())
}

func filesAnywhere(t *testing.T) {
	t.Helper()
	sandbox.SetFilesAnywhere(true)
	t.Cleanup(func() { sandbox.SetFilesAnywhere(false) })
}
