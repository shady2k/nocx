package transport

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/sudoask"
	"github.com/shady2k/nocx/internal/transport/control"
)

const (
	sudoPasswordRequested = "session.sudoPasswordRequested"
	sudoPasswordClosed    = "session.sudoPasswordClosed"
)

type sudoPasswordPrompt struct {
	RequestID string `json:"requestId"`
	AttemptID string `json:"attemptId"`
	SessionID string `json:"sessionId"`
	Host      string `json:"host"`
	Account   string `json:"account,omitempty"`
	Command   string `json:"command"`
}

type sudoPasswordClosedParams struct {
	RequestID string         `json:"requestId"`
	Reason    sudoask.Reason `json:"reason"`
}

type sudoPasswordPresenter struct {
	server *WSServer
}

func (p sudoPasswordPresenter) Present(prompt sudoask.Prompt) error {
	return p.send(prompt.Plan.Responder, sudoPasswordRequested, mustMarshal(sudoPasswordPrompt{
		RequestID: prompt.RequestID,
		AttemptID: prompt.Plan.Attempt,
		SessionID: prompt.Plan.Session,
		Host:      prompt.Plan.Host,
		Account:   prompt.Plan.Account,
		Command:   prompt.Plan.Command,
	}))
}

func (p sudoPasswordPresenter) Close(requestID, responder string, reason sudoask.Reason) {
	_ = p.send(responder, sudoPasswordClosed, mustMarshal(sudoPasswordClosedParams{RequestID: requestID, Reason: reason}))
}

func (p sudoPasswordPresenter) send(responder, method string, raw json.RawMessage) error {
	s := p.server
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	for conn := range s.conns {
		if connectionID(conn) == responder {
			return conn.TryCriticalNotify(method, raw)
		}
	}
	return ErrRequestDisconnected
}

// SetSudoPasswordBroker wires the host ticket broker before Start.
func (s *WSServer) SetSudoPasswordBroker(makeBroker func(sudoask.Presenter) *sudoask.Broker) {
	s.sudoPasswordBroker = makeBroker(sudoPasswordPresenter{server: s})
}

type sudoPasswordAnswer struct {
	requestID string
	submit    bool
	password  []byte
}

// decodeSudoPasswordAnswer owns the decoded byte slice until the broker takes
// it. Validation messages use closed vocabulary so they never echo input.
func decodeSudoPasswordAnswer(raw json.RawMessage) (sudoPasswordAnswer, string) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return sudoPasswordAnswer{}, "expected an object"
	}
	defer func() {
		for _, value := range fields {
			clear(value)
		}
	}()
	var requestID, outcome string
	if json.Unmarshal(fields["requestId"], &requestID) != nil || !sudoask.ValidRequestID(requestID) {
		return sudoPasswordAnswer{}, "requestId is not a sudo request ID"
	}
	if json.Unmarshal(fields["outcome"], &outcome) != nil {
		return sudoPasswordAnswer{}, "outcome is required"
	}
	switch outcome {
	case "cancel":
		if len(fields) == 2 {
			return sudoPasswordAnswer{requestID: requestID}, ""
		}
	case "submit":
		var password string
		if len(fields) == 3 && json.Unmarshal(fields["password"], &password) == nil {
			secret := []byte(password)
			if sudoask.ValidateSecret(secret) == nil {
				return sudoPasswordAnswer{requestID: requestID, submit: true, password: secret}, ""
			}
			clear(secret)
		}
	}
	return sudoPasswordAnswer{}, "expected submit with a valid password or cancel without a password"
}

func validateSudoPasswordAnswer(raw json.RawMessage) string {
	answer, reason := decodeSudoPasswordAnswer(raw)
	clear(answer.password)
	return reason
}

func (s *WSServer) sudoPasswordAnswerSpec(immediate control.ImmediateSubmission) methodSpec {
	return reg(immediate, catalog.OpSessionSudoPasswordResolved, params(validateSudoPasswordAnswer),
		func(w *wsConn, _ *connState, r Responder) handlerFunc {
			return func(_ context.Context, req jsonrpcRequest) {
				if s.sudoPasswordBroker == nil && s.remoteSudoHost == nil {
					_ = r.TryError(req.ID, RPCError{Code: -32601, Message: "Sudo password entry is unavailable"})
					return
				}
				answer, refusal := decodeSudoPasswordAnswer(req.Params)
				if refusal != "" {
					_ = r.TryError(req.ID, RPCError{Code: -32602, Message: refusal})
					return
				}
				defer clear(answer.password)
				handled, err := s.resolveRemoteSudo(w, answer)
				if !handled {
					err = errRemoteSudoUnavailable
					if s.sudoPasswordBroker != nil {
						err = s.sudoPasswordBroker.Resolve(answer.requestID, connectionID(w), answer.submit, answer.password)
					}
				}
				if err != nil {
					message := "Sudo password request is no longer available"
					if errors.Is(err, sudoask.ErrInvalidSecret) {
						message = "Invalid sudo password"
					}
					_ = r.TryError(req.ID, RPCError{Code: -32602, Message: message})
					return
				}
				_ = r.TryResult(req.ID, json.RawMessage(`{}`))
			}
		})
}
