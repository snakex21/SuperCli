package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func mustPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil || !strings.Contains(fmt.Sprint(r), want) {
			t.Fatalf("want a netguard panic naming %q, got %v", want, r)
		}
	}()
	fn()
}

func TestLoopbackWorksAndRealHostsAreRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer server.Close()
	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("loopback refused: %v", err)
	}
	resp.Body.Close()
	if addrs, err := net.DefaultResolver.LookupHost(context.Background(), "localhost"); err != nil || len(addrs) == 0 {
		t.Fatalf("localhost: %v %v", addrs, err)
	}
	for host, local := range map[string]bool{"127.0.0.1": true, "::1": true, "localhost": true, "app.localhost": true, "api.anthropic.com": false, "203.0.113.7": false} {
		if Local(host) != local {
			t.Errorf("Local(%q) = %v", host, !local)
		}
	}
	mustPanic(t, "api.anthropic.com", func() { _ = refuse("dial", "api.anthropic.com") })
	// Reserved names (RFC 2606) stay a plain error: tests use them for
	// "unreachable" on purpose.
	if _, err := http.Get("http://proxy.invalid/"); err == nil || !errors.Is(err, ErrReservedName) {
		t.Fatalf("reserved name: %v", err)
	}
}

// A real request from a test binary ends that binary with a message naming
// the host (the panic happens on the transport's or resolver's goroutine).
func TestRealRequestEndsTheTestBinary(t *testing.T) {
	if target := os.Getenv("NETGUARD_CHILD"); target != "" {
		if strings.HasPrefix(target, "dial:") {
			_, _ = (&net.Dialer{}).DialContext(context.Background(), "tcp", strings.TrimPrefix(target, "dial:"))
		} else {
			_, _ = http.Get(target)
		}
		t.Fatal("the request was not stopped")
	}
	for target, host := range map[string]string{
		"https://api.anthropic.com/v1/messages": "api.anthropic.com",
		"dial:auth.openai.com:443":              "auth.openai.com",
		"http://203.0.113.7/":                   "203.0.113.7",
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRealRequestEndsTheTestBinary$")
		cmd.Env = append(os.Environ(), "NETGUARD_CHILD="+target)
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "netguard: a test tried to reach the real network") || !strings.Contains(string(out), host) {
			t.Errorf("%s: err=%v output: %s", target, err, out)
		}
	}
}

// Every package with tests imports the guard, so no test binary can reach
// the real network (two tests once reached real OAuth endpoints).
func TestEveryTestPackageImportsTheGuard(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found")
	}
	var missing []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "third_party" || name == "node_modules") {
				return filepath.SkipDir
			}
			if rel, _ := filepath.Rel(root, path); filepath.ToSlash(rel) == "test/go/eval" {
				return filepath.SkipDir // fixture projects, not this module's packages
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		if _, err := os.Stat(filepath.Join(dir, "netguard_test.go")); err != nil {
			rel, _ := filepath.Rel(root, dir)
			missing = append(missing, filepath.ToSlash(rel))
		}
		return nil
	})
	seen := map[string]bool{}
	var out []string
	for _, m := range missing {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	if len(out) > 0 {
		t.Fatalf("test packages without netguard_test.go (add: import _ \"supercli/internal/system/netguard\"): %v", out)
	}
}
