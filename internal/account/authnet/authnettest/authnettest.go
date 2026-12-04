// Package authnettest simulates a provider that is out of reach and then
// comes back, for tests of token refresh and account requests. Loopback
// only: tests never reach a real provider (internal/system/netguard).
package authnettest

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// Host is a loopback address that answers nothing (connection refused, as
// with no network) until Online starts serving handler on the same address,
// so a client keeps its URL across the outage, like a real provider.
type Host struct {
	URL     string
	addr    string
	handler http.Handler
	once    sync.Once
	srv     *httptest.Server
	// Conns counts the connections the server accepted (a pooled connection
	// reused for a request is not counted again).
	Conns atomic.Int32
	t     *testing.T
}

// Offline returns a Host that is out of reach until Online is called.
func Offline(t *testing.T, handler http.Handler) *Host {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	h := &Host{URL: "http://" + addr, addr: addr, handler: handler, t: t}
	t.Cleanup(func() {
		if h.srv != nil {
			h.srv.Close()
		}
	})
	return h
}

// Online starts serving on the Host's address (the network is back).
func (h *Host) Online() {
	h.t.Helper()
	h.once.Do(func() {
		ln, err := net.Listen("tcp", h.addr)
		if err != nil {
			h.t.Fatalf("authnettest: the address %s could not be served again: %v", h.addr, err)
		}
		srv := httptest.NewUnstartedServer(h.handler)
		_ = srv.Listener.Close()
		srv.Listener = ln
		srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				h.Conns.Add(1)
			}
		}
		srv.Start()
		h.srv = srv
	})
}
