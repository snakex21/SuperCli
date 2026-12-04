package agent

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"supercli/internal/account/authnet"
	"supercli/internal/llm"
)

// tokenOfflineProvider is a subscription provider whose OAuth token must be
// renewed: while the fake network is down the renewal fails inside the
// accepted stream, as the Claude and Codex providers report it.
type tokenOfflineProvider struct {
	net   *fakeNetwork
	calls atomic.Int32
}

func (*tokenOfflineProvider) Name() string { return "token-offline-fixture" }

func (p *tokenOfflineProvider) Complete(ctx context.Context, _ []llm.Message, _ []llm.ToolDef) (<-chan llm.Delta, error) {
	p.calls.Add(1)
	ch := make(chan llm.Delta, 4)
	if !p.net.up() {
		dns := &net.DNSError{Err: "no such host", Name: "platform.claude.com", IsNotFound: true}
		ch <- llm.Delta{Err: authnet.FromTransport(ctx, "Claude", "the login could not be renewed", dns)}
	} else {
		ch <- llm.Delta{Content: "Token odnowiony.", FinishReason: "stop"}
	}
	close(ch)
	return ch, nil
}

// No internet while the token must be renewed: the run is not failed with
// "could not refresh the token"; it waits for the network and continues
// once it is back.
func TestTokenRefreshWithoutNetworkWaitsAndContinues(t *testing.T) {
	network := installFakeNetwork(t, time.Minute)
	p := &tokenOfflineProvider{net: network}
	l, err := NewLoop(LoopConfig{Provider: p, Registry: emptyRegistry(), MaxSteps: 2})
	if err != nil {
		t.Fatal(err)
	}
	c := runCollect(t, l, "hej")
	if c.err != nil || c.text != "Token odnowiony." {
		t.Fatalf("after the network came back: text=%q err=%v", c.text, c.err)
	}
	if network.elapsed < time.Minute || len(c.waits) == 0 {
		t.Fatalf("did not wait for the network: waited %s, %d wait events", network.elapsed, len(c.waits))
	}
	if classifyWorkerEnd(authnet.FromTransport(context.Background(), "ChatGPT", "the login could not be renewed", &net.DNSError{Err: "no such host"})) != EndCauseAuth {
		t.Fatal("an offline token renewal is not an external end cause")
	}
}
