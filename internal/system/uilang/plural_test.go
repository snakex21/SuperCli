package uilang

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPluralPolishAndEnglish(t *testing.T) {
	for _, tc := range []struct {
		lang string
		n    int
		want string
	}{
		{"en", 1, "done · 1 line"}, {"en", 4, "done · 4 lines"},
		{"pl", 1, "gotowe · 1 wiersz"}, {"pl", 2, "gotowe · 2 wiersze"}, {"pl", 4, "gotowe · 4 wiersze"},
		{"pl", 5, "gotowe · 5 wierszy"}, {"pl", 12, "gotowe · 12 wierszy"}, {"pl", 22, "gotowe · 22 wiersze"},
	} {
		if got := Plural(tc.lang, "tui.view_markers.doneLines", tc.n); got != tc.want {
			t.Errorf("%s %d: %q want %q", tc.lang, tc.n, got, tc.want)
		}
	}
}

func TestPluralCategories(t *testing.T) {
	for _, tc := range []struct {
		lang string
		n    int
		want string
	}{
		{"ru", 21, "one"}, {"ru", 11, "many"}, {"uk", 3, "few"}, {"cs", 3, "few"}, {"cs", 5, "other"},
		{"sl", 102, "two"}, {"lt", 12, "other"}, {"lt", 22, "few"}, {"lv", 10, "zero"}, {"lv", 21, "one"},
		{"ro", 0, "few"}, {"ro", 20, "other"}, {"fr", 0, "one"}, {"hr", 25, "other"}, {"de", 0, "other"},
	} {
		if got := PluralCategory(tc.lang, tc.n); got != tc.want {
			t.Errorf("%s %d: %s want %s", tc.lang, tc.n, got, tc.want)
		}
	}
}

// Every plural message must define each category its language can produce,
// so no locale silently falls back to a wrong form.
func TestPluralMessagesCoverLanguageCategories(t *testing.T) {
	for _, language := range Languages() {
		data, err := catalogFiles.ReadFile("catalogs/" + language.Code + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var catalog map[string]string
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatal(err)
		}
		forms := map[string]bool{}
		for _, m := range pluralForm.FindAllStringSubmatch(catalog["tui.view_markers.doneLines"], -1) {
			forms[m[1]] = true
		}
		for n := 0; n < 120; n++ {
			if category := PluralCategory(language.Code, n); !forms[category] {
				t.Errorf("%s: no %q form (n=%d)", language.Code, category, n)
				break
			}
		}
	}
}

func TestPluralFFormatsRemainingVerbs(t *testing.T) {
	for _, tc := range []struct {
		lang string
		n    int
		want string
	}{
		{"en", 1, "exported 1 message to a.md"}, {"en", 3, "exported 3 messages to a.md"},
		{"pl", 1, "wyeksportowano 1 wiadomość do a.md"}, {"pl", 3, "wyeksportowano 3 wiadomości do a.md"},
		{"pl", 5, "wyeksportowano 5 wiadomości do a.md"},
	} {
		if got := PluralF(tc.lang, "tui.slash.797e916342", tc.n, "a.md"); got != tc.want {
			t.Errorf("%s %d: %q want %q", tc.lang, tc.n, got, tc.want)
		}
	}
	// The count can sit after other values; they keep their order.
	if got := PluralF("en", "tui.view_markers.ce537ec691", 1, 0); got != "· goal · 0/1 task" {
		t.Errorf("goal: %q", got)
	}
	if got := PluralF("ru", "app.resume.loaded", 21, "abc"); !strings.Contains(got, "abc") || !strings.Contains(got, "21") || strings.Contains(got, "%!") {
		t.Errorf("ru resume: %q", got)
	}
}

// Every plural message formats cleanly in every language for the counts a
// user sees: no leftover "#", no printf error from a mistranslated form.
func TestPluralMessagesFormatInEveryLanguage(t *testing.T) {
	english := defaultCatalogStore.catalog(English)
	for _, language := range Languages() {
		for key, source := range english {
			if !pluralForm.MatchString(source) {
				continue
			}
			verbs := formatPlaceholders.FindAllString(pluralForm.FindStringSubmatch(source)[2], -1)
			args := make([]any, 0, len(verbs))
			for _, verb := range verbs {
				switch verb[len(verb)-1] {
				case 'd':
					args = append(args, 7)
				case 'f':
					args = append(args, 7.0)
				case '%':
				default:
					args = append(args, "x")
				}
			}
			for n := 0; n < 120; n++ {
				got := PluralF(language.Code, key, n, args...)
				if strings.Contains(got, "%!") || strings.Contains(got, "#") || strings.ContainsAny(got, "{}") {
					t.Errorf("%s %s n=%d: %q", language.Code, key, n, got)
					break
				}
			}
		}
	}
}
