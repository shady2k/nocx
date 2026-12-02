package settings_test

import (
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/settings"
)

func TestTerminalFont_SelectionSurvivesReloadAndRejectsUnknownFaces(t *testing.T) {
	for _, family := range []string{"nordwand-mono", "openmono"} {
		t.Run(family, func(t *testing.T) {
			testTerminalFontSelection(t, family)
		})
	}
}

func testTerminalFontSelection(t *testing.T, family string) {
	t.Helper()
	doc := &fakeDoc{}
	reg := settings.New(doc, &fakeSecretStore{})
	defaults, err := reg.GetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := defaults.Values["terminal.fontFamily"]; got != "system" {
		t.Fatalf("default font = %v, want system", got)
	}
	if applyErr := reg.ApplyValues(map[string]any{"terminal.fontFamily": family}); applyErr != nil {
		t.Fatal(applyErr)
	}
	reloaded := settings.New(doc, &fakeSecretStore{})
	snapshot, err := reloaded.GetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Values["terminal.fontFamily"]; got != family {
		t.Fatalf("font after reload = %v, want %s", got, family)
	}
	if applyErr := reloaded.ApplyValues(map[string]any{"terminal.fontFamily": "missing-font"}); !errors.Is(applyErr, settings.ErrValidation) {
		t.Fatalf("unknown font: %v, want validation error", applyErr)
	}
	snapshot, err = reloaded.GetSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Values["terminal.fontFamily"]; got != family {
		t.Fatalf("refused font changed selection to %v", got)
	}
	if applyErr := reloaded.ApplyValues(map[string]any{"terminal.fontFamily": "system"}); applyErr != nil {
		t.Fatal(applyErr)
	}
}
