package webgui

import (
	"fmt"
	"os"
	"testing"

	"supercli/internal/system/bgcmd"
	"supercli/internal/system/cmdhistory"
)

// The background-command log directory is process-wide. Every engine used to
// point it at its own data directory, so with parallel tests a command
// promoted by one test kept a log file open inside another test's temporary
// directory, whose removal then failed ("directory not empty", seen at
// GOMAXPROCS=4 on 4 cores). The package pins one directory of its own.
// Likewise the command-history store: its writer goroutine wrote records
// queued by one test into whichever engine's database was attached last.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "supercli-webgui-bg-commands-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "bg-commands dir:", err)
		os.Exit(1)
	}
	bgcmd.SetOutputDir(dir)
	setBGCommandOutputDir = func(string) {}
	attachCommandHistory = func(cmdhistory.Store) {}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
