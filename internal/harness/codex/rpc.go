package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// rpcFrame is one validated JSON-RPC 2.0 frame from app-server. Responses are
// matched only by their validated id and must carry exactly one of result or
// error; notifications and server-initiated requests are told apart by method
// and id presence, never by trying to decode one shape as another.
type rpcFrame struct {
	Kind      rpcKind
	ID        json.RawMessage
	IDKey     string
	IDDisplay string
	Method    string
	Params    json.RawMessage
	Result    json.RawMessage
	Error     json.RawMessage
}

type rpcKind int

const (
	rpcNotification rpcKind = iota
	rpcServerRequest
	rpcResponse
)

func rpcKeyForString(id string) string {
	return "s:" + id
}

func rpcKey(raw json.RawMessage) (string, string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", "", errors.New("missing id")
	}
	switch trimmed[0] {
	case '"':
		var id string
		if err := json.Unmarshal(trimmed, &id); err != nil {
			return "", "", fmt.Errorf("invalid string id: %w", err)
		}
		return rpcKeyForString(id), id, nil
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		var number json.Number
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.UseNumber()
		if err := decoder.Decode(&number); err != nil {
			return "", "", fmt.Errorf("invalid numeric id: %w", err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			return "", "", errors.New("invalid numeric id")
		}
		text := string(trimmed)
		return "n:" + text, text, nil
	default:
		return "", "", errors.New("id must be a string or number")
	}
}

func parseRPCFrame(line []byte) (rpcFrame, error) {
	var raw map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return rpcFrame{}, fmt.Errorf("invalid JSON-RPC frame: %w", err)
	}
	if raw == nil {
		return rpcFrame{}, errors.New("JSON-RPC frame must be an object")
	}
	// Codex app-server 0.180.0 omits the jsonrpc member on every frame it
	// writes, while still using JSON-RPC 2.0 shapes. If a version is present,
	// it must be 2.0; a frame carrying a different one is rejected.
	if versionRaw, ok := raw["jsonrpc"]; ok {
		var version string
		if err := json.Unmarshal(versionRaw, &version); err != nil || version != "2.0" {
			return rpcFrame{}, fmt.Errorf("unsupported JSON-RPC version %s", versionRaw)
		}
	}
	frame := rpcFrame{}
	if methodRaw, hasMethod := raw["method"]; hasMethod {
		if err := json.Unmarshal(methodRaw, &frame.Method); err != nil || frame.Method == "" {
			return rpcFrame{}, errors.New("JSON-RPC method must be a non-empty string")
		}
		if _, has := raw["result"]; has {
			return rpcFrame{}, errors.New("JSON-RPC request must not carry a result")
		}
		if errRaw, has := raw["error"]; has && !isJSONNull(errRaw) {
			return rpcFrame{}, errors.New("JSON-RPC request must not carry an error")
		}
		if paramsRaw, has := raw["params"]; has {
			frame.Params = paramsRaw
		}
		if idRaw, has := raw["id"]; has && !isJSONNull(idRaw) {
			key, display, err := rpcKey(idRaw)
			if err != nil {
				return rpcFrame{}, fmt.Errorf("JSON-RPC request %s: %w", frame.Method, err)
			}
			frame.Kind = rpcServerRequest
			frame.ID = idRaw
			frame.IDKey = key
			frame.IDDisplay = display
			return frame, nil
		}
		frame.Kind = rpcNotification
		return frame, nil
	}
	idRaw, hasID := raw["id"]
	if !hasID {
		return rpcFrame{}, errors.New("JSON-RPC frame has neither method nor id")
	}
	key, display, err := rpcKey(idRaw)
	if err != nil {
		return rpcFrame{}, fmt.Errorf("JSON-RPC response: %w", err)
	}
	resultRaw, hasResult := raw["result"]
	errorRaw, hasError := raw["error"]
	hasError = hasError && !isJSONNull(errorRaw)
	if hasResult && hasError {
		return rpcFrame{}, errors.New("JSON-RPC response carries both result and error")
	}
	if !hasResult && !hasError {
		return rpcFrame{}, errors.New("JSON-RPC response carries neither result nor error")
	}
	if hasError {
		var shape struct {
			Code    *int    `json:"code"`
			Message *string `json:"message"`
		}
		if err = json.Unmarshal(errorRaw, &shape); err != nil || shape.Code == nil || shape.Message == nil {
			return rpcFrame{}, errors.New("JSON-RPC error must be an object with code and message")
		}
	}
	frame.Kind = rpcResponse
	frame.ID = idRaw
	frame.IDKey = key
	frame.IDDisplay = display
	if hasResult {
		frame.Result = resultRaw
	} else {
		frame.Error = errorRaw
	}
	return frame, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// rpcErrorText extracts the human-readable error from a validated response.
