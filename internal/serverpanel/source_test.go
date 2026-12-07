package serverpanel_test

// THE REASON IS THE PRODUCT UNTIL THE LAUNCHER LANDS (ADR-5pfm5ste).
//
// These tests say what the package answers now, and they are deliberately thin:
// the launcher's own refusals (a socket that is not 0600, a token that does not
// match, a child that writes more than one line, a bridge asked for anything
// but the two fixed commands) arrive with the child they are about.

import (
	"testing"

	"github.com/shady2k/nocx/internal/serverpanel"
)

func TestABuildWithoutDavishSaysSoInsteadOfFramingNothing(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New(serverpanel.Config{})
	if err != nil {
		t.Fatalf("the launcher did not open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	url, reason, err := bootstrap(t, src, "session-1", "services", "conn-1")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	// Never both, and never neither: a URL that opens on nothing reads as
	// "there are no services", which is a different and wrong answer.
	if url != "" {
		t.Fatalf("a build with no davish handed out a URL: %q", url)
	}
	if reason != serverpanel.ReasonDavishNotInstalled {
		t.Fatalf("reason = %q, want %q", reason, serverpanel.ReasonDavishNotInstalled)
	}
}

func TestAPanelWithNoPaneAsksForNothing(t *testing.T) {
	t.Parallel()
	src, err := serverpanel.New(serverpanel.Config{})
	if err != nil {
		t.Fatalf("the launcher did not open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	if _, reason, _ := bootstrap(t, src, "", "services", "conn-1"); reason != serverpanel.ReasonHelperRequired {
		t.Fatalf("an empty pane answered %q, want %q", reason, serverpanel.ReasonHelperRequired)
	}
}
