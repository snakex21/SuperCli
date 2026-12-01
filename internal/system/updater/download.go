package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The bundle download has no total deadline: a 60 MB bundle on a slow link
// takes minutes, and that is fine while bytes keep arriving. It fails when
// nothing arrives for stallTimeout, and a broken transfer resumes with an
// HTTP Range request from the bytes already written.
const (
	defaultStallTimeout = 60 * time.Second
	// A run of failed attempts that each received nothing ends the download;
	// an attempt that made progress resets the run.
	maxIdleAttempts = 4
	// No download retries forever, even if every attempt moves a little.
	maxAttempts = 30
)

// Progress describes a running bundle download.
type Progress struct {
	Done           int64 `json:"done"`
	Total          int64 `json:"total"`
	BytesPerSecond int64 `json:"bytes_per_second"`
	// Retrying is set while a broken transfer waits to resume.
	Retrying bool `json:"retrying,omitempty"`
}

// ErrStalled reports a download that received no data for the stall timeout.
var ErrStalled = errors.New("download stalled: no data received")

var errBundleMismatch = errors.New("downloaded bundle size or SHA-256 mismatch")

// HTTPStatusError is a non-success answer from the release server.
type HTTPStatusError struct {
	What   string
	Status int
}

func (e *HTTPStatusError) Error() string { return fmt.Sprintf("%s: HTTP %d", e.What, e.Status) }

// Failure reasons for user-facing messages; see Reason.
const (
	ReasonSlow    = "slow"    // stalled, timed out or broken off mid-transfer
	ReasonOffline = "offline" // GitHub could not be reached at all
	ReasonVerify  = "verify"  // size or SHA-256 differs from the manifest
	ReasonHTTP    = "http"    // GitHub answered with an error status
)

// Reason classifies an updater error for a localized message, or "" when no
// specific reason applies (the raw error is shown as detail either way).
func Reason(err error) string {
	if err == nil {
		return ""
	}
	var status *HTTPStatusError
	var dnsErr *net.DNSError
	var opErr *net.OpError
	var netErr net.Error
	switch {
	case errors.Is(err, errBundleMismatch):
		return ReasonVerify
	case errors.As(err, &status):
		return ReasonHTTP
	case errors.Is(err, ErrStalled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNABORTED), errors.Is(err, syscall.EPIPE):
		return ReasonSlow
	case errors.As(err, &dnsErr):
		return ReasonOffline
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return ReasonOffline
	case errors.As(err, &netErr) && netErr.Timeout():
		return ReasonSlow
	case errors.As(err, &opErr):
		return ReasonSlow
	}
	return ""
}

// downloadClient has connection, TLS and response-header timeouts but no total
// one; the stall watchdog bounds the body. An injected test client is reused
// without its total timeout.
func (m *Manager) downloadClient() *http.Client {
	if m.Client != nil {
		client := *m.Client
		client.Timeout = 0
		return &client
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: transport, CheckRedirect: checkReleaseRedirect}
}

func (m *Manager) stallTimeout() time.Duration {
	if m.StallTimeout > 0 {
		return m.StallTimeout
	}
	return defaultStallTimeout
}

func (m *Manager) retryDelay(failures int) time.Duration {
	if m.RetryDelay != nil {
		return m.RetryDelay(failures)
	}
	delay := time.Second << (failures - 1)
	if delay > 15*time.Second {
		delay = 15 * time.Second
	}
	return delay
}

// progressMeter reports at most a few times a second, with a smoothed speed.
type progressMeter struct {
	report     func(Progress)
	total      int64
	lastAt     time.Time
	lastDone   int64
	speed      float64
	reportedAt time.Time
}

func (p *progressMeter) update(done int64, retrying, force bool) {
	if p.report == nil {
		return
	}
	now := time.Now()
	if elapsed := now.Sub(p.lastAt).Seconds(); elapsed >= 0.25 {
		sample := float64(done-p.lastDone) / elapsed
		if sample < 0 {
			sample = 0
		}
		if p.speed == 0 {
			p.speed = sample
		} else {
			p.speed = 0.7*p.speed + 0.3*sample
		}
		p.lastAt, p.lastDone = now, done
	}
	if !force && now.Sub(p.reportedAt) < 250*time.Millisecond {
		return
	}
	p.reportedAt = now
	p.report(Progress{Done: done, Total: p.total, BytesPerSecond: int64(p.speed), Retrying: retrying})
}

