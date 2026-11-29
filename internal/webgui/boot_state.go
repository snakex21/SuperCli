package webgui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Boot path (startup redesign). The page used to start empty and fetch its
// settings, session list, the last conversation's transcript and statistics
// one request at a time after every script had loaded; the statistics panel
// was drawn empty ("—") first and filled later. Now:
//
//   - index.html carries the boot state inline: the exact JSON the app's
//     first GET requests would receive (settings, health, projects, the
//     session list, and for the conversation that reopens, its latest
//     transcript page and statistics). The app's request helper answers
//     those first requests from it, so the very first render already has
//     the data, through the one normal render pipeline;
//   - app assets get a build-hash query (?v=) and are cached immutably;
//     index.html and unversioned files are revalidated (no stale JS after an
//     exe update); text assets are gzip-compressed once and kept in memory.

var assetVersionRe = regexp.MustCompile(`((?:src|href)="(?:js|locales|fonts|css)?/?[A-Za-z0-9_./-]+\.(?:js|css))"`)

type staticAssets struct {
	fsys    fs.FS
	version string
	mu      sync.Mutex
	gz      map[string][]byte
}

var (
	assetVersionOnce sync.Once
	assetVersionHash string
)

func newStaticAssets(fsys fs.FS) *staticAssets {
	// The embedded assets never change in a process: hash them once.
	assetVersionOnce.Do(func() { assetVersionHash = hashAssets(fsys) })
	return &staticAssets{fsys: fsys, version: assetVersionHash, gz: map[string][]byte{}}
}

func hashAssets(fsys fs.FS) string {
	h := sha256.New()
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, err := fs.ReadFile(fsys, p); err == nil {
			h.Write([]byte(p))
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// handler serves index.html with the boot state and the other assets with
// cache headers and gzip. api answers the boot requests in process.
func (a *staticAssets) handler(s *Server, api http.Handler) http.Handler {
	files := http.FileServer(http.FS(a.fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			a.serveIndex(w, r, s, api)
			return
		}
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if a.compressible(name) && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			if body := a.gzipped(name); body != nil {
				if ct := contentTypeFor(name); ct != "" {
					w.Header().Set("Content-Type", ct)
				}
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Vary", "Accept-Encoding")
				_, _ = w.Write(body)
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

func (a *staticAssets) compressible(name string) bool {
	switch path.Ext(name) {
	case ".js", ".css", ".json", ".svg", ".html":
		return true
	}
	return false
}

func contentTypeFor(name string) string {
	switch path.Ext(name) {
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json"
	case ".svg":
		return "image/svg+xml"
	case ".html":
		return "text/html; charset=utf-8"
	}
	return ""
}

func (a *staticAssets) gzipped(name string) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if b, ok := a.gz[name]; ok {
		return b
	}
	raw, err := fs.ReadFile(a.fsys, name)
	if err != nil {
		a.gz[name] = nil
		return nil
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	a.gz[name] = buf.Bytes()
	return a.gz[name]
}

func (a *staticAssets) serveIndex(w http.ResponseWriter, r *http.Request, s *Server, api http.Handler) {
	raw, err := fs.ReadFile(a.fsys, "index.html")
	if err != nil {
		http.Error(w, "index.html missing", http.StatusInternalServerError)
		return
	}
	html := assetVersionRe.ReplaceAllStringFunc(string(raw), func(m string) string {
		return strings.TrimSuffix(m, `"`) + "?v=" + a.version + `"`
	})
	state := bootState(r, api)
	// The saved theme on the first paint: data-theme on <html> and its
	// background inline, before any stylesheet loads.
	var st struct {
		Settings map[string]any `json:"settings"`
	}
	_ = json.Unmarshal(state["/api/settings"], &st)
	theme, _ := st.Settings["ui.theme"].(string)
	theme = themeName(theme)
	// The UI language on the first paint: static text, <html lang> and the
	// app's catalog inline (boot_locale.go).
	var health struct {
		Home  string `json:"home"`
		Model string `json:"model"`
	}
	_ = json.Unmarshal(state["/api/health"], &health)
	facts := bootFacts{home: health.Home}
	if m := strings.TrimSpace(health.Model); m != "" && !strings.EqualFold(m, "no model") {
		facts.model = m
	}
	html = localizeIndex(html, bootLanguage(r, st.Settings), facts)
	html = strings.Replace(html, "<html ", `<html data-theme="`+theme+`" `, 1)
	html = strings.Replace(html, "<head>", "<head>\n  "+themeHeadStyle(theme), 1)
	if len(state) > 0 {
		if data, err := json.Marshal(state); err == nil {
			// "</" never ends the script element early.
			safe := strings.ReplaceAll(string(data), "</", `<\/`)
			tag := `<script type="application/json" id="boot-state">` + safe + "</script>\n"
			if i := strings.Index(html, "<script"); i >= 0 {
				html = html[:i] + tag + "  " + html[i:]
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		_, _ = zw.Write([]byte(html))
		_ = zw.Close()
		return
	}
	_, _ = w.Write([]byte(html))
}

// bootState runs the app's first GET requests in process and returns their
// JSON by exact URL. A failed or slow part is left out (the app then asks
// the server as before); the whole step is bounded.
func bootState(r *http.Request, api http.Handler) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	deadline := time.Now().Add(3 * time.Second)
	get := func(u string) json.RawMessage {
		if time.Now().After(deadline) {
			return nil
		}
		req := httptest.NewRequest(http.MethodGet, u, nil).WithContext(r.Context())
		req.Host, req.RemoteAddr = r.Host, r.RemoteAddr
		for _, h := range []string{"Authorization", "Cookie", "Accept-Language"} {
			if v := r.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		body := rec.Body.Bytes()
		if rec.Code != http.StatusOK || !json.Valid(body) {
			return nil
		}
		out[u] = json.RawMessage(append([]byte(nil), body...))
		return out[u]
	}
	settings := get("/api/settings")
	get("/api/health")
	get("/api/projects")
	sessions := get("/api/sessions?limit=40")
	// The conversation that reopens on start (ui.resumeLastSession): the
	// first of the list, as the app picks it.
	var st struct {
		Settings map[string]any `json:"settings"`
	}
	_ = json.Unmarshal(settings, &st)
	if resume, _ := st.Settings["ui.resumeLastSession"].(bool); !resume {
		return out
	}
	var rows []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(sessions, &rows) != nil || len(rows) == 0 || rows[0].ID == "" {
		return out
	}
	id := url.QueryEscape(rows[0].ID)
	get("/api/transcript?id=" + id + "&limit=60")
	get("/api/stats?session=" + id)
	return out
}
