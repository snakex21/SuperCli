package app

// Every test binary of this package can only reach loopback addresses
// (internal/system/netguard): a test calling a real API fails loudly.
import (
	"supercli/internal/account/pricing"
	_ "supercli/internal/system/netguard"
)

// The app's startup refreshes prices from public sources in the
// background; in tests there are none.
func init() { pricing.DefaultSources = func() []pricing.Source { return nil } }
