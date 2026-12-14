package app

import (
	"context"
	"testing"

	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/notify"
)

// A refusal's code is the half a renderer translates, so a code this build's
// window has no sentence for is a refusal the reader cannot read
// (nocx-e6kmg.48). The check lives where the refusal leaves the process,
// because that is the last point it can still be corrected: it travels as
// `unattributed` — the code that says no refusal was decided — and the fact is
// logged, so a producer that grew a name without the closed set growing is
// visible instead of silent.
func TestARefusalCodeOutsideTheSetTravelsAsUnattributed(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		want       string
	}{
		{name: "a code the set knows travels as itself", code: "prohibited", want: "prohibited"},
		{name: "the ask's own code travels as itself", code: "unmatched", want: "unmatched"},
		{name: "a resubmitted operation stays a conflict", code: "duplicate", want: "duplicate"},
		{name: "a name nothing declares", code: "policy-said-no", want: "unattributed"},
		{name: "no code at all", code: "", want: "unattributed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := logtest.New(t)
			var events []notify.Event
			effects := panelEffects{
				binding: assistant.EffectBinding{Module: "server-panel", Owner: 7},
				frame:   "frame-1",
				toast: func(_ context.Context, _ uint64, event notify.Event) error {
					events = append(events, event)
					return nil
				},
			}
			effects.reportDenial(ctx, "exec", 3, &assistant.EffectDenial{
				Reason: "The panel policy prohibits this operation.",
				Code:   assistant.DenialCode(tc.code),
			})
			if len(events) != 1 {
				t.Fatalf("toasts = %d, want 1", len(events))
			}
			if events[0].Denial == nil {
				t.Fatal("the refusal carried no code")
			}
			if got := events[0].Denial.Reason; got != tc.want {
				t.Fatalf("reason on the wire = %q, want %q", got, tc.want)
			}
			wantDecision := "refuse"
			if tc.want == "duplicate" {
				wantDecision = "conflict"
			}
			if got := events[0].Denial.Decision; got != wantDecision {
				t.Fatalf("decision on the wire = %q, want %q", got, wantDecision)
			}
		})
	}
}
