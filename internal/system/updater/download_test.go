package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// largeBundle is a valid update bundle padded with incompressible data, so a
// throttled transfer takes a while.
func largeBundle(t *testing.T, padding int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, name := range []string{"supercli.exe", "supercli-web.exe"} {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0755)
		file, err := archive.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		file.Write([]byte("new " + name))
	}
	pad := make([]byte, padding)
	rand.Read(pad)
	file, err := archive.CreateHeader(&zip.FileHeader{Name: "padding.bin", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	file.Write(pad)
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// downloadFixture serves release metadata normally and the bundle through
// serveBundle. The client keeps a short total timeout like the old updater:
// metadata fits in it, the bundle download must not depend on it.
func downloadFixture(t *testing.T, bundle []byte, digest string, serveBundle func(http.ResponseWriter, *http.Request)) *Manager {
	t.Helper()
	if digest == "" {
		sum := sha256.Sum256(bundle)
		digest = hex.EncodeToString(sum[:])
	}
	asset := Asset{OS: "windows", Arch: "amd64", File: bundleName("1.0.1", "windows", "amd64"), SHA256: digest, Size: int64(len(bundle))}
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			json.NewEncoder(w).Encode(release{Tag: "v1.0.1", URL: server.URL + "/release", Assets: []releaseAsset{{Name: ManifestName, URL: server.URL + "/manifest"}, {Name: asset.File, URL: server.URL + "/bundle", Size: asset.Size}}})
		case "/manifest":
			json.NewEncoder(w).Encode(Manifest{Version: "1.0.1", Assets: []Asset{asset}})
		case "/bundle":
			serveBundle(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	manager := newManager(t.TempDir(), "1.0.0")
	manager.OS, manager.Arch = "windows", "amd64"
	manager.LatestURL = server.URL + "/latest"
	client := server.Client()
	client.Timeout = 400 * time.Millisecond
	manager.Client = client
	manager.StallTimeout = 300 * time.Millisecond
	manager.RetryDelay = func(int) time.Duration { return 5 * time.Millisecond }
	return manager
}

// rangeStart reads "bytes=N-" (0 without a Range header).
func rangeStart(t *testing.T, r *http.Request) int {
	value := r.Header.Get("Range")
	if value == "" {
		return 0
	}
	start, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(value, "bytes="), "-"))
	if err != nil {
		t.Errorf("bad Range %q", value)
	}
	return start
}

// writeSlowly sends data in small chunks with pauses between them.
func writeSlowly(w http.ResponseWriter, r *http.Request, data []byte, chunk int, pause time.Duration) bool {
	flusher := w.(http.Flusher)
	for len(data) > 0 {
		n := min(chunk, len(data))
		if _, err := w.Write(data[:n]); err != nil {
			return false
		}
		flusher.Flush()
		data = data[n:]
		select {
		case <-r.Context().Done():
			return false
		case <-time.After(pause):
		}
	}
	return true
}

// A slow but steady transfer outlasts any total timeout and still succeeds;
// progress is reported and ends at the full size.
func TestDownloadSlowSteadyTransferSucceedsPastTotalTimeout(t *testing.T) {
	bundle := largeBundle(t, 512<<10)
	manager := downloadFixture(t, bundle, "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(bundle)))
		writeSlowly(w, r, bundle, 16<<10, 30*time.Millisecond)
	})
	var mu sync.Mutex
	var reports []Progress
	manager.SetProgress(func(p Progress) {
		mu.Lock()
		reports = append(reports, p)
		mu.Unlock()
	})
	started := time.Now()
	state, err := manager.Download(context.Background())
	if err != nil || state.Status != "downloaded" {
		t.Fatalf("download=%+v err=%v", state, err)
	}
	if elapsed := time.Since(started); elapsed < 2*manager.Client.Timeout {
		t.Fatalf("transfer took %s; the test must outlast the %s total timeout", elapsed, manager.Client.Timeout)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reports) < 3 {
		t.Fatalf("too few progress reports: %+v", reports)
	}
	last := reports[len(reports)-1]
	if last.Done != int64(len(bundle)) || last.Total != int64(len(bundle)) {
		t.Fatalf("final progress %+v, want %d", last, len(bundle))
	}
	for i := 1; i < len(reports); i++ {
		if reports[i].Done < reports[i-1].Done {
			t.Fatalf("progress went back: %+v", reports)
		}
	}
}

