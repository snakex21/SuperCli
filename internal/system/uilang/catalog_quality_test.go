package uilang

import (
	"encoding/json"
	"regexp"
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
				// Each plural form is a whole fragment of its own.
				reference, forms := source, []string{value}
				if pluralForm.MatchString(source) {
					reference, forms = pluralFormsOf(source)["other"], pluralFormList(value)
				}
				for _, form := range forms {
					if strings.HasPrefix(reference, " ") != strings.HasPrefix(form, " ") ||
						strings.HasSuffix(reference, " ") != strings.HasSuffix(form, " ") ||
						strings.HasPrefix(reference, "\n") != strings.HasPrefix(form, "\n") ||
						strings.HasSuffix(reference, "\n") != strings.HasSuffix(form, "\n") {
						t.Errorf("%s: edge whitespace differs: %q / %q", key, reference, form)
					}
				}
			}
		})
	}
}

func pluralFormsOf(value string) map[string]string {
	forms := map[string]string{}
	for _, m := range pluralForm.FindAllStringSubmatch(value, -1) {
		forms[m[1]] = m[2]
	}
	return forms
}

func pluralFormList(value string) []string {
	var forms []string
	for _, m := range pluralForm.FindAllStringSubmatch(value, -1) {
		forms = append(forms, m[2])
	}
	return forms
}

// A count put into a sentence with a noun needs CLDR plural forms
// ("one {# file} few {# files} …") so every language can inflect the noun:
// "%d files" or "file(s)" reads "1 files" in English and is wrong for most
// numbers in Polish, Russian, Czech… Label-style values ("errors: %d") are
// fine. This allowlist names the few deliberate non-count cases.
var countWithoutPluralAllowed = map[string]string{
	"tui.menu_usage.f176686d37":            "\"%d in · %d out\": token directions, not counted nouns",
	"tui.view_markers.cdf5f7c52a":          "\"%d in / %d out\": token directions, not counted nouns",
	"tui.view_markers.d61310b78b":          "\"%d in / %d out\": token directions, not counted nouns",
	"tui.model_events.5a658d3ae8":          "\"%d in / %d out\": token directions, not counted nouns",
	"tui.doctor.67af8e319f":                "\"%d ok · %d warn …\": status-label counters",
	"tui.status.background":                "\"%d in background\": no counted noun after the number",
	"app.resume.row":                       "\"%3d msg\": fixed-width table column with a unit abbreviation",
	"tui.slash.import_too_large":           "\"limit: %d MiB\": unit symbol, not an inflected noun",
	"tui.menu_providers_render.ac6d2a2615": "\"models %d/%d on\": label before a fraction",
	"tui.approval.details":                 "\"Details %d–%d of %d\": a range, no counted noun",
	"tui.worker.bg_usual":                  "\"usual ~%d min\": unit symbol (minutes), not an inflected noun",
}

var countedNoun = regexp.MustCompile(`%[-+ 0-9]*d [A-Za-z]|[A-Za-z]\((?:s|es)\)`)

func TestEnglishCountsUsePluralForms(t *testing.T) {
	english := loadCatalogFile(t, English)
	for key, source := range english {
		if pluralForm.MatchString(source) {
			if strings.Contains(source, "(s)") {
				t.Errorf("%s: plural message still uses a (s) hack: %q", key, source)
			}
			continue
		}
		if !countedNoun.MatchString(source) {
			continue
		}
		if _, ok := countWithoutPluralAllowed[key]; ok {
			continue
		}
		t.Errorf("%s: count with a noun needs plural forms (uilang.Plural/PluralF): %q", key, source)
	}
	for key := range countWithoutPluralAllowed {
		if source, ok := english[key]; !ok || !countedNoun.MatchString(source) {
			t.Errorf("stale allowlist entry %s", key)
		}
	}
}
