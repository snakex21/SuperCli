package tui

import (
	"strings"
	"testing"

	"supercli/internal/llm"
)

// The reasoning menu's fast-mode row: a model without the priority tier
// says "not available" instead of disappearing; the catalog's per-model
// speed multiplier is shown with the UI language's decimal separator.
func TestFastMenuOption(t *testing.T) {
	m := New(Options{NoColor: true, Language: "pl"})
	if opt := m.fastMenuOption(llm.FastModeState{}); opt.Label != "Tryb szybki — niedostępny dla tego modelu" || opt.Value != fastMenuValue {
		t.Fatalf("unavailable row = %+v", opt)
	}
	opt := m.fastMenuOption(llm.FastModeState{Supported: true, Multiplier: 1.5})
	if opt.Label != "Tryb szybki: wyłączony" || !strings.HasPrefix(opt.Desc, "Szybkość 1,5× · większe zużycie\n") {
		t.Fatalf("supported row = %+v", opt)
	}
	if opt := m.fastMenuOption(llm.FastModeState{Supported: true, On: true, Unconfirmed: true}); opt.Label != "Tryb szybki: włączony" || strings.Contains(opt.Desc, "Szybkość") || !strings.Contains(opt.Desc, "nie potwierdził") {
		t.Fatalf("unconfirmed row = %+v", opt)
	}
	en := New(Options{NoColor: true, Language: "en"})
	if opt := en.fastMenuOption(llm.FastModeState{Supported: true, Multiplier: 2}); !strings.HasPrefix(opt.Desc, "Speed 2× · higher usage") {
		t.Fatalf("en row = %+v", opt)
	}
}
