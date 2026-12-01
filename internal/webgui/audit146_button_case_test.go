package webgui

import (
	"encoding/json"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// audit-146 D1: one row of buttons read "disable · scan · Rename · edit ·
// remove" (en) or "wyłącz · Skanuj · Zmień nazwę" (pl): the catalogs mixed
// lower- and upper-case action labels. Every catalog value the GUI puts on a
// button starts with a capital letter in every language that has letter case.
// The keys are read from the scripts, so a new button is checked too.
var (
	buttonKeyDirect  = regexp.MustCompile(`i18nEl\(\s*"button"\s*,\s*"[^"]*"\s*,\s*"([a-zA-Z0-9_.]+)"`)
	buttonKeyText    = regexp.MustCompile(`el\(\s*"button"\s*,\s*"[^"]*"\s*,\s*([^;\n]*?)\)\s*[;,]`)
	buttonKeyCatalog = regexp.MustCompile(`\bt\(\s*"([a-zA-Z0-9_.]+)"\s*\)`)
)

func guiButtonKeys(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	err := fs.WalkDir(assetsFS, "assets/js", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".js") {
			return err
		}
		b, err := assetsFS.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		for _, m := range buttonKeyDirect.FindAllStringSubmatch(src, -1) {
			seen[m[1]] = true
		}
		for _, m := range buttonKeyText.FindAllStringSubmatch(src, -1) {
			// Only a label that is a catalog value as a whole (or one of a
			// ternary's two values), not a composed "＋ " + t(...) string.
			expr := strings.TrimSpace(m[1])
			if strings.Contains(expr, "+") {
				continue
			}
			for _, k := range buttonKeyCatalog.FindAllStringSubmatch(expr, -1) {
				seen[k[1]] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestAudit146ButtonLabelsStartWithCapital(t *testing.T) {
	keys := guiButtonKeys(t)
	if len(keys) < 50 {
		t.Fatalf("found only %d button label keys; the scan of the scripts is broken", len(keys))
	}
	entries, err := fs.ReadDir(assetsFS, "assets/locales")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := assetsFS.ReadFile("assets/locales/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		var catalog map[string]string
		if err := json.Unmarshal(raw, &catalog); err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			value := catalog[key]
			r, _ := utf8.DecodeRuneInString(value)
			if unicode.IsLower(r) {
				t.Errorf("%s %s: button label starts lower-case: %q", e.Name(), key, value)
			}
		}
	}
}
