package uilang

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// requiredPluralCategories lists the CLDR integer categories a plural catalog
// value must carry for language: the forms PluralCategory selects for some
// non-negative integer.
func requiredPluralCategories(language string) []string {
	seen := map[string]bool{}
	for n := 0; n <= 1000; n++ {
		seen[PluralCategory(language, n)] = true
	}
	categories := make([]string, 0, len(seen))
	for category := range seen {
		categories = append(categories, category)
	}
	sort.Strings(categories)
	return categories
}

func loadCatalogFile(t *testing.T, code string) map[string]string {
	t.Helper()
	data, err := catalogFiles.ReadFile("catalogs/" + code + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	return catalog
}

// A plural message must cover every integer form of its language, or a count
// such as "5 plików" silently falls back to the "other" form (or English).
func TestCatalogPluralFormsCoverLanguageCategories(t *testing.T) {
	english := loadCatalogFile(t, English)
	for _, language := range Languages() {
		t.Run(language.Code, func(t *testing.T) {
			catalog := loadCatalogFile(t, language.Code)
			need := requiredPluralCategories(language.Code)
			for key, source := range english {
				if !pluralForm.MatchString(source) {
					continue
				}
				value := catalog[key]
				forms := map[string]string{}
				for _, m := range pluralForm.FindAllStringSubmatch(value, -1) {
					forms[m[1]] = m[2]
				}
				for _, category := range need {
					form, ok := forms[category]
					if !ok {
						t.Errorf("%s: missing plural form %q in %q", key, category, value)
						continue
					}
					if strings.Contains(source, "#") && !strings.Contains(form, "#") {
						t.Errorf("%s: plural form %q lacks the # number: %q", key, category, form)
					}
				}
			}
		})
	}
}

// The code concatenates many fragments ("model ", ": ", " today"); a
// translation that drops or adds the edge space glues or splits words.
func TestCatalogKeepsEdgeWhitespace(t *testing.T) {
	english := loadCatalogFile(t, English)
	for _, language := range Languages() {
		if language.Code == English {
			continue
		}
		t.Run(language.Code, func(t *testing.T) {
			catalog := loadCatalogFile(t, language.Code)
			for key, source := range english {
				value := catalog[key]
				if value == "" {
					continue // reported by the completeness test
				}
				if strings.HasPrefix(source, " ") != strings.HasPrefix(value, " ") ||
					strings.HasSuffix(source, " ") != strings.HasSuffix(value, " ") ||
					strings.HasSuffix(source, "\n") != strings.HasSuffix(value, "\n") {
					t.Errorf("%s: edge whitespace differs: %q / %q", key, source, value)
				}
			}
		})
	}
}
