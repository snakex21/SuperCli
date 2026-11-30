// Package netguard keeps tests off the real network. A test binary that
// imports it (every package's netguard_test.go does) can only reach loopback
// addresses: resolving a real host name or dialling a non-loopback address
// through the default resolver or http.DefaultTransport panics with the
// host it tried, so a test that would call a real API (an OAuth endpoint, a
// model provider) fails loudly instead of quietly using the network.
//
// It does nothing outside test binaries. SUPERCLI_TEST_ALLOW_NETWORK=1
// disables it for a deliberate live test.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func init() {
	if !isTestBinary() || os.Getenv("SUPERCLI_TEST_ALLOW_NETWORK") == "1" {
		return
	}
	Install()
}

func isTestBinary() bool {
	name := strings.ToLower(filepath.Base(os.Args[0]))
	return strings.HasSuffix(name, ".test") || strings.HasSuffix(name, ".test.exe")
}

// ErrReservedName answers lookups of names that can never resolve (RFC 2606
// .invalid/.test/.example): tests use them on purpose for "unreachable".
var ErrReservedName = errors.New("netguard: reserved test host name does not resolve")

// Local reports whether host (a name or an IP literal) stays on this machine.
func Local(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	return false
}

func reserved(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, tld := range []string{".invalid", ".test", ".example"} {
		if host == strings.TrimPrefix(tld, ".") || strings.HasSuffix(host, tld) {
			return true
		}
	}
	return false
}

func refuse(what, host string) error {
	if reserved(host) {
		return fmt.Errorf("%w: %s", ErrReservedName, host)
	}
	panic(fmt.Sprintf("netguard: a test tried to reach the real network (%s %q); use a local mock server (httptest) or set SUPERCLI_TEST_ALLOW_NETWORK=1 for a deliberate live test", what, host))
}

// Install puts the guard on the default resolver and http.DefaultTransport.
func Install() {
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		// Only reached for names that are not loopback ("localhost" and the
		// hosts file are answered without a DNS server): the query names
		// the host, which is refused.
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			return &dnsTrap{tcp: strings.HasPrefix(network, "tcp")}, nil
		},
	}
	base := &net.Dialer{}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			host = address
		}
		if !Local(host) {
			return nil, refuse("dial", host)
		}
		return base.DialContext(ctx, network, address)
	}
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.DialContext = dial

	}
}

// dnsTrap is the "DNS server" of a test. The Go resolver writes to it as a
// stream (a 2-byte length, then the query). A query for a loopback name
// ("localhost", which Windows does not list in its hosts file) is answered
// with 127.0.0.1 / ::1; any other name is refused, naming the host.
type dnsTrap struct {
	tcp   bool
	reply []byte
	err   error
}

func (c *dnsTrap) Write(b []byte) (int, error) {
	msg := b
	if len(msg) >= 2 {
		msg = msg[2:] // length prefix: the conn is not a PacketConn
	}
	name, qtype, question := parseQuery(msg)
	if Local(name) {
		c.reply = localAnswer(msg, qtype, question)
		return len(b), nil
	}
	c.err = refuse("lookup", name)
	return 0, c.err
}

func (c *dnsTrap) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if len(c.reply) == 0 {
		return 0, errors.New("netguard: no DNS in tests")
	}
	n := copy(p, c.reply)
	c.reply = c.reply[n:]
	return n, nil
}

// parseQuery reads the question of a DNS query: the name, its type and the
// whole question section (name + type + class).
func parseQuery(msg []byte) (string, uint16, []byte) {
	if len(msg) < 13 {
		return "?", 0, nil
	}
	var labels []string
	i := 12
	for i < len(msg) {
		n := int(msg[i])
		if n == 0 {
			i++
			break
		}
		if i+1+n > len(msg) {
			return "?", 0, nil
		}
		labels = append(labels, string(msg[i+1:i+1+n]))
		i += 1 + n
	}
	if len(labels) == 0 || i+4 > len(msg) {
		return "?", 0, nil
	}
	return strings.Join(labels, "."), uint16(msg[i])<<8 | uint16(msg[i+1]), msg[12 : i+4]
}

// localAnswer is a stream-framed DNS response for a loopback name.
func localAnswer(query []byte, qtype uint16, question []byte) []byte {
	var rdata []byte
	switch qtype {
	case 1: // A
		rdata = []byte{127, 0, 0, 1}
	case 28: // AAAA
		rdata = net.IPv6loopback
	}
	resp := []byte{query[0], query[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}
	resp = append(resp, question...)
	if rdata != nil {
		resp[7] = 1 // one answer
		resp = append(resp, 0xc0, 0x0c, byte(qtype>>8), byte(qtype), 0, 1, 0, 0, 0, 60, 0, byte(len(rdata)))
		resp = append(resp, rdata...)
	}
	return append([]byte{byte(len(resp) >> 8), byte(len(resp))}, resp...)
}

func (c *dnsTrap) Close() error                       { return nil }
func (c *dnsTrap) LocalAddr() net.Addr                { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (c *dnsTrap) RemoteAddr() net.Addr               { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53} }
func (c *dnsTrap) SetDeadline(t time.Time) error      { return nil }
func (c *dnsTrap) SetReadDeadline(t time.Time) error  { return nil }
func (c *dnsTrap) SetWriteDeadline(t time.Time) error { return nil }
