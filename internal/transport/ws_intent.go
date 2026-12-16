package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/monoclock"
	"github.com/shady2k/nocx/internal/session"
)

const (
	maxSessionIntentBytes    = 1 << 20
	sessionIntentBudgetNanos = int64(5_000_000_000)
)

// sessionIntentKinds is the wire's closed kind set: the whole of
// sessionruntime's intent vocabulary and nothing else (nocx-zg3k3.3.1). It is a
// set rather than a chain of comparisons because the kinds are what the RUNTIME
// encodes, and a kind this protocol does not carry is the CALLER's error — a
// spelling missing here must be refused as a bad request rather than forwarded
// as an intent the runtime would then answer cannot_encode.
var sessionIntentKinds = map[string]struct{}{
	"key": {}, "text": {}, "paste": {}, "mouse": {}, "focus": {},
}

type sessionIntentParams struct {
	SessionID   string `json:"sessionId"`
	AccessEpoch uint64 `json:"accessEpoch"`
	Kind        string `json:"kind"`
	Payload     []byte `json:"payload"`
	// Framing is the paste framing the caller asked for (nocx-evj4b.1.2):
	// empty/auto lets the runtime frame by the program's own mode, bare says
	// never bracket it. It is a request, not an encoding: the runtime still
	// owns the bytes.
	Framing string `json:"framing"`
}

type sessionIntentResult struct {
	State        string               `json:"state"`
	BytesWritten int                  `json:"bytesWritten"`
	FenceAfter   uint64               `json:"fenceAfter"`
	RetryAfterMs int                  `json:"retryAfterMs,omitempty"`
	Refusal      *proto.IntentRefusal `json:"refusal,omitempty"`
	// AccessEpoch is the epoch in force when the pane's session decided this
	// (nocx-zg3k3.3.1): the number the renderer presents with its next
	// intent, and the one a refusal answers with so the intent just refused
	// can be sent again.
	AccessEpoch uint64 `json:"accessEpoch,omitempty"`
}

func validateSessionIntentRaw(raw json.RawMessage) string {
	var p sessionIntentParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return "invalid session.intent params"
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "invalid session.intent params"
	}
	for name := range fields {
		switch name {
		case "sessionId", "accessEpoch", "kind", "payload", "framing":
		default:
			return "invalid session.intent params: unknown field " + name
		}
	}
	// AccessEpoch is deliberately NOT required (nocx-zg3k3.3.1): a controller
	// that has none yet sends none, and the session refuses the intent with
	// the epoch in force rather than this layer inventing one. The refusal
	// writes nothing, and the result names the epoch to present next.
	if p.Framing != "" && p.Framing != "auto" && p.Framing != "bare" {
		return "invalid session.intent params: invalid framing"
	}
	_, knownKind := sessionIntentKinds[p.Kind]
	if p.SessionID == "" || !knownKind || len(p.Payload) > maxSessionIntentBytes {
		return "invalid session.intent params"
	}
	if _, err := session.IDToBytes(session.ID(p.SessionID)); err != nil {
		return "invalid session.intent params: invalid sessionId"
	}
	return ""
}

// inputGateOf returns the lock this session orders its input under, or nil when
// no open order is racing it. The session carries the gate as an optional
// method, exactly as it carries SetInputTap: a session with no order beside it
// has nothing to order.
func inputGateOf(sess any) sync.Locker {
	if gated, ok := sess.(interface{ InputGate() sync.Locker }); ok {
		return gated.InputGate()
	}
	return nil
}

type sessionIntentHandler struct {
	server *WSServer
	source paneIntentSource
	r      Responder
	state  *connState
}