func rpcErrorText(raw json.RawMessage) string {
	var shape struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return strings.TrimSpace(string(raw))
	}
	if shape.Message != "" {
		return shape.Message
	}
	return fmt.Sprintf("JSON-RPC error %d", shape.Code)
}

func marshalRPC(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func rpcRequest(id, method string, params any) ([]byte, error) {
	frame := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		frame["params"] = params
	}
	return marshalRPC(frame)
}

func rpcResult(id json.RawMessage, result any) ([]byte, error) {
	return marshalRPC(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func rpcError(id json.RawMessage, code int, message string) ([]byte, error) {
	return marshalRPC(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message},
	})
}

// rpcPeer is the readiness side's single request/response connection. Every
// frame goes through send, and every answer is read through the same parser
// and id correlation the session codec uses.
type rpcPeer struct {
	stdin   io.Writer
	scanner *bufio.Scanner
	serial  int
	pending map[string]bool
}

func newRPCPeer(stdin io.Writer, scanner *bufio.Scanner) *rpcPeer {
	return &rpcPeer{stdin: stdin, scanner: scanner, pending: make(map[string]bool)}
}

func (p *rpcPeer) send(raw []byte) error {
	if _, err := p.stdin.Write(raw); err != nil {
		return err
	}
	return nil
}

func (p *rpcPeer) request(method string, params any) (string, string, error) {
	p.serial++
	id := fmt.Sprintf("nocx-probe-%d", p.serial)
	raw, err := rpcRequest(id, method, params)
	if err != nil {
		return "", "", err
	}
	key := rpcKeyForString(id)
	p.pending[key] = true
	if err = p.send(raw); err != nil {
		delete(p.pending, key)
		return "", "", err
	}
	return key, id, nil
}

func (p *rpcPeer) notify(method string) error {
	raw, err := marshalRPC(map[string]any{"jsonrpc": "2.0", "method": method})
	if err != nil {
		return err
	}
	return p.send(raw)
}

func (p *rpcPeer) waitResponse(wantKey, wantID string, stderr func() string) (json.RawMessage, error) {
	for p.scanner.Scan() {
		line := bytes.TrimSpace(p.scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		frame, err := parseRPCFrame(line)
		if err != nil {
			return nil, err
		}
		switch frame.Kind {
		case rpcNotification:
			continue
		case rpcServerRequest:
			reply, replyErr := rpcError(frame.ID, -32601, "nocx readiness refuses server requests")
			if replyErr != nil {
				return nil, replyErr
			}
			if err := p.send(reply); err != nil {
				return nil, err
			}
		case rpcResponse:
			if !p.pending[frame.IDKey] {
				return nil, fmt.Errorf("codex sent a response for unknown id %q", frame.IDDisplay)
			}
			if frame.IDKey != wantKey {
				return nil, fmt.Errorf("codex answered %q while %q was outstanding", frame.IDDisplay, wantID)
			}
			delete(p.pending, frame.IDKey)
			if len(frame.Error) > 0 {
				return nil, fmt.Errorf("codex %s failed: %s", wantID, rpcErrorText(frame.Error))
			}
			return frame.Result, nil
		}
	}
	if err := p.scanner.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("codex app-server ended before answering %s: %.300s", wantID, stderr())
}
