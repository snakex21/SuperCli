package llm

import (
	"net/http"
	"time"
)

// HTTP/2 connection health check of the model transports. Go's HTTP/2
// client sends no pings by default, so a connection that died while the
// network was away (Wi-Fi switch, router restart, sleep) stays in the pool
// and the next request waits on it until a timeout, even though the network
// is back. With pings, a connection with no frames for connPingAfter is
// probed and closed when the ping is not answered within connPingTimeout;
// the next request opens a new one.
const (
	connPingAfter   = 30 * time.Second
	connPingTimeout = 15 * time.Second
)

func withConnectionHealthCheck(t *http.Transport) *http.Transport {
	if t == nil {
		return nil
	}
	cfg := &http.HTTP2Config{}
	if t.HTTP2 != nil {
		copied := *t.HTTP2
		cfg = &copied
	}
	if cfg.SendPingTimeout <= 0 {
		cfg.SendPingTimeout = connPingAfter
	}
	if cfg.PingTimeout <= 0 {
		cfg.PingTimeout = connPingTimeout
	}
	t.HTTP2 = cfg
	return t
}
