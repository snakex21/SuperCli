# UI translations

SuperCli ships 27 UI languages. There are two catalogs per language:

| Catalog | Path | Used by | Placeholders |
|---|---|---|---|
| GUI | `internal/webgui/assets/locales/<code>.json` | web/desktop GUI (`t()`, `tn()` in `assets/js/01-i18n.js`) | `{name}` |
| TUI/Go | `internal/system/uilang/catalogs/<code>.json` | terminal UI and Go-built messages (`uilang.Text/Format/Plural`) | Go printf (`%s`, `%d`, `%[1]s`...) |

English (`en.json`) is the source. Some keys exist in both catalogs (for
example `acct.usage.*`, `approval.*`); keep both values identical.

## Rules

- Every key in `en.json` must exist, non-empty, in every locale (tests:
  `TestCatalogCompletenessAndPlaceholderParity`,
  `TestEmbeddedGUICatalogsMatchLanguagesAndPlaceholders`,
  `TestCatalogPluralForms*`).
- Keep placeholders identical: same `{name}` set in the GUI, same printf verbs
  in the same order in Go catalogs. Keep leading/trailing spaces, `\n`, `·`,
  `→`, `:` as in English: the code concatenates these strings.
- Do not translate product, provider and model names (SuperCli, Claude,
  ChatGPT, Codex, OpenAI, MCP, Darwin, Thunderbird...), slash commands
  (`/model`), flags (`--update`), paths, `snake_case` identifiers, `<args>`.
- Plurals use one key with CLDR forms: `one {# file} few {# files} many {#
  files} other {# files}` (`#` is the number). Include every integer form of
  the language (pl/ru/uk: one, few, many; cs/sk/hr/sr-Latn/lt/ro: one, few,
  other; sl: one, two, few, other; lv: zero, one, other; others: one,
  other). `task.sum.*` uses the older `one|few|many|other` pipe list.
- Translate by meaning in context, never word by word: read the key name and
  where the code uses it. A switch state "on/off" is "włączone/wyłączone",
  not "na/z"; "Free" (price) is not "release"; "tok" (tokens) is not a
  sentence.
- Button labels and status words must stay short; the GUI has fixed-width
  chips and the TUI status bar is one line.
- Each language has a glossary in `glossary/<code>.md`. Use its terms for
  new strings; change a term everywhere at once, not in one string.
