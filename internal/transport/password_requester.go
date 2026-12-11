package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shady2k/nocx/internal/ssh"
)

// RequestConnectionPassword asks any connected renderer for a connection
// password: it sends a connections.passwordRequest notification naming the
// connection and account (nocx-s8jn — every password prompt must say which
// password it is asking for) and blocks until one responds via
// connections.passwordResolved, or the context is done.
//
// It is the same shape as UnlockRequester — backend asks a renderer and
// blocks for the answer, behind an interface wired at the one composition
// root — with a different meaning. The outcome is one of three, each with
// its own error type and message:
//
//   - ErrPasswordNoClientConnected — no renderer is attached;
//   - ErrPasswordPromptCancelled — the user dismissed the prompt;
//   - any other error — the vault sealed / store refused (surfaced by the
//     caller, which is where the vault lives).
//
// The answer's Remember flag is a request, not a fact: the caller decides
// where and whether the password is stored (vault secret + profile
// reference, ADR-0017), and only reports success once the reference
// persisted.
func (s *WSServer) RequestConnectionPassword(ctx context.Context, req ssh.PasswordRequest) (ssh.PasswordAnswer, error) {
	if err := ctx.Err(); err != nil {
		return ssh.PasswordAnswer{}, err
	}
	rid, ch, err := s.asks.register()
	if err != nil {
		return ssh.PasswordAnswer{}, err
	}

	kind := req.Kind
	if kind == "" {
		// The old caller's meaning, and the only kind that existed before
		// ADR-zb1e12cx: a request that does not say what it wants wants the
		// connection's password.
		kind = ssh.AskPassword
	}
	ask := map[string]any{
		"requestId":  rid,
		"connection": req.Connection,
		"user":       req.User,
		"host":       req.Host,
		"reason":     req.Reason,
		"kind":       string(kind),
	}
	if req.Key != "" {
		ask["key"] = req.Key
	}
	if req.KeyFingerprint != "" {
		ask["keyFingerprint"] = req.KeyFingerprint
	}
	if req.Port != 0 {
		ask["port"] = req.Port
	}
	if err := s.broadcastAsk("connections.passwordRequest", ask, ErrPasswordNoClientConnected); err != nil {
		s.asks.drop(rid)
		return ssh.PasswordAnswer{}, err
	}

	select {
	case res := <-ch:
		if res.err != nil {
			return ssh.PasswordAnswer{}, res.err
		}
		var payload passwordAnswerPayload
		if err := json.Unmarshal(res.result, &payload); err != nil {
			return ssh.PasswordAnswer{}, fmt.Errorf("decode password answer: %w", err)
		}
		if err := payload.belongsTo(req, kind); err != nil {
			return ssh.PasswordAnswer{}, err
		}
		return ssh.PasswordAnswer{Password: payload.Password, Remember: payload.Remember}, nil
	case <-ctx.Done():
		// RETIRED, NOT DROPPED, for the reason unlock_requester.go's
		// retire gives: this ask reached a renderer, so the person may answer
		// the prompt they were shown after the operation that asked gave up.
		s.asks.retire(rid)
		ask["closed"] = true
		_ = s.broadcastAsk("connections.passwordRequest", ask, ErrPasswordNoClientConnected)
		return ssh.PasswordAnswer{}, ctx.Err()
	}
}

// The server satisfies the ssh seam directly, which is how the direct-host
// open carries the ask (nocx-1ebrs.44): the sessionOpener stamps the server
// itself on the config, and a compile break here names the field that moved.
var _ ssh.ConnectionPasswordRequester = (*WSServer)(nil)

// ErrPasswordNoClientConnected is returned by RequestConnectionPassword
// when no renderer is attached to receive the notification. One of the
// three distinct outcomes of a connection-password ask (with the sealed
// vault, surfaced by the caller, and the cancelled prompt) — distinct
// message, distinct type, never folded into the unlock ask's error.
var ErrPasswordNoClientConnected = errors.New("no client connected to ask for the connection password")

// ErrPasswordPromptCancelled is returned by RequestConnectionPassword when
// the user dismissed the password prompt. The connection fails with this
// reason rather than with ErrNoAuthMethod — the user was asked and said
// no; the configuration error never fired.
var ErrPasswordPromptCancelled = errors.New("connection password prompt cancelled")

// passwordAnswerPayload is the wire shape of a submitted answer. It is the
// only place the secret crosses as a JSON value; it is deliberately a
// transport-local type so the ssh package's answer struct never becomes a
// serialization contract.
type passwordAnswerPayload struct {
	Password string `json:"password"`
	Remember bool   `json:"remember"`
	// Kind and Key are the answer's own statement of what it answers
	// (ADR-zb1e12cx). Both are optional — the old renderer sends neither —
	// and a statement that disagrees with the ask is refused rather than
	// used: a passphrase typed into a password ask is a wrong secret in the
	// wrong connection.
	Kind string `json:"kind,omitempty"`
	Key  string `json:"key,omitempty"`
}

// belongsTo refuses an answer that names a different question than the one it
// was given for. An answer that names nothing is the old renderer and is
// accepted, because the request id it arrived on already binds it to this ask.
func (p passwordAnswerPayload) belongsTo(req ssh.PasswordRequest, kind ssh.AskKind) error {
	if p.Kind != "" && ssh.AskKind(p.Kind) != kind {
		return fmt.Errorf("the answer is a %s and the ask is a %s", p.Kind, kind)
	}
	if p.Key != "" && req.Key != "" && p.Key != req.Key {
		return fmt.Errorf("the answer names key %q and the ask names %q", p.Key, req.Key)
	}
	if kind == ssh.AskPassphrase && p.Remember {
		// A passphrase may not be remembered by this route: there is no
		// profile to bind a config-named key to, and a stored answer would
		// outlive the file it unlocks (ADR-zb1e12cx).
		return fmt.Errorf("a key passphrase cannot be remembered")
	}
	return nil
}

// handlePasswordResolved handles the connections.passwordResolved RPC from
// the renderer: it looks up the pending ask and signals its channel.
func (h askResolverHandlers) handlePasswordResolved(req jsonrpcRequest) {
	var params struct {
		RequestID string `json:"requestId"`
		Outcome   string `json:"outcome"`
		Password  string `json:"password,omitempty"`
		Remember  bool   `json:"remember,omitempty"`
		Kind      string `json:"kind,omitempty"`
		Key       string `json:"key,omitempty"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		_ = h.r.TryError(req.ID, RPCError{Code: -32602, Message: "Invalid params"})
		return
	}

	pa, ok := h.claim(req, params.RequestID)
	if !ok {
		return
	}

	switch params.Outcome {
	case "submitted":
		payload, err := json.Marshal(passwordAnswerPayload{
			Password: params.Password,
			Remember: params.Remember,
			Kind:     params.Kind,
			Key:      params.Key,
		})
		if err != nil {
			pa.ch <- askResolution{err: fmt.Errorf("encode password answer: %w", err)}
		} else {
			pa.ch <- askResolution{result: payload}
		}
	case "cancelled":
		pa.ch <- askResolution{err: ErrPasswordPromptCancelled}
	default:
		pa.ch <- askResolution{err: fmt.Errorf("password prompt resolved with unknown outcome: %q", params.Outcome)}
	}

	_ = h.r.TryResult(req.ID, json.RawMessage("{}"))
}
