package webgui

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// index.html carries the boot state and versioned asset URLs; versioned
// assets are cached immutably and gzip-compressed; the page itself is
// revalidated so an exe update never serves stale JS.
func TestBootStateAndAssetHeaders(t *testing.T) {
	srv := newTestServer(t, false)
	api := httptest.NewServer(srv.Handler())
	defer api.Close()
	get := func(u string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodGet, api.URL+u, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var r io.Reader = resp.Body
		if resp.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			r = zr
		}
		b, _ := io.ReadAll(r)
		return resp, string(b)
	}
	resp, html := get("/")
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("index headers: %v", resp.Header)
	}
	if !strings.Contains(html, `<script type="application/json" id="boot-state">`) || !strings.Contains(html, `"/api/settings"`) {
		t.Fatal("index.html has no boot state")
	}
	m := regexp.MustCompile(`src="(js/[^"]+\?v=[0-9a-f]{12})"`).FindStringSubmatch(html)
	if m == nil {
		t.Fatal("script URLs are not versioned")
	}
	resp, body := get("/" + m[1])
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") || resp.Header.Get("Content-Encoding") != "gzip" || len(body) == 0 {
		t.Fatalf("versioned asset: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = get("/" + strings.SplitN(m[1], "?", 2)[0])
	if resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("unversioned asset cache: %v", resp.Header.Get("Cache-Control"))
	}
}
