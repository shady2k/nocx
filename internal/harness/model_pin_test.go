package harness

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type admissionProtocol struct {
	shellProtocol
	models chan string
}

func (p admissionProtocol) NewCodec(SessionInfo, Launch) Codec { return p }
func (p admissionProtocol) BeginTurn(spec TurnSpec) []Step {
	model := spec.Model
	if model == "" {
		model = "native"
	}
	p.models <- model
	command := "prompt"
	if spec.Text == "fail" {
		command = "fail"
	}
	return []Step{
		{Command: Command{Name: "barrier"}, Barrier: true, Model: func() string { return model }},
		{Command: Command{Name: command}, Prompt: true},
	}
}

func (admissionProtocol) Start(context.Context, TurnSpec) (Launch, error) {
	return Launch{Argv: []string{"/bin/sh", "-c", `while read -r id name; do
case "$name" in
barrier) echo "response $id";;
prompt) echo end;;
fail) echo invalid_grant;;
esac
done`}}, nil
}

func (p admissionProtocol) Decode(line []byte) (Decoded, error) {
	if string(line) == "invalid_grant" {
		return Decoded{Events: []Event{failure("invalid_grant")}}, nil
	}
	return p.shellProtocol.Decode(line)
}

func TestModelPinRecordingFailureFailsTheTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), turnHangGuard)
	defer cancel()
	models := make(chan string, 1)
	m := NewSessionManager(Base{}, admissionProtocol{models: models})
	defer func() { _ = m.Close(ctx) }()
	turn, err := m.Run(ctx, TurnSpec{ConversationID: "pin", ModelSelected: func(context.Context, string) error { return errors.New("pin write failed") }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = turn.Wait(ctx); err == nil || !strings.Contains(err.Error(), "pin write failed") {
		t.Fatalf("turn error = %v, want pin write failure", err)
	}
}

func TestFailedFirstTurnCanChangeModelAndFirstAnswerPinsIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), turnHangGuard)
	defer cancel()
	models := make(chan string, 3)
	m := NewSessionManager(Base{}, admissionProtocol{models: models})
	defer func() { _ = m.Close(ctx) }()
	var pins []string
	spec := TurnSpec{
		ConversationID: "pin", Model: "broken-model", Text: "fail",
		ModelSelected: func(_ context.Context, model string) error { pins = append(pins, model); return nil },
	}
	first, err := m.Run(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.Wait(ctx); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("first turn error = %v, want invalid_grant", err)
	}
	if len(pins) != 0 {
		t.Fatalf("failed model was recorded: %v", pins)
	}

	spec.Model, spec.Text = "working-model", "answer"
	second, err := m.Run(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	// This turn may be queued before the second turn answers.
	spec.Model = "changed-role"
	third, err := m.Run(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range []Turn{second, third} {
		if _, err := turn.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"broken-model", "working-model", "working-model"} {
		if got := <-models; got != want {
			t.Fatalf("model = %q, want %q", got, want)
		}
	}
	if len(pins) != 1 || pins[0] != "working-model" {
		t.Fatalf("unexpected pins: %v", pins)
	}
}
