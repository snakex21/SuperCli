package atomicfile

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// Readers - with all share modes, and also plain os.ReadFile, which on
// Windows blocks a replace while it reads - never see the file missing,
// empty or half-written while it is replaced hundreds of times; no
// temporary files are left behind.
func TestWriteFileNeverExposesAPartialFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	content := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("v%04d;", i)), 4096) }
	if err := WriteFile(path, content(0), 0o600); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var bad atomic.Int32
	var mu sync.Mutex
	var firstBad string
	check := func(data []byte, err error) {
		if err == nil && len(data) == len(content(0)) && bytes.Equal(data, bytes.Repeat(data[:6], len(data)/6)) {
			return
		}
		bad.Add(1)
		mu.Lock()
		if firstBad == "" {
			firstBad = fmt.Sprintf("len=%d err=%v", len(data), err)
		}
		mu.Unlock()
	}
	var wg sync.WaitGroup
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			for !stop.Load() {
				if r == 0 {
					// A reader that does not share delete access: the
					// writer must wait for it, not fail or write in place.
					data, err := os.ReadFile(path)
					if err != nil && !os.IsNotExist(err) {
						continue // this reader itself may be refused during a replace (sharing)
					}
					check(data, err)
					continue
				}
				check(ReadFile(path))
			}
		}(r)
	}
	for i := 1; i <= 300; i++ {
		if err := WriteFile(path, content(i), 0o600); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("write %d: %v", i, err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if n := bad.Load(); n > 0 {
		t.Fatalf("readers saw a missing, empty or partial file %d time(s), first: %s", n, firstBad)
	}
	if data, err := ReadFile(path); err != nil || !bytes.Equal(data, content(300)) {
		t.Fatalf("final content: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

func TestReadFileMissing(t *testing.T) {
	if _, err := ReadFile(filepath.Join(t.TempDir(), "none")); !os.IsNotExist(err) {
		t.Fatalf("missing file: %v", err)
	}
}
