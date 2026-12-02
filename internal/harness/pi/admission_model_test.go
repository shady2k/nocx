package pi

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/harness"
	fakemodel "github.com/shady2k/nocx/internal/harness/fakemodeltest"
)

func TestRealPiCancelledBeforeFirstAnswerLeavesModelUnpinned(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	c, fake := configuredPi(t, fakemodel.Response{Block: gate}, fakemodel.Response{Text: []string{"continued"}})
	defer func() { _ = c.Close(context.Background()) }()
	selected := make(chan string, 1)
	spec := harness.TurnSpec{ConversationID: "cancel-before-answer", Text: "first question", Dir: t.TempDir(), ModelSelected: func(_ context.Context, model string) error { selected <- model; return nil }}
	turn := piTurn(t, c, spec)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := fake.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	select {
	case model := <-selected:
		t.Fatalf("model pinned before an answer: %q", model)
	default:
	}
	if err := turn.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	piCollect(t, turn)
	if _, err := turn.Wait(ctx); !errors.Is(err, harness.ErrCancelled) {
		t.Fatalf("cancel: %v", err)
	}
	select {
	case model := <-selected:
		t.Fatalf("model pinned by cancellation: %q", model)
	default:
	}
	spec.Text = "continue question"
	piSuccess(t, c, spec)
	select {
	case model := <-selected:
		if model != "nocx-test/test-model" {
			t.Fatalf("answer pinned %q", model)
		}
	default:
		t.Fatal("successful answer did not pin the model")
	}
}

func TestRealPiModelPersistenceFailurePreventsAnswerPublication(t *testing.T) {
	c, _ := configuredPi(t, fakemodel.Response{Text: []string{"must not publish"}})
	defer func() { _ = c.Close(context.Background()) }()
	spec := harness.TurnSpec{ConversationID: "pin-write-failure", Text: "question", Dir: t.TempDir(), ModelSelected: func(context.Context, string) error { return errors.New("pin storage unavailable") }}
	turn := piTurn(t, c, spec)
	events := piCollect(t, turn)
	if _, err := turn.Wait(context.Background()); err == nil {
		t.Fatalf("persistence failure accepted: %+v", events)
	}
	for _, event := range events {
		if event.Kind == harness.EventAnswerDelta || event.Kind == harness.EventEnd {
			t.Fatalf("answer escaped model persistence failure: %+v", event)
		}
	}
}

func TestRealPiUnpinnedExplicitModelReturnsToAgentDefault(t *testing.T) {
	for _, state := range []string{"failed", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			gate := make(chan struct{})
			defer close(gate)
			response := fakemodel.Response{StatusCode: 401, Error: "invalid_grant"}
			if state == "cancelled" {
				response = fakemodel.Response{Block: gate}
			}
			c, fake := configuredPi(t, response, fakemodel.Response{Text: []string{"default answer"}})
			t.Cleanup(func() { _ = c.Close(context.Background()) })
			agentDir := piAgentDir(c.env)
			addPiTestModel(t, agentDir, "explicit-model")
			writePiJSON(t, filepath.Join(agentDir, "settings.json"), map[string]string{
				"defaultProvider": "nocx-test", "defaultModel": "test-model",
			})
			ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
			defer stop()
			spec := harness.TurnSpec{ConversationID: "default-after-unanswered-turn", Model: "nocx-test/explicit-model", Text: "first question"}
			turn := piTurn(t, c, spec)
			if state == "cancelled" {
				if _, err := fake.WaitRequests(ctx, 1); err != nil {
					t.Fatal(err)
				}
				if err := turn.Cancel(ctx); err != nil {
					t.Fatal(err)
				}
			}
			piCollect(t, turn)
			if _, err := turn.Wait(ctx); err == nil || (state == "cancelled" && !errors.Is(err, harness.ErrCancelled)) {
				t.Fatalf("first turn %s: %v", state, err)
			}

			spec.Model = ""
			spec.Text = "retry using agent default"
			piSuccess(t, c, spec)
			requests := fake.Requests()
			if len(requests) != 2 || requests[0].Model != "explicit-model" || requests[1].Model != "test-model" {
				t.Fatalf("provider models across the retry = %+v, want explicit-model then test-model", requests)
			}
		})
	}
}
