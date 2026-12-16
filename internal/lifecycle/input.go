package lifecycle

// InputKind identifies the two steps of an ordinary assistant submission.
type InputKind uint8

const (
	OtherInput InputKind = iota
	PasteInput
	PasteMayStartInput
	EnterInput
	FocusInput
)

// InputOutcome is the writer's verdict about delivery.
type InputOutcome uint8

const (
	InputNotWritten InputOutcome = iota
	InputWritten
	InputUncertain
	// InputExpired is a commit-deadline refusal with a receipt proving zero bytes.
	InputExpired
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

// commandInput exists from command admission until the sequential Paste
// and Enter settle, or until another input or lifecycle transition breaks
// the chain. Its pointer also identifies the exact input generation.
type commandInput struct {
	attempt       AttemptID
	domain        DomainID
	epoch         uint64
	phase         commandInputPhase
	pasteMayStart bool
}

// BeginInput fences reuse until the admitted write settles. The caller
// settles once even when the writer cannot establish a delivery outcome.
func (k *Kernel) BeginInput(lane LaneID, kind InputKind) func(InputOutcome) AttemptID {
	k.mu.Lock()
	ls := k.lanes[lane]
	var input *commandInput
	if ls != nil {
		input = ls.commandInput
		switch {
		case kind == FocusInput:
			ls.focusPending++
		case input == nil:
		case ls.inputPending == 0 && (kind == PasteInput || kind == PasteMayStartInput) && input.phase == awaitPaste:
		case ls.inputPending == 0 && kind == EnterInput && input.phase == awaitEnter:
			input.phase = awaitStart
		default:
			ls.commandInput = nil
			input = nil
		}
		ls.inputPending++
	}
	k.mu.Unlock()
	return func(outcome InputOutcome) AttemptID {
		if ls == nil {
			return ""
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		ls.inputPending--
		if outcome == InputWritten || outcome == InputUncertain {
			ls.promptConfirmed = false
		}
		if kind == FocusInput {
			ls.focusPending--
			if outcome == InputWritten || outcome == InputUncertain {
				// The focus may have written even if it was admitted
				// before the composer reserved the command.
				ls.commandInput = nil
			}
			return ""
		}
		if input == nil || ls.commandInput != input {
			return ""
		}
		ls.commandInput = nil
		if outcome == InputExpired && ls.inputPending == 0 && !input.pasteMayStart {
			return input.attempt
		}
		if outcome != InputWritten || ls.inputPending != 0 {
			return ""
		}
		if (kind == PasteInput || kind == PasteMayStartInput) && input.phase == awaitPaste {
			input.phase = awaitEnter
			input.pasteMayStart = kind == PasteMayStartInput
			ls.commandInput = input
		} else if kind == EnterInput && input.phase == enterPromptReady {
			ls.promptConfirmed = true
		}
		return ""
	}
}

// observeCommandInput advances only the authenticated start, complete and
// fresh prompt of the attempt whose Enter is still in flight.
func (k *Kernel) observeCommandInput(ls *laneState, d *Domain, input *commandInput, previous AttemptID, event EventKind) {
	if input == nil {
		return
	}
	matches := d.ID == input.domain && d.Epoch == input.epoch && previous == input.attempt
	if matches && event == KindPromptReady && ls.lifecycle == LifecycleRunning && ls.lifecycleAttempt == input.attempt {
		// The first prompt can race either side of the Paste/Enter pair.
		// It primes this attempt but neither starts it nor proves readiness.
		return
	}
	if matches && ls.inputPending == 1 {
		switch {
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
