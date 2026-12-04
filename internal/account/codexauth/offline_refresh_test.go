package codexauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/account/authnet"
	"supercli/internal/account/authnet/authnettest"
)

func seedCodex(t *testing.T, dir string) *Manager {
	t.Helper()
	mgr := NewManagerFor(dir, DefaultAccount, Options{})
	af := &AuthFile{Tokens: &TokenData{AccessToken: "access-0", RefreshToken: "refresh-0"}, LastRefresh: time.Now().Add(-time.Hour)}
	if err := Save(mgr.Path(), af); err != nil {
		t.Fatal(err)
	}
	return mgr
}

func codexTokenHandler(n *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["grant_type"] != "refresh_token" {
			http.Error(w, "bad grant", http.StatusBadRequest)
			return
		}
		i := n.Add(1)
		fmt.Fprintf(w, `{"access_token":"access-%d","refresh_token":"refresh-%d"}`, i, i)
	}
}

// No internet: the ChatGPT refresh fails with "no network", auth.json is
// left as it was (still signed in), and the refresh after the connection is
// back reaches the server on a fresh connection and succeeds.
func TestCodexRefreshWithoutNetworkThenOnline(t *testing.T) {
	var refreshes atomic.Int32
	host := authnettest.Offline(t, codexTokenHandler(&refreshes))
	dir := t.TempDir()
	seedCodex(t, dir)
	mgr := NewManagerFor(dir, DefaultAccount, Options{Issuer: host.URL})

	_, err := mgr.Refresh(context.Background())
	if !authnet.IsOffline(err) || authnet.IsRejected(err) || !strings.HasPrefix(err.Error(), "ChatGPT: no network connection; the login could not be renewed") {
		t.Fatalf("offline refresh: %v", err)
	}
	if !mgr.LoggedIn() {
		t.Fatal("a network failure signed the account out")
	}
	if af, _ := Load(mgr.Path()); af.Tokens.RefreshToken != "refresh-0" || af.Tokens.AccessToken != "access-0" {
		t.Fatalf("auth.json changed while offline: %+v", af.Tokens)
	}

	host.Online()
	for i := 1; i <= 2; i++ {
		token, err := mgr.Refresh(context.Background())
		if err != nil || token != fmt.Sprintf("access-%d", i) {
			t.Fatalf("refresh %d after the network came back: %q %v", i, token, err)
		}
	}
	if host.Conns.Load() != 2 {
		t.Fatalf("refreshes reused a pooled connection: %d connections for 2 refreshes", host.Conns.Load())
	}
}

// A rejected refresh token says "sign in again", never "no network"; a
// server error is neither (try again later) and leaks no response body.
func TestCodexRefreshRejectedVersusServerError(t *testing.T) {
	cases := []struct {
		status   int
		body     string
		rejected bool
	}{
		{http.StatusUnauthorized, `{"error":"unauthorized"}`, true},
		{http.StatusBadRequest, `{"error":"invalid_grant","error_description":"secret-echo"}`, true},
		{http.StatusBadRequest, `{"error":{"code":"refresh_token_reused","message":"secret-echo"}}`, true},
		{http.StatusServiceUnavailable, `secret-echo`, false},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			fmt.Fprint(w, c.body)
		}))
		dir := t.TempDir()
		seedCodex(t, dir)
		_, err := NewManagerFor(dir, DefaultAccount, Options{Issuer: srv.URL}).Refresh(context.Background())
		srv.Close()
		if authnet.IsRejected(err) != c.rejected || authnet.IsOffline(err) || strings.Contains(err.Error(), "secret-echo") {
			t.Fatalf("HTTP %d %s: %v", c.status, c.body, err)
		}
		if c.rejected && !strings.Contains(err.Error(), "sign in again") {
			t.Fatalf("rejected login text: %q", err)
		}
	}
}
