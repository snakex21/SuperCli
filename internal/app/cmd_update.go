package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync/atomic"

	"supercli/internal/system/config"
	"supercli/internal/system/uilang"
	"supercli/internal/system/updater"
	"supercli/internal/ui/tui"
)

func updateLanguage(dataDir, home string) string {
	cfg, err := config.ResolveConfig(dataDir, home, "")
	if err == nil {
		return uilang.Resolve(cfg.Language)
	}
	return uilang.Resolve("")
}
func formatUpdateState(state updater.State, language string) string {
	key := "update.current"
	switch state.Status {
	case "available":
		key = "update.available"
	case "downloaded":
		key = "update.downloaded"
	case "installed":
		key = "update.installed"
	case "unsupported":
		key = "update.unsupported"
	}
	lines := []string{uilang.Text(language, key), uilang.Text(language, "update.current_version") + ": " + state.CurrentVersion}
	if state.LatestVersion != "" {
		lines = append(lines, uilang.Text(language, "update.latest_version")+": "+state.LatestVersion)
	}
	if state.Asset != "" {
		lines = append(lines, state.Asset)
	}
	if state.URL != "" {
		lines = append(lines, state.URL)
	}
	if state.RestartRequired {
		lines = append(lines, uilang.Text(language, "update.restart_required"))
	}
	return strings.Join(lines, "\n")
}

// updateProgressSend delivers download progress to the running TUI; main sets
// it once the Bubble Tea program exists (nil before, and in tests).
var updateProgressSend atomic.Pointer[func(any)]

// setUpdateProgressSender wires the TUI program for /update download progress.
func setUpdateProgressSender(send func(any)) { updateProgressSend.Store(&send) }

// updateProgressText is the localized working-row label for a download step.
func updateProgressText(language string, p updater.Progress) string {
	if p.Retrying {
		return uilang.Text(language, "update.progress_retrying")
	}
	return uilang.Format(language, "update.progress", megabytes(language, p.Done), megabytes(language, p.Total), megabytes(language, p.BytesPerSecond))
}

// megabytes formats a byte count as "12.3 MB" (decimal comma where the
// language uses one; under 1 MB as kB).
func megabytes(language string, n int64) string {
	text := fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	if n < 1<<20 {
		text = fmt.Sprintf("%.0f kB", float64(n)/1024)
	}
	if language != uilang.English {
		text = strings.Replace(text, ".", ",", 1)
	}
	return text
}

// updateFailure is the localized error for a failed update action: the
// reason in plain words when known, the raw cause, and how to retry. The
// cause goes to the SuperCli log as well.
func updateFailure(language, action string, err error) error {
	log.Printf("update %s failed: %v", action, err)
	message := uilang.Text(language, "update.failed")
	if reason := updater.Reason(err); reason != "" {
		message += ": " + uilang.Text(language, "update.reason."+reason)
		if action == "download" {
			message += " " + uilang.Text(language, "update.retry_hint")
		}
		return fmt.Errorf("%s (%w)", message, err)
	}
	return fmt.Errorf("%s: %w", message, err)
}

func updateCommand(dataDir, home string) tui.SlashHandler {
	return func(ctx context.Context, raw string) (string, error) {
		language := updateLanguage(dataDir, home)
		action := strings.ToLower(strings.TrimSpace(raw))
		if action == "" {
			action = "check"
		}
		if action != "check" && action != "download" && action != "install" {
			return uilang.Text(language, "update.usage"), nil
		}
		manager, err := updater.New()
		if err != nil {
			return "", err
		}
		var state updater.State
		switch action {
		case "check":
			state, err = manager.Check(ctx)
		case "download":
			if send := updateProgressSend.Load(); send != nil {
				manager.SetProgress(func(p updater.Progress) { (*send)(tui.RunProgressMsgFrom(updateProgressText(language, p))) })
			}
			state, err = manager.Download(ctx)
		case "install":
			state, err = manager.Install(ctx)
		}
		if err != nil {
			return "", updateFailure(language, action, err)
		}
		return formatUpdateState(state, language), nil
	}
}

type cliUpdater interface {
	Check(context.Context) (updater.State, error)
	Download(context.Context) (updater.State, error)
	Install(context.Context) (updater.State, error)
}

func performCLIUpdate(ctx context.Context, manager cliUpdater, action string) (updater.State, error) {
	if action == "check" {
		return manager.Check(ctx)
	}
	state, err := manager.Download(ctx)
	if err != nil {
		return state, err
	}
	// A current installation and an already installed update are successful no-ops.
	if state.Status != "downloaded" {
		return state, nil
	}
	return manager.Install(ctx)
}

func runUpdateCLI(action, dataDir, home string) error {
	manager, err := updater.New()
	if err != nil {
		return err
	}
	language := updateLanguage(dataDir, home)
	if action != "check" {
		// --update runs in a console: one line, rewritten in place (padded
		// over a longer previous line; no escape codes for old consoles).
		width := 0
		manager.SetProgress(func(p updater.Progress) {
			text := updateProgressText(language, p)
			pad := max(0, width-len([]rune(text)))
			width = len([]rune(text))
			fmt.Fprintf(os.Stderr, "%s%s", text, strings.Repeat(" ", pad))
		})
	}
	state, err := performCLIUpdate(context.Background(), manager, action)
	if action != "check" {
		fmt.Fprintln(os.Stderr)
	}
	if err != nil {
		return updateFailure(language, "update", err)
	}
	fmt.Fprintln(os.Stdout, formatUpdateState(state, language))
	return nil
}
