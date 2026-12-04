package llm

import "supercli/internal/account/authnet"

// IsAuthOffline reports a request that failed because the OAuth token (or
// account) endpoint could not be reached: no network, not a rejected login.
// It is transient: the request is repeated once the connection is back, and
// the account is never marked as needing a new sign-in for it.
func IsAuthOffline(err error) bool { return authnet.IsOffline(err) }
