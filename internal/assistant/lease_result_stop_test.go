package assistant

// A STOP THAT WAS DECIDED AND NOT SHOWN (ALX-2833, ALX-2836).
//
// The model is asked whether to keep waiting, it answers stop, and the
// transport runs the ladder. What it must NOT be told is "TERMINATED" when
// the signal was never addressed or could not be confirmed — that sentence
// is what let the next command be written into a terminal a still-running
// `sudo du` owned. The two sentences are pinned here, next to each other, so
// the difference between a bound that fired and a stop that did not land is
// visible in one screen.

import (
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/content"
)

func TestLeaseResult_AnUnconfirmedStopNeverClaimsTheCommandEnded(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		want    string
	}{
		{"unsupported", "no local process group"},
		{"unreconciled", "could not confirm the command stopped"},
		{"held", "has not started yet"},
		// A stop that named no execution may still have signalled a group —
		// the kernel's foreground one — so the sentence must not say nothing
		// was signalled. What it may say is that nocx cannot prove it reached
		// the run's own command (review finding 7 of 66de4d10a).
		{"nothing-running", "did not name the command"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			leaseErr := &RunLeaseError{
				Reason:          content.TermAgentDeclined,
				StopUnconfirmed: true,
				StopOutcome:     tc.outcome,
			}
			sentence := RunLeaseOutcomeSentence(leaseErr)
			if !strings.Contains(sentence, tc.want) {
				t.Fatalf("sentence %q does not explain the outcome %q", sentence, tc.outcome)
			}
			if strings.Contains(sentence, "ended") || strings.Contains(sentence, "was sent") {
				t.Fatalf("sentence %q claims the command was ended", sentence)
			}
			result := leaseResult("session.wait", leaseErr)
			if !strings.HasPrefix(result, "NOT STOPPED:") {
				t.Fatalf("tool result = %q, want it to open with NOT STOPPED", result)
			}
			if !strings.Contains(result, "may still be running") {
				t.Fatalf("tool result = %q, want it to say the command may still be running", result)
			}
		})
	}
}

func TestLeaseResult_EveryOtherOutcomeKeepsTheEstablishedVocabulary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lease  *RunLeaseError
		prefix string
	}{
		{"a bound that ended the run", &RunLeaseError{Reason: content.TermTimeout}, "TERMINATED:"},
		{"a stop that was delivered", &RunLeaseError{Reason: content.TermAgentDeclined}, "TERMINATED:"},
		{"a submission that never ran", &RunLeaseError{Reason: content.TermTimeout, SubmissionExpired: true}, "NOT RUN:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := leaseResult("session.run", tc.lease); !strings.HasPrefix(got, tc.prefix) {
				t.Fatalf("tool result = %q, want it to open with %q", got, tc.prefix)
			}
		})
	}
}

// A COMMAND THAT ENDED BEFORE THE STOP IS ITS OWN OUTCOME (review finding 1 of
// 66de4d10a). The stop found the call already finished, so nothing was
// signalled — and the model must not read that as nocx having terminated it,
// because its own output is what the block holds.
func TestLeaseResult_ACommandThatFinishedBeforeTheStopSaysSo(t *testing.T) {
	lease := &RunLeaseError{Reason: content.TermAgentDeclined, StopAlreadyEnded: true}
	sentence := RunLeaseOutcomeSentence(lease)
	if !strings.Contains(sentence, "already finished") {
		t.Fatalf("sentence = %q, want it to say the command had already finished", sentence)
	}
	if strings.Contains(sentence, "answered stop, so it was ended") {
		t.Fatalf("sentence = %q, still says the stop ended the command", sentence)
	}
	result := leaseResult("session.wait", lease)
	if !strings.HasPrefix(result, "ALREADY ENDED:") {
		t.Fatalf("tool result = %q, want it to open with ALREADY ENDED", result)
	}
	if !strings.Contains(result, "Its output is in its block") {
		t.Fatalf("tool result = %q, want it to point the model at the block's output", result)
	}
}
