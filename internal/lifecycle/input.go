package lifecycle

// InputKind identifies the two steps of an ordinary assistant submission.
type InputKind uint8

const (
	OtherInput InputKind = iota
	PasteInput
	EnterInput
)

// InputOutcome is the writer's verdict about delivery.
type InputOutcome uint8

const (
	InputNotWritten InputOutcome = iota
	InputWritten
	InputUncertain
)

type commandInputPhase uint8

const (
	awaitPaste commandInputPhase = iota
	awaitEnter
	awaitStart
	awaitComplete
	awaitPrompt
	enterPromptReady
)

// commandInput exists from assistant admission until the sequential Paste
// and Enter settle, or until another input or lifecycle transition breaks
// the chain. Its pointer also identifies the exact input generation.
type commandInput struct {
	attempt AttemptID
	domain  DomainID
	epoch   uint64
	phase   commandInputPhase
}

// BeginInput fences reuse until the admitted write settles. The caller
// settles once even when the writer cannot establish a delivery outcome.
func (k *Kernel) BeginInput(lane LaneID, kind InputKind) func(InputOutcome) {
	k.mu.Lock()
	ls := k.lanes[lane]
	var input *commandInput
	if ls != nil {
		input = ls.commandInput
		switch {
		case input == nil:
		case ls.inputPending == 0 && kind == PasteInput && input.phase == awaitPaste:
		case ls.inputPending == 0 && kind == EnterInput && input.phase == awaitEnter:
			input.phase = awaitStart
		default:
			ls.commandInput = nil
			input = nil
		}
		ls.inputPending++
	}
	k.mu.Unlock()
	return func(outcome InputOutcome) {
		if ls == nil {
			return
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		ls.inputPending--
		if outcome != InputNotWritten {
			ls.promptConfirmed = false
		}
		if input == nil || ls.commandInput != input {
			return
		}
		ls.commandInput = nil
		if outcome != InputWritten || ls.inputPending != 0 {
			return
		}
		if kind == PasteInput && input.phase == awaitPaste {
			input.phase = awaitEnter
			ls.commandInput = input
		} else if kind == EnterInput && input.phase == enterPromptReady {
			ls.promptConfirmed = true
		}
	}
}

// observeCommandInput advances only the authenticated start, complete and
// fresh prompt of the attempt whose Enter is still in flight.
func (k *Kernel) observeCommandInput(ls *laneState, d *Domain, input *commandInput, previous AttemptID, event EventKind) {
	if input == nil {
		return
	}
	if d.ID == input.domain && d.Epoch == input.epoch && previous == input.attempt && ls.inputPending == 1 {
		switch {
		case event == KindPromptReady && input.phase == awaitStart && ls.lifecycle == LifecycleRunning:
			// A priming prompt cannot confirm readiness. An authenticated
			// start of this attempt can still follow it.
		case event == KindStart && input.phase == awaitStart && ls.lifecycleAttempt == input.attempt:
			input.phase = awaitComplete
		case event == KindComplete && input.phase == awaitComplete && k.attempts[input.attempt].State == AttemptCompleted:
			input.phase = awaitPrompt
		case event == KindPromptReady && input.phase == awaitPrompt && ls.lifecycle == LifecyclePromptReady:
			input.phase = enterPromptReady
		default:
			ls.commandInput = nil
			return
		}
		ls.commandInput = input
	} else if event == KindStart || event == KindComplete || event == KindPromptReady || event == KindSnapshot {
		ls.commandInput = nil
	}
}
