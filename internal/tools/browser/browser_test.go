package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"supercli/internal/tools/web"
)

func call(t *testing.T, tool *Tool, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	result, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	return result.Text, result.Err
}

func TestBrowserValidatesBeforeStartingABrowser(t *testing.T) {
	tool := New()
	tool.start = func(context.Context) (*session, error) {
		t.Fatal("browser started for an invalid request")
		return nil, nil
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"action": "open", "url": "http://127.0.0.1:9/"}, "private or local"},
		{map[string]any{"action": "open", "url": "file:///etc/passwd"}, "http and https"},
		{map[string]any{"action": "click", "ref": "e1"}, "no page is open"},
		{map[string]any{"action": "click", "ref": "body > a"}, "ref must look like"},
		{map[string]any{"action": "hover"}, "action must be"},
	} {
		_, err := call(t, tool, tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err=%v, want %q", tc.args, err, tc.want)
		}
	}
	if text, err := call(t, tool, map[string]any{"action": "close"}); err != nil || !strings.Contains(text, "No browser") {
		t.Fatalf("close without browser: %q %v", text, err)
	}
}

func TestBrowserReportsMissingBrowserClearly(t *testing.T) {
	tool := New()
	tool.checkURL = func(context.Context, string) error { return nil }
	tool.start = func(context.Context) (*session, error) {
		return nil, errors.New("could not start a headless Chrome/Edge (install one)")
	}
	_, err := call(t, tool, map[string]any{"action": "open", "url": "https://example.org/"})
	if err == nil || !strings.Contains(err.Error(), "headless Chrome/Edge") {
		t.Fatalf("missing browser not explained: %v", err)
	}
}

var refPattern = regexp.MustCompile(`\[(e\d+)\] (\w+) "([^"]*)"`)

func refFor(t *testing.T, text, role, name string) string {
	t.Helper()
	for _, m := range refPattern.FindAllStringSubmatch(text, -1) {
		if m[2] == role && strings.Contains(m[3], name) {
			return m[1]
		}
	}
	t.Fatalf("no %s %q in:\n%s", role, name, text)
	return ""
}

// TestBrowserOpenClickTypeBack drives a real headless Chrome/Edge. It is
// skipped where none is installed. Run browser packages with -p 1.
func TestBrowserOpenClickTypeBack(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><head><title>Start</title></head><body><main><h1>Start page</h1>
<p>Static introduction text.</p><div id="app"></div>
<a href="/second">Next page</a>
<form action="/search"><input name="q" placeholder="Search"><button>Go</button></form>
<script>document.getElementById("app").textContent = "Rendered by script: 42 items";</script></main></body></html>`)
	})
	mux.HandleFunc("/second", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><head><title>Second</title></head><body><p>First quote on page two is by Marilyn Monroe.</p></body></html>`)
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<html><head><title>Results</title></head><body><p>Results for %s</p></body></html>`, r.URL.Query().Get("q"))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	tool := New()
	tool.checkURL = func(context.Context, string) error { return nil } // loopback fixture
	tool.dial = loopbackOnlyDial                                       // the guard proxy would refuse loopback
	defer tool.Close()
	text, err := call(t, tool, map[string]any{"action": "open", "url": server.URL + "/"})
	if err != nil {
		if strings.Contains(err.Error(), "no dev-only test browser") {
			t.Skip("no Chrome/Edge installed")
		}
		t.Fatal(err)
	}
	if !strings.Contains(text, "Rendered by script: 42 items") || !strings.Contains(text, "<<<page-elements ") {
		t.Fatalf("rendered DOM or fenced elements missing:\n%s", text)
	}
	link := refFor(t, text, "link", "Next page")
	box := refFor(t, text, "textbox", "Search")

	text, err = call(t, tool, map[string]any{"action": "click", "ref": link})
	if err != nil || !strings.Contains(text, "Marilyn Monroe") || !strings.Contains(text, "Navigated: ") {
		t.Fatalf("click did not follow the link: %v\n%s", err, text)
	}
	text, err = call(t, tool, map[string]any{"action": "back"})
	if err != nil || !strings.Contains(text, "Start page") {
		t.Fatalf("back failed: %v\n%s", err, text)
	}
	// The ref of a re-rendered document is assigned again in the same order.
	box = refFor(t, text, "textbox", "Search")
	text, err = call(t, tool, map[string]any{"action": "type", "ref": box, "text": "zażółć", "submit": true})
	if err != nil || !strings.Contains(text, "Results for zażółć") {
		t.Fatalf("type+submit failed: %v\n%s", err, text)
	}
	if _, err := call(t, tool, map[string]any{"action": "click", "ref": "e999"}); err == nil || !strings.Contains(err.Error(), "no element with that ref") {
		t.Fatalf("stale ref not explained: %v", err)
	}
	text, err = call(t, tool, map[string]any{"action": "close"})
	if err != nil || text != "Browser closed." || tool.sess != nil {
		t.Fatalf("close failed: %q %v", text, err)
	}
}

func TestGuardProxyRefusesPrivateAddresses(t *testing.T) {
	hits := 0
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		fmt.Fprint(w, "internal secret")
	}))
	defer internal.Close()
	proxy, err := startGuardProxy(web.PublicDialContext)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	proxyURL, _ := url.Parse("http://" + proxy.addr())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	resp, err := client.Get(internal.URL + "/")
	if err == nil {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || strings.Contains(string(body), "internal secret") {
			t.Fatalf("proxy reached a loopback address: %d %s", resp.StatusCode, body)
		}
	}
	// HTTPS goes through CONNECT, which must be refused the same way.
	host := strings.TrimPrefix(internal.URL, "http://")
	conn, err := net.Dial("tcp", proxy.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", host, host)
	reply := make([]byte, 64)
	n, _ := conn.Read(reply)
	if !strings.Contains(string(reply[:n]), "403") {
		t.Fatalf("CONNECT to loopback not refused: %q", reply[:n])
	}
	if hits != 0 {
		t.Fatalf("internal server was contacted %d times", hits)
	}
}

func TestCloseAllClosesEveryOpenBrowser(t *testing.T) {
	closed := 0
	a, b, idle := New(), New(), New()
	a.sess = &session{closer: func() { closed++ }}
	b.sess = &session{closer: func() { closed++ }}
	a.touchLocked()
	CloseAll()
	if closed != 2 || a.sess != nil || b.sess != nil || idle.sess != nil || a.idle != nil {
		t.Fatalf("CloseAll left browsers open: closed=%d", closed)
	}
	CloseAll() // idempotent
	if closed != 2 {
		t.Fatalf("closed twice: %d", closed)
	}
}

// loopbackOnlyDial lets the page reach the local fixture through the tool's
// proxy but nothing else: headless Chrome also makes background requests
// (component updates to clients2.google.com) that went through the proxy to
// the real network, slowing the test and making it depend on the internet.
func loopbackOnlyDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("test proxy: %s is not the local fixture", host)
	}
	return (&net.Dialer{}).DialContext(ctx, network, address)
}
