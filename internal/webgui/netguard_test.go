package webgui

// Every test binary of this package can only reach loopback addresses
// (internal/system/netguard): a test calling a real API fails loudly.
import (
	"context"
	"errors"

	"supercli/internal/account/pricing"
	_ "supercli/internal/system/netguard"
	"supercli/internal/system/updater"
)

// No test of this package asks GitHub for the latest release: a GUI booted
// in a browser test checks for updates (update_notify is on by default),
// which used to reach api.github.com from every such test.
func init() {
	pricing.DefaultSources = func() []pricing.Source { return nil } // no real price fetches
	newApplicationUpdater = func() (applicationUpdater, error) { return noUpdateForTests{}, nil }
}

type noUpdateForTests struct{}

func (noUpdateForTests) Check(context.Context) (updater.State, error) {
	return updater.State{Status: "current"}, nil
}
func (noUpdateForTests) Download(context.Context) (updater.State, error) {
	return updater.State{}, errors.New("no downloads in tests")
}
func (noUpdateForTests) Install(context.Context) (updater.State, error) {
	return updater.State{}, errors.New("no installs in tests")
}
