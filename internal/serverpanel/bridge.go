package serverpanel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"time"
	"unicode/utf8"
)

// The wire's own spellings, from davish's docs/panel-bridge.schema.json.
const (
	bridgeOpHello        = "hello"
	bridgeOpList         = "systemd.list-units"
	bridgeVersion        = "davish-panel-v3"
	bridgeHandshakeBound = 10 * time.Second
)

var errBridgeVersion = errors.New("serverpanel: incompatible davish panel protocol")

type helloRequest struct {
	Op      string          `json:"op"`
	Version json.RawMessage `json:"version"`
	Token   string          `json:"token"`
}

type helloReply struct {
	Op      string `json:"op"`
	Version string `json:"version"`
}

type listRequest struct {
	Op     string     `json:"op"`
	Format ListFormat `json:"format"`
}

type listResult struct {
	Op     string `json:"op"`
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

type listError struct {
	Op    string  `json:"op"`
	Error Failure `json:"error"`
}

// serveBridge accepts one authenticated child. Reading the socket while a
// command runs lets a departing child cancel the work immediately.
func (l *Launcher) serveBridge(ctx context.Context, f *frame, ready chan<- error) {
	defer close(ready)
	stopAccept := context.AfterFunc(ctx, func() { _ = f.socket.Close() })
	conn, err := f.socket.Accept()
	stopAccept()
	_ = f.socket.Close()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()

	scan := bufio.NewScanner(conn)
	scan.Buffer(make([]byte, 4096), bridgeFrameCap)
	scan.Split(bridgeLine)
	writer := bufio.NewWriter(conn)
	err = authenticateBridge(conn, scan, writer, f)
	ready <- err
	if err != nil {
		return
	}

	requests := make(chan listRequest, 1)
	go readRequests(ctx, cancel, scan, requests)
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-requests:
			if ctx.Err() != nil {
				return
			}
			answer := runBridgeCommand(ctx, f.bridge, req.Format)
			_ = conn.SetWriteDeadline(time.Now().Add(bridgeHandshakeBound))
			if err := writeFrame(writer, replyFor(answer)); err != nil {
				return
			}
		}
	}
}

func authenticateBridge(conn net.Conn, scan *bufio.Scanner, writer *bufio.Writer, f *frame) error {
	_ = conn.SetDeadline(time.Now().Add(bridgeHandshakeBound))
	var hello helloRequest
	if !scan.Scan() || !decodeFrame(scan.Bytes(), &hello, "op", "version", "token") ||
		hello.Op != bridgeOpHello || !f.consumeToken(hello.Token) {
		return errors.New("serverpanel: the child did not authenticate with " + bridgeVersion)
	}
	// A v2 child used a number. Recognize its version only to report the
	// incompatibility. Malformed hellos still fail authentication.
	var version string
	if err := json.Unmarshal(hello.Version, &version); err != nil {
		if bytes.Equal(hello.Version, []byte("2")) {
			return errBridgeVersion
		}
		return err
	}
	if version != bridgeVersion {
		return errBridgeVersion
	}
	if err := writeFrame(writer, helloReply{Op: bridgeOpHello, Version: bridgeVersion}); err != nil {
		return err
	}
	return conn.SetDeadline(time.Time{})
}

func readRequests(ctx context.Context, cancel context.CancelFunc, scan *bufio.Scanner, requests chan<- listRequest) {
	defer cancel()
	for scan.Scan() {
		var req listRequest
		if !decodeFrame(scan.Bytes(), &req, "op", "format") || req.Op != bridgeOpList ||
			(req.Format != FormatJSON && req.Format != FormatPlain) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case requests <- req:
		default:
			return
		}
	}
}

func runBridgeCommand(ctx context.Context, bridge Bridge, format ListFormat) BridgeAnswer {
	timeout := bridgeJSONTimeout
	if format == FormatPlain {
		timeout = bridgePlainTimeout
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	answer := bridge.ListUnits(opCtx, format)
	switch opCtx.Err() {
	case context.Canceled:
		return BridgeAnswer{Failure: FailureCancelled}
	case context.DeadlineExceeded:
		return BridgeAnswer{Failure: FailureDeadline}
	}
	return answer
}

func replyFor(answer BridgeAnswer) any {
	switch answer.Failure {
	case FailureCancelled, FailureDeadline, FailureDisconnected, FailureDenied, FailureUnsupported, FailureTruncated, FailureFailed:
		return listError{Op: bridgeOpList, Error: answer.Failure}
	case "":
		if answer.Exit >= 0 && answer.Exit <= 255 {
			return listResult{Op: bridgeOpList, Exit: answer.Exit, Stdout: answer.Stdout, Stderr: answer.Stderr}
		}
	}
	return listError{Op: bridgeOpList, Error: FailureFailed}
}

// consumeToken verifies AND spends the token. One handshake per frame: a second
// connection presenting the same token is a replay, and this answers it with a
// closed connection.
func (f *frame) consumeToken(candidate string) bool {
	var presented [32]byte
	decoded, err := hexDecode(candidate)
	if err != nil {
		return false
	}
	copy(presented[:], decoded)
	var expected [32]byte
	raw, err := hexDecode(f.token)
	if err != nil {
		return false
	}
	copy(expected[:], raw)
	if subtle.ConstantTimeCompare(presented[:], expected[:]) != 1 {
		return false
	}
	f.token = ""
	return true
}

// retireLocked ends one frame: its context, its child, its socket and its
// directory. Called with the launcher's lock held; the caller owns the frame's
// removal from the map.
func (l *Launcher) retireLocked(f *frame) {
	if f == nil {
		return
	}
	if f.cancel != nil {
		f.cancel()
	}
	if f.proc != nil {
		_ = f.proc.Kill()
	}
	if f.socket != nil {
		_ = f.socket.Close()
	}
	if f.dir != "" {
		_ = os.RemoveAll(f.dir)
	}
}

// Scan only newline-delimited frames. Scanner bounds the allocation, including
// for a peer that sends data without a newline.
func bridgeLine(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) != 0 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return 0, nil, nil
}

// Go's decoder alone accepts duplicate and case-insensitive keys. Require the
// exact object shape declared by the bridge schema before decoding the DTO.
func decodeFrame(frame []byte, into any, keys ...string) bool {
	if !utf8.Valid(frame) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(frame))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, len(keys))
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !slices.Contains(keys, key) {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if decoder.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return false
		}
	}
	return len(seen) == len(keys) && json.Unmarshal(frame, into) == nil
}

func writeFrame(writer *bufio.Writer, frame any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(payload) >= bridgeFrameCap {
		payload, err = json.Marshal(listError{Op: bridgeOpList, Error: FailureTruncated})
		if err != nil {
			return err
		}
	}
	if _, err := writer.Write(append(payload, '\n')); err != nil {
		return err
	}
	return writer.Flush()
}

// execSpawner is the product's spawner: the child is this process's child, its
// stdout is a pipe only this launcher reads, and its death is this frame's end.
func execSpawner(ctx context.Context, argv []string, env []string) (Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("serverpanel: no child to start")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 — argv is this package's own, never caller text
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// The child's stderr is the launcher's log, not the frame's output: the one
	// line this side reads is stdout and only stdout.
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd, stdout: stdout}, nil
}

type execProcess struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
}

func (p *execProcess) Stdout() io.ReadCloser { return p.stdout }

func (p *execProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	err := p.cmd.Process.Kill()
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

func (p *execProcess) Wait() error { return p.cmd.Wait() }
