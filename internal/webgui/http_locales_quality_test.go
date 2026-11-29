package webgui

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"testing"

	"supercli/internal/system/uilang"
)

var guiPluralForm = regexp.MustCompile(`(zero|one|two|few|many|other)\s*\{([^{}]*)\}`)

func readGUICatalog(t *testing.T, code string) map[string]string {
	t.Helper()
	data, err := assetsFS.ReadFile("assets/locales/" + code + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	return catalog
}

// guiPluralCategories is every integer category the language uses; tn() picks
// one with Intl.PluralRules, which agrees with uilang.PluralCategory on integers.
func guiPluralCategories(language string) []string {
	seen := map[string]bool{}
	for n := 0; n <= 1000; n++ {
		seen[uilang.PluralCategory(language, n)] = true
	}
	out := make([]string, 0, len(seen))
	for category := range seen {
		out = append(out, category)
	}
	sort.Strings(out)
	return out
}

// Missing keys, empty values and placeholder drift are covered by
// TestEmbeddedGUICatalogsMatchLanguagesAndPlaceholders; this adds the checks
// that catch half-finished or machine-pasted catalogs.
func TestEmbeddedGUICatalogsQuality(t *testing.T) {
	english := readGUICatalog(t, "en")
	for _, language := range uilang.Languages() {
		if language.Code == "en" {
			continue
		}
		t.Run(language.Code, func(t *testing.T) {
			catalog := readGUICatalog(t, language.Code)
			need := guiPluralCategories(language.Code)
			same := 0
			for key, source := range english {
				value := catalog[key]
				if value == "" {
					continue // reported by the completeness test
				}
				if value == source {
					same++
				}
				if strings.HasPrefix(source, " ") != strings.HasPrefix(value, " ") ||
					strings.HasSuffix(source, " ") != strings.HasSuffix(value, " ") {
					t.Errorf("%s: edge whitespace differs: %q / %q", key, source, value)
				}
				if guiPluralForm.MatchString(source) {
					forms := map[string]string{}
					for _, m := range guiPluralForm.FindAllStringSubmatch(value, -1) {
						forms[m[1]] = m[2]
					}
					for _, category := range need {
						form, ok := forms[category]
						if !ok {
							t.Errorf("%s: missing plural form %q in %q", key, category, value)
						} else if strings.Contains(source, "#") && !strings.Contains(form, "#") {
							t.Errorf("%s: plural form %q lacks the # number", key, category)
						}
					}
				}
				// task.sum.* pipe lists: "one|few|many|other", no empty form.
				if strings.HasPrefix(key, "task.sum.") {
					for _, form := range strings.Split(value, "|") {
						if strings.TrimSpace(form) == "" {
							t.Errorf("%s: empty plural form in %q", key, value)
						}
					}
				}
			}
			// Names, units and codes may stay as in English; a pasted English
			// block may not.
			if limit := len(english) / 20; same > limit {
				t.Errorf("%d of %d values are identical to English (limit %d)", same, len(english), limit)
			}
		})
	}
}
