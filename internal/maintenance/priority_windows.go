//go:build windows

package maintenance

import "golang.org/x/sys/windows"

// Background lowers the process's CPU, disk and memory priority while an
// idle housekeeping pass runs (Windows background processing mode); the
// returned func ends it. A chat starting cancels the pass first, so the
// foreground never runs in background mode.
func Background() func() {
	if windows.SetPriorityClass(windows.CurrentProcess(), windows.PROCESS_MODE_BACKGROUND_BEGIN) != nil {
		return func() {}
	}
	return func() { _ = windows.SetPriorityClass(windows.CurrentProcess(), windows.PROCESS_MODE_BACKGROUND_END) }
}
