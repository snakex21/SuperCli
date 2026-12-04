package llm

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/account/authnet"
	"supercli/internal/account/claudeauth"
	"supercli/internal/account/codexauth"
)

func offlineTokenError() error {
	dns := &net.DNSError{Err: "no such host", Name: "platform.claude.com", IsNotFound: true}
	return authnet.FromTransport(context.Background(), "Claude", "the login could not be renewed", dns)
}

// A token refresh without a network is a transient failure of the request
// (retried when the connection is back), never a permanent auth error.
func TestAuthOfflineIsTransient(t *testing.T) {
	err := fmt.Errorf("codex auth expired and refresh failed: %w", offlineTokenError())
	if !IsAuthOffline(err) || ClassifyProviderError(err) != RetryTransient || !ShouldRetryProviderError(err) {
		t.Fatalf("offline token refresh: class %v", ClassifyProviderError(err))
	}
	rejected := &authnet.RejectedError{Provider: "ChatGPT", Status: 401}
	if IsAuthOffline(rejected) || ClassifyProviderError(rejected) == RetryTransient {
		t.Fatal("a rejected login classified as transient")
	}
	if IsAuthOffline(claudeauth.ErrSessionExpired) {
		t.Fatal("an expired session classified as offline")
	}
}

// Statistics: an offline failure is retried with a short backoff (5 s, 10 s,
// ... up to the normal minute), so the error disappears soon after the
// connection is back; a remembered failure makes the account due again even
// with a fresh snapshot.
func TestSubscriptionRefreshRetriesSoonAfterOfflineFailure(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	used, reset := 20.0, now.Add(3*time.Hour)
	writeClaudeLogin(t, dir, &claudeauth.UsageSnapshot{CapturedAt: now, Windows: []claudeauth.UsageWindow{{ID: "five_hour", WindowSeconds: 18000, UsedPercent: &used, ResetsAt: &reset, CapturedAt: now}}})
	var calls atomic.Int32
	offline := true
	r := &SubscriptionUsageRefresher{Now: func() time.Time { return now }, Claude: func(context.Context, string) error {
		calls.Add(1)
		if offline {
			return offlineTokenError()
		}
		return nil
	}}
	identity := claudeauth.NewManager(dir, claudeauth.Options{}).Identity()
	r.RefreshDue(context.Background(), dir, codexauth.Options{}, "claude")
	if calls.Load() != 1 || !strings.Contains(r.LastClaudeError(identity), "no network connection") {
		t.Fatalf("first offline attempt: calls=%d error=%q", calls.Load(), r.LastClaudeError(identity))
	}
	// 5 s later: retried (the snapshot is fresh, but the failure is due).
	now = now.Add(SubscriptionOfflineRetryBase)
	r.RefreshDue(context.Background(), dir, codexauth.Options{}, "")
	if calls.Load() != 2 {
		t.Fatalf("not retried %s after an offline failure: calls=%d", SubscriptionOfflineRetryBase, calls.Load())
	}
	// Backoff doubles: 5 s later is too early, 10 s is not.
	now = now.Add(SubscriptionOfflineRetryBase)
	r.RefreshDue(context.Background(), dir, codexauth.Options{}, "")
	if calls.Load() != 2 {
		t.Fatal("offline retries not backed off")
	}
	offline = false // the connection is back
	now = now.Add(SubscriptionOfflineRetryBase)
	if refreshed, _ := r.RefreshDue(context.Background(), dir, codexauth.Options{}, ""); !refreshed || calls.Load() != 3 {
		t.Fatalf("not refreshed after the connection came back: calls=%d", calls.Load())
	}
	if e := r.LastClaudeError(identity); e != "" {
		t.Fatalf("the offline error stayed after a success: %q", e)
	}
	// Online again: the normal throttle and snapshot age apply.
	now = now.Add(SubscriptionOfflineRetryBase)
	r.RefreshDue(context.Background(), dir, codexauth.Options{}, "")
	if calls.Load() != 3 {
		t.Fatal("refreshed again without need after success")
	}
}
