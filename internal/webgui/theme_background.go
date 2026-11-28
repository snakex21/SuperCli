package webgui

import (
	"strconv"
	"strings"
)

// The page background of each theme (app.css --bg). The native window, the
// WebView2 default background and the inline style in the served index.html
// use it so the very first visible frame already has the theme's colour
// (previously the window flashed black before the page painted).
// TestThemeBackgroundsMatchCSS keeps these in step with app.css.
var themeBackgrounds = map[string]string{
	"dark":     "#101014",
	"light":    "#fafafa",
	"midnight": "#090d14",
}

func themeName(theme string) string {
	if _, ok := themeBackgrounds[theme]; ok {
		return theme
	}
	return "dark"
}

func themeBackground(theme string) string { return themeBackgrounds[themeName(theme)] }

// uiThemeBackground is the saved theme's background (dark when unset).
func uiThemeBackground(dataDir string) string {
	uiSettingsMu.Lock()
	theme, _ := readUISettings(dataDir)["ui.theme"].(string)
	uiSettingsMu.Unlock()
	return themeBackground(theme)
}

func parseHexColor(s string) (r, g, b uint8, ok bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return 0, 0, 0, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	return uint8(v >> 16), uint8(v >> 8), uint8(v), true
}

// themeHeadStyle is the inline <head> style for the first paint.
func themeHeadStyle(theme string) string {
	theme = themeName(theme)
	scheme := "dark"
	if theme == "light" {
		scheme = "light"
	}
	return `<style id="boot-theme">html,body{background:` + themeBackground(theme) + `;color-scheme:` + scheme + `}</style>`
}