func (h sessionIntentHandler) handle(ctx context.Context, req jsonrpcRequest) {
	var p sessionIntentParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params"})
		return
	}
	sid := session.ID(p.SessionID)
	rx := h.server.getRx(sid)
	owned, generation, ok := h.state.activeAt(sid, rx)
	if !ok {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params: unknown sessionId"})
		return
	}
	if h.source == nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32601, Message: "method not found: session intent not wired"})
		return
	}
	var expired []lifecycle.AttemptID
	var binding unsentAttemptOwner
	// The lifecycle publisher takes the lane order before the binding locks.
	// Settle after releasing the input and activity gates below.
	defer func() {
		for _, id := range expired {
			attempt, ok := h.server.lifecyclePub.Attempt(id)
			if !ok {
				continue
			}
			binding.lane = attempt.Lane
			abandoned, err := h.server.lifecyclePub.AbandonUnsentAttempt(ctx, id, func() func() {
				return h.server.lockUnsentBinding(&binding, h.state, sid)
			})
			if err != nil {
				log.From(ctx).Warn("failed to settle expired command input", "attempt", id, "err", err)
			} else if abandoned {
				h.server.forgetUnsentAttempt(string(id), sid)
			}
		}
	}()
	// INPUT ADMISSION AND THE SWAP DECISION ARE ONE CRITICAL SECTION (design
	// §5.2, nocx-oalo1.8.8). The helper writes the byte before this reply
	// lands, so the open order's input tap is still quiet while the byte is in
	// flight; a `prompt_ready` in that window would close a shell somebody's
	// input was released to. The gate is taken BEFORE the write and held until
	// the byte is recorded, so the order cannot read "nothing typed" between
	// the two, and no new intent can slip in before the order closes the shell
	// it replaces.
	gate := inputGateOf(owned)
	if gate != nil {
		gate.Lock()
		defer gate.Unlock()
	}
	// The session may have been replaced while this intent waited for the
	// gate. Do not hand input for the retired shell to the helper.
	if closed, ok := owned.(interface{ InputClosed() bool }); ok && closed.InputClosed() {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "session.intent: session closed"})
		return
	}
	if rx != nil {
		if !rx.lockActive(generation) {
			_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params: inactive sessionId"})
			return
		}
		defer rx.activityMu.RUnlock()
		current, held := h.state.get(sid)
		if !held || current != owned {
			_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params: inactive sessionId"})
			return
		}
	}

	// This is structured intent on the control plane, not PTY bytes. The
	// helper's runtime encodes it against the program's current modes.
	kind := lifecycle.OtherInput
	if rx != nil {
		rx.mu.Lock()
		binding = unsentAttemptOwner{
			conn: rx.subscriber, rx: rx, generation: generation, subscriberGeneration: rx.subscriberGeneration,
			session: refOf(owned),
		}
		if rx.subState == h.state {
			switch {
			case p.Kind == "paste":
				kind = lifecycle.PasteInput
				for _, b := range p.Payload {
					if b < ' ' || b == 0x7f {
						kind = lifecycle.PasteMayStartInput
						break
					}
				}
			case p.Kind == "key" && string(p.Payload) == "enter":
				kind = lifecycle.EnterInput
			case p.Kind == "focus":
				kind = lifecycle.FocusInput
			}
		}
	}
	settle := h.server.beginSessionIntent(sid, kind)
	if rx != nil {
		rx.mu.Unlock()
	}
	result, err := h.source.Intent(ctx, p.SessionID, proto.IntentParams{
		Interactive: true,
		AccessEpoch: p.AccessEpoch,
		CommitBy:    int64(monoclock.Now()) + sessionIntentBudgetNanos,
		Kind:        p.Kind,
		Payload:     p.Payload,
		Framing:     p.Framing,
	})
	// THE FENCE CLOSES ON EVERY BRANCH, EXACTLY ONCE (review ALX-2982 item 1).
	// Leaving it open leaks the counter: `promptConfirmed` then reads the fence
	// on every later `prompt_ready`, admission never reopens, and the next Stop
	// of an unsent attempt waits for a shell fact that cannot arrive — the
	// ALX-2927 hang, back for the rest of the tab's life. So the one question
	// asked here is "could this intent have put a byte in the shell", and the
	// only conclusive "no" is the runtime's own word for it.
	if settle != nil {
		outcome := lifecycle.InputUncertain
		if !intentMayHaveWritten(result, err) {
			outcome = lifecycle.InputNotWritten
			if result.State == "refused" && result.BytesWritten == 0 &&
				result.Refusal != nil && result.Refusal.Cause == "commit_deadline" {
				outcome = lifecycle.InputExpired
			}
		} else if err == nil && result.State == "executed" && result.BytesWritten > 0 {
			outcome = lifecycle.InputWritten
		}
		if rx != nil {
			rx.mu.Lock()
			if rx.subscriberGeneration != binding.subscriberGeneration {
				outcome = lifecycle.InputUncertain
			}
		}
		expired = settle(outcome)
		if rx != nil {
			rx.mu.Unlock()
		}
	}
	if err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32603, Message: fmt.Sprintf("session.intent: %v", err)})
		return
	}
	// THE PERSON'S INPUT IS INPUT, WHICHEVER PATH WROTE IT (design §5.2,
	// nocx-oalo1.8.8). An intent's bytes are written by the helper's session
	// owner and never pass this session's own write loop, so the tap — the one
	// owner of "a byte went to this terminal" — is told what the runtime
	// committed. The open order reads that tap before it may replace a shell,
	// and a quiet swap over a pane somebody was typing into is the defect this
	// closes.
	if result.BytesWritten > 0 {
		if noter, ok := owned.(interface{ NoteInput(int) }); ok {
			noter.NoteInput(result.BytesWritten)
		}
	}
	raw, err := json.Marshal(sessionIntentResult{
		State: result.State, BytesWritten: result.BytesWritten,
		FenceAfter: result.FenceAfter, RetryAfterMs: result.RetryAfterMs,
		Refusal: result.Refusal, AccessEpoch: result.AccessEpoch,
	})
	if err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32603, Message: "Internal error"})
		return
	}
	_ = h.r.TryResult(req.ID, raw)
}

// intentMayHaveWritten answers the input fence's one question.
//
// `settle(true)` is the answer for a byte that may have reached the shell, and
// it costs only the confirmation of the prompt this intent was admitted on: the
// next authenticated `prompt_ready` confirms it again, so the fence is
// self-healing rather than something a caller must prove safe. `settle(false)`
// is reserved for `refused` and for final receipts that report zero bytes.
// An executed intent can encode to an empty payload. The helper settles it
// without offering a write. An error is uncertain by
// construction: the helper may have taken the payload before the deadline or
// the connection failed, and `CommitBy` is checked before the payload reaches
// the writer (commitIntent → writeStart → runWriter → proc.Write), so a write
// already begun can land after it.
func intentMayHaveWritten(result proto.IntentResult, err error) bool {
	if err != nil {
		return true
	}
	switch result.State {
	case "refused":
		return false
	case "cancelled", "executed":
		return result.BytesWritten != 0
	default:
		// failed_partial, delivery_unknown, in_progress, and any
		// spelling this protocol does not know are all "may have written".
		return true
	}
}
