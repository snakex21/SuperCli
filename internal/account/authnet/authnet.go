// Package authnet tells a network failure of an OAuth token or account
// request apart from a rejected login, for every subscription provider
// (Claude, ChatGPT/Codex) and their account rotation.
//
// Without a network a token refresh fails, but the login is fine: the
// failure is transient, the account must not be marked as needing a new
// sign-in, and the next attempt (automatic, or the user's refresh button) is
// a real new request. A token endpoint that answers that the refresh token is
// invalid is the opposite case: only a new sign-in helps.
package authnet

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// OfflineError: the provider could not be reached (no network, DNS failure,
// connection reset or refused, no answer in time). Nothing is wrong with the
// login; the request is repeated when the connection is back.
type OfflineError struct {
	Provider string // "Claude", "ChatGPT"
	Action   string // what could not be done, e.g. "the login could not be renewed"
	Err      error  // the transport error
}

func (e *OfflineError) Error() string {
	return fmt.Sprintf("%s: no network connection; %s and is retried when the connection is back (%v)", e.Provider, e.Action, e.Err)
}

func (e *OfflineError) Unwrap() error { return e.Err }

// IsOffline reports a request that failed because the provider could not be
// reached.
func IsOffline(err error) bool {
	var offline *OfflineError
	return errors.As(err, &offline)
}

// RejectedError: the token endpoint answered that the saved login (refresh
// token) is no longer valid. Only a new sign-in helps.
type RejectedError struct {
	Provider string
	Status   int
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("%s: the server rejected the saved login (HTTP %d); sign in again", e.Provider, e.Status)
}

// IsRejected reports a login the token endpoint rejected.
func IsRejected(err error) bool {
	var rejected *RejectedError
	return errors.As(err, &rejected)
}

// FromTransport classifies an error of http.Client.Do for a token or account
// request. The caller's own cancellation stays as it is; a certificate
// problem is not a lost network (a retry cannot fix it); anything else is
// OfflineError.
func FromTransport(ctx context.Context, provider, action string, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return fmt.Errorf("%s: %s: %w", provider, action, ctx.Err())
	}
	var certificate *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &certificate) || errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &invalid) {
		return fmt.Errorf("%s: %s: the server's certificate was not accepted (%v)", provider, action, err)
	}
	return &OfflineError{Provider: provider, Action: action, Err: err}
}

// NewClient is the HTTP client of token and account requests. Every request
// opens its own connection: a connection pooled before the network went away
// (dead, but not yet known to be dead) is never reused, so an attempt after
// the connection is back - automatic or the user's refresh button - really
// reaches the server. Token requests are rare; the extra handshake is cheap.
func NewClient(timeout time.Duration) *http.Client {
	var transport http.RoundTripper = http.DefaultTransport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		t := base.Clone()
		t.DisableKeepAlives = true
		transport = t
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}