func (m *Manager) downloadArchive(ctx context.Context, raw, destination string, asset Asset) error {
	if m.LatestURL == LatestURL {
		if err := githubURL(raw); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	digest := sha256.New()
	meter := &progressMeter{report: m.Progress, total: asset.Size, lastAt: time.Now()}
	meter.update(0, false, true)
	var written int64
	idle := 0
	var lastErr error
	for attempt := 1; ; attempt++ {
		before := written
		lastErr = m.downloadAttempt(ctx, raw, file, digest, &written, asset, meter)
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil || !retryable(lastErr) || attempt >= maxAttempts {
			break
		}
		if written > before {
			idle = 0
		} else if idle++; idle >= maxIdleAttempts {
			break
		}
		meter.update(written, true, true)
		timer := time.NewTimer(m.retryDelay(idle + 1))
		select {
		case <-ctx.Done():
			timer.Stop()
			lastErr = ctx.Err()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = file.Sync()
	}
	closeErr := file.Close()
	if lastErr != nil {
		return lastErr
	}
	if closeErr != nil {
		return closeErr
	}
	meter.update(written, false, true)
	if written != asset.Size || !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), asset.SHA256) {
		return errBundleMismatch
	}
	return nil
}

// retryable is a transfer problem a later attempt may get past: a stall, a
// broken connection or a temporary server answer. A size/hash problem or a
// refused request is not.
func retryable(err error) bool {
	var status *HTTPStatusError
	if errors.As(err, &status) {
		return status.Status == http.StatusTooManyRequests || status.Status >= 500
	}
	switch Reason(err) {
	case ReasonSlow, ReasonOffline:
		return true
	}
	return false
}

// downloadAttempt fetches the rest of the bundle from *written on, resuming
// with a Range request. It writes to file and the running digest.
func (m *Manager) downloadAttempt(parent context.Context, raw string, file *os.File, digest hash.Hash, written *int64, asset Asset, meter *progressMeter) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	stall := m.stallTimeout()
	var mu sync.Mutex
	watchdog := time.AfterFunc(stall, func() { cancel(ErrStalled) })
	defer watchdog.Stop()
	alive := func() {
		mu.Lock()
		watchdog.Reset(stall)
		mu.Unlock()
	}
	stalled := func(err error) error {
		if cause := context.Cause(ctx); errors.Is(cause, ErrStalled) && parent.Err() == nil {
			return fmt.Errorf("%w after %d of %d bytes (%v)", ErrStalled, *written, asset.Size, err)
		}
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "SuperCli/"+m.CurrentVersion)
	if *written > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(*written, 10)+"-")
	}
	resp, err := m.downloadClient().Do(req)
	if err != nil {
		return stalled(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent && *written > 0:
		start, ok := contentRangeStart(resp.Header.Get("Content-Range"))
		if !ok || start != *written {
			return fmt.Errorf("bundle download: unexpected Content-Range %q", resp.Header.Get("Content-Range"))
		}
	case resp.StatusCode == http.StatusOK:
		// A server that ignores Range sends the whole file again.
		if *written > 0 {
			if _, err = file.Seek(0, io.SeekStart); err != nil {
				return err
			}
			if err = file.Truncate(0); err != nil {
				return err
			}
			digest.Reset()
			*written = 0
		}
	default:
		return &HTTPStatusError{What: "bundle download", Status: resp.StatusCode}
	}
	alive()
	buffer := make([]byte, 64*1024)
	body := io.LimitReader(resp.Body, asset.Size-*written+1)
	for {
		n, readErr := body.Read(buffer)
		if n > 0 {
			alive()
			if *written+int64(n) > asset.Size {
				return errBundleMismatch
			}
			if _, err := file.Write(buffer[:n]); err != nil {
				return err
			}
			digest.Write(buffer[:n])
			*written += int64(n)
			meter.update(*written, false, false)
		}
		if readErr == io.EOF {
			if *written < asset.Size {
				return io.ErrUnexpectedEOF
			}
			return nil
		}
		if readErr != nil {
			return stalled(readErr)
		}
	}
}

// contentRangeStart parses "bytes START-END/TOTAL".
func contentRangeStart(value string) (int64, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(value), "bytes ")
	if !ok {
		return 0, false
	}
	first, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	start, err := strconv.ParseInt(first, 10, 64)
	return start, err == nil && start >= 0
}
