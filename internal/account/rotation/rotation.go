// Package rotation records which subscription accounts the user took out of
// the request rotation. Every signed-in account of a provider is used in
// turn (llm.RouterProvider); an account switched off here is skipped until
// it is switched on again. Shared by Claude and ChatGPT (Codex).
package rotation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Provider names used as keys.
const (
	Claude = "claude"
	Codex  = "codex"
)

const fileName = "account-rotation.json"

var mu sync.Mutex

type file map[string][]string // provider -> excluded labels

func read(dataDir string) file {
	out := file{}
	b, err := os.ReadFile(filepath.Join(dataDir, fileName))
	if err != nil {
		return out
	}
	_ = json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), &out)
	return out
}

// Excluded returns the labels of provider's accounts switched off from the
// rotation (an empty map when none or when dataDir is empty).
func Excluded(dataDir, provider string) map[string]bool {
	out := map[string]bool{}
	if dataDir == "" {
		return out
	}
	mu.Lock()
	defer mu.Unlock()
	for _, label := range read(dataDir)[provider] {
		out[label] = true
	}
	return out
}

// Filter keeps the labels that are in the rotation, in their order.
func Filter(dataDir, provider string, labels []string) []string {
	excluded := Excluded(dataDir, provider)
	out := make([]string, 0, len(labels))
	for _, label := range labels {
		if !excluded[label] {
			out = append(out, label)
		}
	}
	return out
}

// SetExcluded switches one account out of (true) or back into (false) the
// rotation.
func SetExcluded(dataDir, provider, label string, excluded bool) error {
	label = strings.TrimSpace(label)
	if dataDir == "" || label == "" {
		return os.ErrInvalid
	}
	mu.Lock()
	defer mu.Unlock()
	f := read(dataDir)
	set := map[string]bool{}
	for _, l := range f[provider] {
		set[l] = true
	}
	if excluded {
		set[label] = true
	} else {
		delete(set, label)
	}
	list := make([]string, 0, len(set))
	for l := range set {
		list = append(list, l)
	}
	sort.Strings(list)
	if len(list) == 0 {
		delete(f, provider)
	} else {
		f[provider] = list
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, ".account-rotation-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dataDir, fileName))
}
