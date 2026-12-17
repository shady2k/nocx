package settings_test

import (
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/settings"
)

func TestTerminalCompletionModePersistsOnlySupportedValues(t *testing.T) {
	doc := &fakeDoc{}
	secrets := &fakeSecretStore{}
	reg := settings.New(doc, secrets)
	assertMode := func(r *settings.Registry, want string) {
		t.Helper()
		got, err := r.GetSelect(settings.TerminalCompletionMode)
		if err != nil || got != want {
			t.Fatalf("terminal completion mode = %q, %v; want %q", got, err, want)
		}
	}
	assertMode(reg, "nocx")
	for _, mode := range []string{"shell", "nocx"} {
		if err := reg.SetSelect(settings.TerminalCompletionMode, mode); err != nil {
			t.Fatal(err)
		}
		assertMode(settings.New(doc, secrets), mode)
	}
	if err := reg.SetSelect(settings.TerminalCompletionMode, "unsupported"); !errors.Is(err, settings.ErrValidation) {
		t.Fatalf("setting unsupported mode: %v, want validation error", err)
	}
	assertMode(settings.New(doc, secrets), "nocx")
}
