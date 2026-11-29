package claudeauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tokenServer rotates tokens on every refresh: access-N / refresh-N.
type tokenServer struct {
	refreshes atomic.Int32
	reject    atomic.Bool
	status    int
	body      string
	gate      chan struct{} // optional: blocks each refresh until closed
}

func (s *tokenServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["grant_type"] != "refresh_token" {
			t.Errorf("unexpected grant %v", body["grant_type"])
		}
		if s.gate != nil {
			<-s.gate
		}
		if s.reject.Load() {
			w.WriteHeader(s.status)
			fmt.Fprint(w, s.body)
			return
		}
		n := s.refreshes.Add(1)
		fmt.Fprintf(w, `{"access_token":"access-%d","refresh_token":"refresh-%d","expires_in":3600}`, n, n)
	}
}

func seed(t *testing.T, mgr *Manager, expires time.Time) {
	t.Helper()
	if err := mgr.save(Tokens{AccessToken: "access-0", RefreshToken: "refresh-0", ExpiresAt: expires, LoginID: "sha256:abc"}); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshBeforeExpiryPersistsRotatedTokens(t *testing.T) {
	ts := &tokenServer{}
	srv := httptest.NewServer(ts.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	mgr := NewManager(dir, Options{TokenURL: srv.URL})
	// 30 s left: inside the one-minute margin, so it is renewed proactively.
	seed(t, mgr, time.Now().Add(30*time.Second))
	token, err := mgr.AccessToken(context.Background(), false)
	if err != nil || token != "access-1" {
		t.Fatalf("token=%q err=%v", token, err)
	}
	saved, _ := NewManager(dir, Options{}).load()
	if saved.RefreshToken != "refresh-1" || saved.LoginID != "sha256:abc" || !saved.ExpiresAt.After(time.Now().Add(50*time.Minute)) {
		t.Fatalf("rotation not persisted: refresh=%q login=%q", saved.RefreshToken, saved.LoginID)
	}
	// A valid token is used as is.
	if token, _ := mgr.AccessToken(context.Background(), false); token != "access-1" || ts.refreshes.Load() != 1 {
		t.Fatalf("valid token refreshed again: %q / %d", token, ts.refreshes.Load())
	}
}

func TestParallel401sShareOneRefresh(t *testing.T) {
	ts := &tokenServer{gate: make(chan struct{})}
	srv := httptest.NewServer(ts.handler(t))
	defer srv.Close()
	dir := t.TempDir()
	seed(t, NewManager(dir, Options{TokenURL: srv.URL}), time.Now().Add(time.Hour))
	var wg sync.WaitGroup
	tokens := make([]string, 16)
	errs := make([]error, 16)
	for i := range tokens {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Every request was rejected with the same (revoked) access token.
			tokens[i], errs[i] = NewManager(dir, Options{TokenURL: srv.URL}).RefreshRejected(context.Background(), "access-0")
		}(i)
	}
	time.Sleep(50 * time.Millisecond)
	close(ts.gate)
	wg.Wait()
	for i := range tokens {
		if errs[i] != nil || tokens[i] != "access-1" {
			t.Fatalf("request %d: %q / %v", i, tokens[i], errs[i])
		}
	}
	if n := ts.refreshes.Load(); n != 1 {
		t.Fatalf("refreshes=%d, want 1 (single-flight)", n)
	}
	// A 401 for the renewed token itself renews again.
	if token, err := NewManager(dir, Options{TokenURL: srv.URL}).RefreshRejected(context.Background(), "access-1"); err != nil || token != "access-2" {
		t.Fatalf("second rejection: %q / %v", token, err)
	}
}

func TestInvalidRefreshTokenMarksSessionExpired(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		expired bool
	}{
		{"invalid_grant", http.StatusBadRequest, `{"error":"invalid_grant","error_description":"refresh-0 revoked"}`, true},
		{"unauthorized", http.StatusUnauthorized, `refresh-0`, true},
		{"server error is temporary", http.StatusInternalServerError, `oops`, false},
		{"other 400 is temporary", http.StatusBadRequest, `{"error":"invalid_request"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := &tokenServer{status: tc.status, body: tc.body}
			ts.reject.Store(true)
			srv := httptest.NewServer(ts.handler(t))
			defer srv.Close()
			dir := t.TempDir()
			mgr := NewManager(dir, Options{TokenURL: srv.URL})
			seed(t, mgr, time.Now().Add(-time.Minute))
			_, err := mgr.AccessToken(context.Background(), false)
			if err == nil || strings.Contains(err.Error(), "refresh-0") {
				t.Fatalf("unsafe or missing error: %v", err)
			}
			if got := errors.Is(err, ErrSessionExpired); got != tc.expired {
				t.Fatalf("ErrSessionExpired=%v want %v (%v)", got, tc.expired, err)
			}
			if mgr.SessionExpired() != tc.expired || mgr.LoggedIn() == tc.expired {
				t.Fatalf("expired=%v loggedIn=%v", mgr.SessionExpired(), mgr.LoggedIn())
			}
			if !tc.expired {
				return
			}
			// No further network attempts once the session is known dead.
			ts.reject.Store(false)
			if _, err := mgr.AccessToken(context.Background(), true); !errors.Is(err, ErrSessionExpired) {
				t.Fatalf("forced refresh after expiry: %v", err)
			}
			if ts.refreshes.Load() != 0 {
				t.Fatal("expired session still hits the token endpoint")
			}
			saved, _ := mgr.load()
			if saved.AccessToken != "access-0" || saved.LoginID != "sha256:abc" {
				t.Fatal("expiry discarded the saved login identity")
			}
		})
	}
}

func TestRejectedRefreshAfterRotationByAnotherProcessIsNotExpiry(t *testing.T) {
	dir := t.TempDir()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Another SuperCli process rotated the refresh token first.
		if err := NewManager(dir, Options{}).save(Tokens{AccessToken: "other-access", RefreshToken: "other-refresh", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()
	mgr := NewManager(dir, Options{TokenURL: srv.URL})
	seed(t, mgr, time.Now().Add(-time.Minute))
	token, err := mgr.AccessToken(context.Background(), false)
	if err != nil || token != "other-access" || mgr.SessionExpired() {
		t.Fatalf("token=%q err=%v expired=%v", token, err, mgr.SessionExpired())
	}
}

func TestUsage401RefreshesOnceAndRetries(t *testing.T) {
	ts := &tokenServer{}
	tokenSrv := httptest.NewServer(ts.handler(t))
	defer tokenSrv.Close()
	var usageCalls atomic.Int32
	usageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		usageCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer access-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"five_hour":{"utilization":12,"resets_at":%q}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	}))
	defer usageSrv.Close()
	mgr := NewManager(t.TempDir(), Options{TokenURL: tokenSrv.URL, UsageURL: usageSrv.URL})
	seed(t, mgr, time.Now().Add(time.Hour))
	usage, err := mgr.RefreshUsage(context.Background())
	if err != nil || len(usage.Windows) != 1 || *usage.Windows[0].UsedPercent != 12 {
		t.Fatalf("usage=%+v err=%v", usage, err)
	}
	if usageCalls.Load() != 2 || ts.refreshes.Load() != 1 {
		t.Fatalf("usage calls=%d refreshes=%d", usageCalls.Load(), ts.refreshes.Load())
	}
	if got := mgr.Usage(); got == nil || len(got.Windows) != 1 {
		t.Fatal("refreshed usage not saved for the same login")
	}
}

func TestUsageWithExpiredSessionReportsSessionExpired(t *testing.T) {
	ts := &tokenServer{status: http.StatusBadRequest, body: `{"error":"invalid_grant"}`}
	ts.reject.Store(true)
	tokenSrv := httptest.NewServer(ts.handler(t))
	defer tokenSrv.Close()
	usageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer usageSrv.Close()
	mgr := NewManager(t.TempDir(), Options{TokenURL: tokenSrv.URL, UsageURL: usageSrv.URL})
	seed(t, mgr, time.Now().Add(time.Hour))
	if _, err := mgr.RefreshUsage(context.Background()); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("err=%v", err)
	}
	if !mgr.SessionExpired() {
		t.Fatal("session not marked expired")
	}
}
