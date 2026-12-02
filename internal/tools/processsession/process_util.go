// Package processsession provides bounded, workspace-scoped long-running
// command sessions. It complements ctx_execute: short commands remain cheaper
// there, while servers, watchers and interactive programs can be started once
// and awaited on completion or inspected without restarting them.
package processsession

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

func terminalSize(columns, rows int) (int, int) {
	if columns < 20 || columns > 500 {
		columns = 100
	}
	if rows < 5 || rows > 200 {
		rows = 30
	}
	return columns, rows
}

// stripTerminalControl keeps terminal UX bytes out of the model context. It
// removes CSI/OSC escape sequences and normalizes carriage returns while
// preserving ordinary UTF-8 output.
func stripTerminalControl(src []byte) []byte {
	out := make([]byte, 0, len(src))
	for i := 0; i < len(src); {
		switch src[i] {
		case '\r':
			if i+1 < len(src) && src[i+1] == '\n' {
				i++
			}
			out = append(out, '\n')
			i++
		case 0x1b:
			i++
			if i >= len(src) {
				continue
			}
			switch src[i] {
			case '[':
				i++
				for i < len(src) {
					b := src[i]
					i++
					if b >= 0x40 && b <= 0x7e {
						break
					}
				}
			case ']':
				i++
				for i < len(src) {
					if src[i] == 0x07 {
						i++
						break
					}
					if src[i] == 0x1b && i+1 < len(src) && src[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				i++
			}
		default:
			out = append(out, src[i])
			i++
		}
	}
	return out
}

func validatedEnv(values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	for i, value := range values {
		key, _, ok := strings.Cut(value, "=")
		if !ok || strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\x00\r\n") || strings.ContainsAny(value, "\x00\r\n") {
			return nil, fmt.Errorf("process_session: env[%d] must be KEY=VALUE", i)
		}
		out = append(out, value)
	}
	return out, nil
}

// streamBuffer retains the newest max bytes without reallocating or moving the
// entire retained tail for every chunk of a noisy long-running command. Storage
// grows lazily, so quiet sessions do not pay for an empty 64 KiB buffer.
//
// With a spill path, nothing is lost: the first write that would drop bytes
// from memory creates the log file with everything retained so far, and every
// later write is appended to it. Quiet sessions never touch the disk.
type streamBuffer struct {
	mu      sync.Mutex
	max     int
	base    int64
	data    []byte
	head    int
	changed chan struct{}

	spillPath string   // "" = no spill
	spill     *os.File // open once spilling started
	spillErr  error    // the log is incomplete after this error
}

func newStreamBuffer(max int) *streamBuffer {
	if max < 0 {
		max = 0
	}
	return &streamBuffer{max: max}
}

// newSpillBuffer is newStreamBuffer whose full log goes to path once the
// memory window overflows.
func newSpillBuffer(max int, path string) *streamBuffer {
	b := newStreamBuffer(max)
	b.spillPath = path
	return b
}

// spillLocked keeps the full log on disk: it starts the file with the bytes
// still in memory (all of them: nothing was dropped yet) before the first
// drop, then appends p.
func (b *streamBuffer) spillLocked(p []byte, overflow bool) {
	if b.spillPath == "" || b.spillErr != nil {
		return
	}
	if b.spill == nil {
		if !overflow {
			return
		}
		if err := os.MkdirAll(filepath.Dir(b.spillPath), 0o755); err != nil {
			b.spillErr = err
			return
		}
		f, err := os.OpenFile(b.spillPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			b.spillErr = err
			return
		}
		b.spill = f
		if len(b.data) > 0 {
			storage := b.data[:cap(b.data)]
			if _, err := f.Write(storage[b.head:min(len(storage), b.head+len(b.data))]); err != nil {
				b.spillErr = err
				return
			}
			if wrapped := b.head + len(b.data) - len(storage); wrapped > 0 {
				if _, err := f.Write(storage[:wrapped]); err != nil {
					b.spillErr = err
					return
				}
			}
		}
	}
	if _, err := b.spill.Write(p); err != nil {
		b.spillErr = err
	}
}

// spilled reports whether output left the memory window and the full log is
// on disk (path, total bytes, whether it is complete).
func (b *streamBuffer) spilled() (path string, total int64, complete bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.spill == nil {
		return "", 0, false
	}
	return b.spillPath, b.base + int64(len(b.data)), b.spillErr == nil
}

// fullLog reads up to max bytes of the full log from its start (the tail is
// cut when the log is larger; omitted says how much).
func (b *streamBuffer) fullLog(max int64) (data []byte, omitted int64, err error) {
	path, total, _ := b.spilled()
	if path == "" {
		out, _, _ := b.readFrom(0, b.max)
		return out, 0, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	data, err = io.ReadAll(io.LimitReader(f, max))
	if total > int64(len(data)) {
		omitted = total - int64(len(data))
	}
	return data, omitted, err
}

// closeSpill closes and removes the log file.
func (b *streamBuffer) closeSpill() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.spill != nil {
		_ = b.spill.Close()
		b.spill = nil
	}
	if b.spillPath != "" {
		_ = os.Remove(b.spillPath)
		b.spillErr = os.ErrClosed
	}
}

func (b *streamBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
	if b.max == 0 {
		b.base += int64(n)
		return n, nil
	}
	b.spillLocked(p, len(b.data)+n > b.max)
	if n >= b.max {
		// Do not briefly retain an arbitrarily large incoming write before
		// trimming it. Only its bounded tail can survive.
		b.grow(b.max)
		b.base += int64(len(b.data)) + int64(n) - int64(b.max)
		b.data = b.data[:b.max]
		copy(b.data, p[n-b.max:])
		b.head = 0
		return n, nil
	}
	retained := len(b.data)
	if drop := retained + n - b.max; drop > 0 {
		b.head = (b.head + drop) % cap(b.data)
		b.base += int64(drop)
		retained -= drop
		b.data = b.data[:retained]
	}
	b.grow(retained + n)
	storage := b.data[:cap(b.data)]
	tail := (b.head + retained) % len(storage)
	copied := copy(storage[tail:], p)
	copy(storage, p[copied:])
	b.data = b.data[:retained+n]
	return n, nil
}

// Observe atomically takes a retained-log view and subscribes to the next
// write. It never consumes the model's output cursor and cannot miss a write
// between checking for readiness and blocking on its notification.
func (b *streamBuffer) observe() ([]byte, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	out := make([]byte, len(b.data))
	if len(out) > 0 {
		storage := b.data[:cap(b.data)]
		copied := copy(out, storage[b.head:])
		copy(out[copied:], storage)
	}
	return out, b.changed
}

// grow preserves chronological order when a small buffer needs more space.
// Once the cap is reached, writes reuse the same allocation indefinitely.
func (b *streamBuffer) grow(needed int) {
	if needed <= cap(b.data) {
		return
	}
	capacity := cap(b.data) * 2
	if capacity < needed {
		capacity = needed
	}
	if capacity > b.max {
		capacity = b.max
	}
	data := make([]byte, len(b.data), capacity)
	if len(b.data) > 0 {
		storage := b.data[:cap(b.data)]
		copied := copy(data, storage[b.head:])
		copy(data[copied:], storage)
	}
	b.data = data
	b.head = 0
}

func (b *streamBuffer) readFrom(cursor int64, max int) ([]byte, int64, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	omitted := int64(0)
	if cursor < b.base {
		omitted = b.base - cursor
		cursor = b.base
	}
	end := b.base + int64(len(b.data))
	if cursor > end {
		cursor = end
	}
	start := int(cursor - b.base)
	count := len(b.data) - start
	if max < 0 {
		max = 0
	}
	if count > max {
		count = max
	}
	if count == 0 {
		return nil, cursor, omitted
	}
	// The caller owns its snapshot: later writes cannot alter returned bytes.
	out := make([]byte, count)
	storage := b.data[:cap(b.data)]
	start = (b.head + start) % len(storage)
	copied := copy(out, storage[start:])
	copy(out[copied:], storage)
	return out, cursor + int64(count), omitted
}

func (b *streamBuffer) readTextFrom(cursor int64, max int) ([]byte, int64, int64) {
	out, next, omitted := b.readFrom(cursor, max)
	// The capture is UTF-8 before retention. A ring overflow may cut its first
	// rune; a poll-sized view must leave the last incomplete rune for next time.
	leading := 0
	for leading < len(out) && !utf8.RuneStart(out[leading]) {
		leading++
	}
	end := len(out)
	for i := end - 1; i >= leading && i >= end-utf8.UTFMax; i-- {
		if utf8.RuneStart(out[i]) {
			if !utf8.FullRune(out[i:]) {
				end = i
			}
			break
		}
	}
	return out[leading:end], next - int64(len(out)-end), omitted + int64(leading)
}
