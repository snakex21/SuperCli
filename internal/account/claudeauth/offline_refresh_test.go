package claudeauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supercli/internal/account/authnet"
	"supercli/internal/account/authnet/authnettest"
)

// No internet: the token refresh fails, but the login is fine. The error
// says "no network" (not "rejected"), the account is not marked as needing
// a new sign-in, and once the connection is back the next attempt - the
// refresh button forces one - really reaches the server and succeeds.
func TestRefreshWithoutNetworkKeepsLoginAndWorksWhenOnline(t *testing.T) {
	ts := &tokenServer{}
	host := authnettest.Offline(t, ts.handler(t))
	dir := t.TempDir()
	mgr := NewManager(dir, Options{TokenURL: host.URL})
	seed(t, mgr, time.Now().Add(-time.Minute)) // expired: every request must refresh

	for attempt := 1; attempt <= 2; attempt++ {
		_, err := mgr.AccessToken(context.Background(), true)
		if !authnet.IsOffline(err) || errors.Is(err, ErrSessionExpired) || authnet.IsRejected(err) {
			t.Fatalf("offline attempt %d: %v", attempt, err)
		}
		if !strings.HasPrefix(err.Error(), "Claude: no network connection; the login could not be renewed") {
			t.Fatalf("offline error text: %q", err)
		}
	}
	if !mgr.LoggedIn() || mgr.SessionExpired() {
		t.Fatal("a network failure marked the login as needing a new sign-in")
	}
	if saved, _ := mgr.load(); saved.ReauthRequired || saved.RefreshToken != "refresh-0" {
		t.Fatalf("the saved login changed while offline: %+v", saved)
	}

	host.Online()
	token, err := mgr.AccessToken(context.Background(), true)
	if err != nil || token != "access-1" {
		t.Fatalf("after the network came back: token=%q err=%v", token, err)
	}
	// The refresh button: every press is a real new request on a fresh
	// connection (a connection pooled before an outage may be dead).
	before := host.Conns.Load()
	for i := 0; i < 2; i++ {
		if _, err := mgr.AccessToken(context.Background(), true); err != nil {
			t.Fatal(err)
		}
	}
	if got := host.Conns.Load() - before; got != 2 || ts.refreshes.Load() != 3 {
		t.Fatalf("forced refreshes: %d new connections, %d token requests; want 2 and 3", got, ts.refreshes.Load())
	}
}

// A rejected refresh token is the other case: only a new sign-in helps, and
// the message says so (not "no network").
func TestRejectedRefreshIsNotReportedAsOffline(t *testing.T) {
	ts := &tokenServer{status: http.StatusBadRequest, body: `{"error":"invalid_grant"}`}
	ts.reject.Store(true)
	srv := httptest.NewServer(ts.handler(t))
	defer srv.Close()
	mgr := NewManager(t.TempDir(), Options{TokenURL: srv.URL})
	seed(t, mgr, time.Now().Add(-time.Minute))
	_, err := mgr.AccessToken(context.Background(), true)
	if !errors.Is(err, ErrSessionExpired) || authnet.IsOffline(err) || !mgr.SessionExpired() {
		t.Fatalf("rejected refresh: %v (expired=%v)", err, mgr.SessionExpired())
	}
	if strings.Contains(err.Error(), "no network") {
		t.Fatalf("a rejected login reported as no network: %q", err)
	}
}

// The usage request without a network says "no network" too.
func TestUsageWithoutNetworkSaysNoNetwork(t *testing.T) {
	host := authnettest.Offline(t, http.NotFoundHandler())
	mgr := NewManager(t.TempDir(), Options{UsageURL: host.URL + "/api/oauth/usage"})
	seed(t, mgr, time.Now().Add(time.Hour))
	_, err := mgr.RefreshUsage(context.Background())
	if !authnet.IsOffline(err) || !strings.HasPrefix(err.Error(), "Claude: no network connection; ") {
		t.Fatalf("usage without network: %v", err)
	}
}
