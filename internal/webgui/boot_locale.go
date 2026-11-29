package webgui

import (
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"supercli/internal/system/uilang"
)

// First paint in the user's language. The page used to start with the
// English text of index.html and switch ~130 ms later, after the selected
// catalog was fetched. Now the server picks the language (the saved
// ui.lang, else the browser's Accept-Language, as the app does), writes the
// static text of index.html in it, sets <html lang>, and inlines that
// catalog so the app's t() has it from its first line: no extra round trip,
// no English frame. Static text comes from the same data-i18n attributes the
// app uses (data-i18n-boot / data-run-key name the few texts the app sets
// itself, without a data-i18n that would overwrite live values).

var (
	bootLocaleMu    sync.Mutex
	bootLocaleCache = map[string]map[string]string{}
	bootLocaleRaw   = map[string][]byte{}
)

// bootCatalog returns the parsed and raw embedded catalog for a language.
func bootCatalog(code string) (map[string]string, []byte) {
	bootLocaleMu.Lock()
	defer bootLocaleMu.Unlock()
	if m, ok := bootLocaleCache[code]; ok {
		return m, bootLocaleRaw[code]
	}
	raw, err := assetsFS.ReadFile("assets/locales/" + code + ".json")
	m := map[string]string{}
	if err != nil || json.Unmarshal(raw, &m) != nil {
		m, raw = nil, nil
	}
	bootLocaleCache[code], bootLocaleRaw[code] = m, raw
	return m, raw
}

// bootLanguage resolves the UI language like the app: the saved setting,
// else the first supported browser language, else English.
func bootLanguage(r *http.Request, settings map[string]any) string {
	if saved, _ := settings["ui.lang"].(string); saved != "" {
		if code := uilang.Normalize(saved); code != "" {
			return code
		}
	}
	for _, part := range strings.Split(r.Header.Get("Accept-Language"), ",") {
		tag := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if code := uilang.Normalize(tag); code != "" {
			return code
		}
	}
	return uilang.English
}

var (
	bootTagRe  = regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9-]*)((?:\s+[a-zA-Z_:][-a-zA-Z0-9_:.]*(?:\s*=\s*"[^"]*")?)*)\s*(/?)>`)
	bootAttrRe = regexp.MustCompile(`([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:\s*=\s*"([^"]*)")?`)
)

// bootFacts are values the app fills from /api/health on start; writing
// them into the page keeps the first frame free of placeholders.
type bootFacts struct {
	home  string
	model string
}

// localizeIndex writes the static text of index.html in lang and inlines
// its catalog for the app.
func localizeIndex(page, lang string, facts bootFacts) string {
	en, _ := bootCatalog(uilang.English)
	cat, raw := bootCatalog(lang)
	if cat == nil {
		lang, cat = uilang.English, en
	}
	t := func(key string) (string, bool) {
		if v, ok := cat[key]; ok && v != "" {
			return v, true
		}
		v, ok := en[key]
		return v, ok && v != ""
	}
	page = strings.Replace(page, `<html lang="en"`, `<html lang="`+lang+`"`, 1)
	body := strings.Index(page, "<body")
	scripts := strings.Index(page, "<script")
	if body < 0 || scripts < body {
		return page
	}
	var b strings.Builder
	b.Grow(len(page) + len(raw) + 256)
	b.WriteString(page[:body])
	seg := page[body:scripts]
	last := 0
	for _, m := range bootTagRe.FindAllStringSubmatchIndex(seg, -1) {
		if m[0] < last {
			continue
		}
		b.WriteString(seg[last:m[0]])
		tag := seg[m[0]:m[1]]
		attrs := map[string]string{}
		for _, a := range bootAttrRe.FindAllStringSubmatch(seg[m[4]:m[5]], -1) {
			attrs[a[1]] = html.UnescapeString(a[2])
		}
		set := func(name, value string) {
			re := regexp.MustCompile(`(\s` + regexp.QuoteMeta(name) + `\s*=\s*")[^"]*(")`)
			esc := html.EscapeString(value)
			if re.MatchString(tag) {
				tag = re.ReplaceAllLiteralString(tag, " "+name+`="`+esc+`"`)
				return
			}
			end := len(tag) - 1
			if strings.HasSuffix(tag, "/>") {
				end--
			}
			tag = tag[:end] + " " + name + `="` + esc + `"` + tag[end:]
		}
		for src, dst := range map[string]string{"data-i18n-ph": "placeholder", "data-i18n-title": "title", "data-i18n-boot-title": "title", "data-i18n-aria": "aria-label"} {
			if key := attrs[src]; key != "" {
				if v, ok := t(key); ok {
					set(dst, v)
				}
			}
		}
		text, hasText := "", false
		for _, src := range []string{"data-i18n", "data-i18n-boot", "data-run-key"} {
			if key := attrs[src]; key != "" {
				text, hasText = t(key)
				break
			}
		}
		switch attrs["id"] {
		case "workspace":
			if facts.home != "" {
				text, hasText = workspaceBase(facts.home), true
				set("title", facts.home)
			}
		case "model-name":
			if facts.model != "" {
				text, hasText = facts.model, true
			}
		case "open-project-folder":
			if facts.home != "" {
				tag = regexp.MustCompile(`\sdisabled(\s|>)`).ReplaceAllString(tag, "$1")
			}
		}
		b.WriteString(tag)
		last = m[1]
		if hasText && seg[m[6]:m[7]] == "" {
			end := strings.IndexByte(seg[last:], '<')
			if end >= 0 {
				b.WriteString(html.EscapeString(text))
				last += end
			}
		}
	}
	b.WriteString(seg[last:])
	rest := page[scripts:]
	if lang != uilang.English && raw != nil {
		safe := strings.ReplaceAll(string(raw), "</", `<\/`)
		b.WriteString(`<script type="application/json" id="boot-locale" data-lang="` + lang + `">` + safe + "</script>\n  ")
	}
	b.WriteString(rest)
	return b.String()
}

func workspaceBase(path string) string {
	clean := strings.TrimRight(path, `\/`)
	if i := strings.LastIndexAny(clean, `\/`); i >= 0 && i < len(clean)-1 {
		return clean[i+1:]
	}
	return clean
}