// A transfer that stops sending fails after the stall timeout, and every
// resume attempt that receives nothing counts towards giving up.
func TestDownloadStalledTransferFailsAfterStallTimeout(t *testing.T) {
	bundle := largeBundle(t, 256<<10)
	var requests atomic.Int32
	manager := downloadFixture(t, bundle, "", func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		start := rangeStart(t, r)
		w.Header().Set("Content-Length", strconv.Itoa(len(bundle)-start))
		if start > 0 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(bundle)-1, len(bundle)))
			w.WriteHeader(http.StatusPartialContent)
		}
		if start == 0 {
			w.Write(bundle[:len(bundle)/2])
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done() // stalls until the client gives up
	})
	started := time.Now()
	_, err := manager.Download(context.Background())
	elapsed := time.Since(started)
	if !errors.Is(err, ErrStalled) || Reason(err) != ReasonSlow {
		t.Fatalf("err=%v reason=%q, want a stall", err, Reason(err))
	}
	if elapsed < manager.StallTimeout || elapsed > 20*manager.StallTimeout {
		t.Fatalf("stall detected after %s (timeout %s)", elapsed, manager.StallTimeout)
	}
	if got := requests.Load(); got != 1+maxIdleAttempts {
		t.Fatalf("requests=%d, want the first one plus %d idle resumes", got, maxIdleAttempts)
	}
}

// A connection dropped midway resumes with a Range request from the bytes
// already written, and the joined file passes the size and SHA-256 check.
func TestDownloadDroppedConnectionResumesWithRange(t *testing.T) {
	bundle := largeBundle(t, 256<<10)
	var mu sync.Mutex
	var starts []int
	manager := downloadFixture(t, bundle, "", func(w http.ResponseWriter, r *http.Request) {
		start := rangeStart(t, r)
		mu.Lock()
		starts = append(starts, start)
		first := len(starts) == 1
		mu.Unlock()
		if first {
			w.Header().Set("Content-Length", strconv.Itoa(len(bundle)))
			w.Write(bundle[:len(bundle)/3])
			w.(http.Flusher).Flush()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close() // the connection breaks off mid-body
			}
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(bundle)-1, len(bundle)))
		w.Header().Set("Content-Length", strconv.Itoa(len(bundle)-start))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(bundle[start:])
	})
	state, err := manager.Download(context.Background())
	if err != nil || state.Status != "downloaded" {
		t.Fatalf("download=%+v err=%v", state, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 2 || starts[0] != 0 || starts[1] <= 0 || starts[1] > len(bundle)/3 {
		t.Fatalf("request offsets %v, want a fresh request and one Range resume", starts)
	}
}

// A server that ignores Range sends the whole file again; the partial file is
// discarded instead of being appended to.
func TestDownloadRestartsWhenServerIgnoresRange(t *testing.T) {
	bundle := largeBundle(t, 128<<10)
	var requests atomic.Int32
	manager := downloadFixture(t, bundle, "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(bundle)))
		if requests.Add(1) == 1 {
			w.Write(bundle[:len(bundle)/2])
			w.(http.Flusher).Flush()
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		w.Write(bundle)
	})
	if state, err := manager.Download(context.Background()); err != nil || state.Status != "downloaded" {
		t.Fatalf("download=%+v err=%v", state, err)
	}
}

// A bundle whose bytes differ from the manifest is rejected and not retried.
func TestDownloadHashMismatchIsRejectedWithoutRetry(t *testing.T) {
	bundle := largeBundle(t, 64<<10)
	wrong := sha256.Sum256([]byte("another bundle"))
	var requests atomic.Int32
	manager := downloadFixture(t, bundle, hex.EncodeToString(wrong[:]), func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Write(bundle)
	})
	_, err := manager.Download(context.Background())
	if err == nil || Reason(err) != ReasonVerify {
		t.Fatalf("err=%v reason=%q, want a verification failure", err, Reason(err))
	}
	if requests.Load() != 1 {
		t.Fatalf("a hash mismatch was retried %d times", requests.Load())
	}
	if _, err := manager.loadReceipt(); err == nil {
		t.Fatal("a rejected bundle left a receipt")
	}
}

// Cancelling the request (the user closing the GUI) ends a slow download at
// once, without waiting for the stall timeout or retrying.
func TestDownloadCancellationStopsAtOnce(t *testing.T) {
	bundle := largeBundle(t, 256<<10)
	manager := downloadFixture(t, bundle, "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(bundle)))
		writeSlowly(w, r, bundle, 4<<10, 50*time.Millisecond)
	})
	manager.StallTimeout = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := manager.Download(ctx)
	if err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("err=%v after %s", err, time.Since(started))
	}
}

func TestContentRangeStart(t *testing.T) {
	for value, want := range map[string]int64{"bytes 100-199/200": 100, "bytes 0-9/10": 0} {
		if got, ok := contentRangeStart(value); !ok || got != want {
			t.Errorf("%q -> %d %v", value, got, ok)
		}
	}
	for _, value := range []string{"", "bytes */200", "items 1-2/3", "bytes -5-9/10"} {
		if _, ok := contentRangeStart(value); ok {
			t.Errorf("%q accepted", value)
		}
	}
}
