package windowautomation

// Every test binary of this package can only reach loopback addresses
// (internal/system/netguard): a test calling a real API fails loudly.
import _ "supercli/internal/system/netguard"
