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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
)

// The wire's own spellings, from davish's docs/panel-bridge.schema.json.
const (
	bridgeOpHello        = "hello"
	bridgeOpExec         = "exec"
	bridgeVersion        = "davish-panel-v4"
	bridgeHandshakeBound = 10 * time.Second
)

var errBridgeVersion = errors.New("serverpanel: incompatible davish panel protocol")

type helloRequest struct {
	Op      string          `json:"op"`
	Version json.RawMessage `json:"version"`
	Token   string          `json:"token"`
}

type helloReply struct {
	Op       string `json:"op"`
	Version  string `json:"version"`
	HostKind string `json:"hostKind"`
}

type execFrame struct {
	Op     string          `json:"op"`
	ID     uint32          `json:"id"`
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
}

type execResult struct {
	Op     string `json:"op"`
	ID     uint32 `json:"id"`
	Exit   int    `json:"exit"`
	Stdout []byte `json:"stdout"`
	Stderr []byte `json:"stderr"`
}

type execError struct {
	Op    string  `json:"op"`
	ID    uint32  `json:"id"`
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

	requests := make(chan execFrame, 16)
	go readRequests(ctx, cancel, scan, requests)
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-requests:
			if ctx.Err() != nil || bridgeRetired(f.bridge) {
				return
			}
			answer := runBridgeCommand(ctx, f.bridge, f.module, req)
			_ = conn.SetWriteDeadline(time.Now().Add(bridgeHandshakeBound))
			if err := writeFrame(writer, replyFor(req.ID, answer)); err != nil {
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
	if err := writeFrame(writer, helloReply{Op: bridgeOpHello, Version: bridgeVersion, HostKind: f.bridge.HostKind()}); err != nil {
		return err
	}
	return conn.SetDeadline(time.Time{})
}

func readRequests(ctx context.Context, cancel context.CancelFunc, scan *bufio.Scanner, requests chan<- execFrame) {
	defer cancel()
	for scan.Scan() {
		var req execFrame
		if !decodeFrame(scan.Bytes(), &req, "op", "id", "action", "args") || req.Op != bridgeOpExec || req.ID == 0 {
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

func decodeExec(req execFrame) (ExecRequest, time.Duration, Failure) {
	switch req.Action {
	case "systemd.list-units":
		var p proto.SystemdListUnitsParams
		if !decodeFrame(req.Args, &p, "format") {
			break
		}
		switch p.Format {
		case "json":
			return ExecRequest{proto.OpSystemdListUnits, p}, bridgeJSONTimeout, ""
		case "plain":
			return ExecRequest{proto.OpSystemdListUnits, p}, bridgePlainTimeout, ""
		}
	case "systemd.status", "systemd.journal":
		var p proto.SystemdUnitParams
		if !decodeFrame(req.Args, &p, "unit") || !proto.ValidSystemdUnit(p.Unit) {
			break
		}
		op := proto.OpSystemdStatus
		if req.Action == "systemd.journal" {
			op = proto.OpSystemdJournal
		}
		return ExecRequest{op, p}, bridgeJSONTimeout, ""
	case "systemd.uptime":
		var p struct{}
		if decodeFrame(req.Args, &p) {
			return ExecRequest{proto.OpSystemdUptime, p}, bridgeJSONTimeout, ""
		}
	case "systemd.act":
		// Mutations require the shared approval pipeline.
		if validSystemdAction(req.Args) {
			return ExecRequest{}, 0, FailureDenied
		}
	case "systemd.remove":
		if validSystemdRemoval(req.Args) {
			return ExecRequest{}, 0, FailureDenied
		}
	}
	return ExecRequest{}, 0, FailureUnsupported
}

func validSystemdAction(args json.RawMessage) bool {
	var p struct {
		Unit   string `json:"unit"`
		Action string `json:"action"`
	}
	return decodeFrame(args, &p, "unit", "action") && proto.ValidSystemdUnit(p.Unit) &&
		(p.Action == "start" || p.Action == "stop" || p.Action == "restart")
}

var systemdTriggerUnit = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.@\\-]*\.(timer|socket|path|service)$`)

func validSystemdRemoval(args json.RawMessage) bool {
	var p struct {
		Unit     string   `json:"unit"`
		Mode     string   `json:"mode"`
		File     string   `json:"file"`
		Triggers []string `json:"triggers"`
	}
	if !decodeFrame(args, &p, "unit", "mode", "file", "triggers") || !proto.ValidSystemdUnit(p.Unit) {
		return false
	}
	if p.Mode != "delete" && p.Mode != "mask" && p.Mode != "reset" {
		return false
	}
	for _, trigger := range p.Triggers {
		if !systemdTriggerUnit.MatchString(trigger) {
			return false
		}
	}
	return true
}

func runBridgeCommand(ctx context.Context, bridge Bridge, module string, frame execFrame) BridgeAnswer {
	if module != ModuleServices {
		return BridgeAnswer{Failure: FailureUnsupported}
	}
	req, timeout, failure := decodeExec(frame)
	if failure != "" {
		return BridgeAnswer{Failure: failure}
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	answer := bridge.Exec(opCtx, req)
	if opCtx.Err() != nil {
		return BridgeAnswer{Failure: FailureCancelled}
	}
	return answer
}

func replyFor(id uint32, answer BridgeAnswer) any {
	switch answer.Failure {
	case FailureCancelled, FailureDisconnected, FailureDenied, FailureUnsupported, FailureTruncated, FailureFailed, FailureUtilityUnavailable:
		return execError{Op: bridgeOpExec, ID: id, Error: answer.Failure}
	case "":
		if answer.Exit >= 0 && answer.Exit <= 255 {
			return execResult{Op: bridgeOpExec, ID: id, Exit: answer.Exit, Stdout: append([]byte{}, answer.Stdout...), Stderr: append([]byte{}, answer.Stderr...)}
		}
	}
	return execError{Op: bridgeOpExec, ID: id, Error: FailureFailed}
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
		result, ok := frame.(execResult)
		if !ok {
			return errors.New("serverpanel: frame exceeds the socket limit")
		}
		payload, err = json.Marshal(execError{Op: bridgeOpExec, ID: result.ID, Error: FailureTruncated})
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
	//
	// AND IT IS READ, not dropped (ALX-3419). It used to be `nil`, which sends a
	// child's stderr to /dev/null: the one process whose own account of a panel
	// that would not draw could be read wrote to nowhere, and a live report of a
	// blank Services tab came with an empty log to explain it.
	output := &componentOutput{ctx: ctx}
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd, stdout: stdout, stderr: output}, nil
}

// Where a child's own diagnostics go: this process's log, one record per line.
//
// THE BOUNDS ARE THE POINT. The child is a separately built component, not our
// code: a loop that writes a line per millisecond would otherwise fill the log
// file until its ceiling evicted the history somebody is reading. Each line is
// cut at 4 KiB and the frame forwards 200 of them; past that the component is
// still running and still writing, and one line says so.
const (
	componentLineCap  = 4 << 10
	componentLinesCap = 200
)

type componentOutput struct {
	ctx context.Context

	mu         sync.Mutex
	pending    []byte
	lines      int
	suppressed bool
}

func (o *componentOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pending = append(o.pending, p...)
	for {
		idx := bytes.IndexByte(o.pending, '\n')
		if idx < 0 {
			break
		}
		line := o.pending[:idx]
		o.pending = o.pending[idx+1:]
		o.record(string(line))
	}
	// A child that writes a very long line with no newline must not grow this
	// buffer without bound either.
	if len(o.pending) > componentLineCap {
		o.record(string(o.pending[:componentLineCap]))
		o.pending = o.pending[:0]
	}
	return len(p), nil
}

// Close flushes a last line that arrived without its newline.
func (o *componentOutput) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.pending) > 0 {
		o.record(string(o.pending))
		o.pending = o.pending[:0]
	}
	return nil
}

func (o *componentOutput) record(line string) {
	line = strings.TrimRight(line, "\r")
	if line == "" {
		return
	}
	if o.suppressed {
		return
	}
	if o.lines >= componentLinesCap {
		o.suppressed = true
		log.From(o.ctx).Info("server panel: the component is still talking and its further output is not logged",
			"lines", o.lines)
		return
	}
	o.lines++
	if len(line) > componentLineCap {
		line = line[:componentLineCap]
	}
	log.From(o.ctx).Info("server panel: component output", "line", line)
}

type execProcess struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	// stderr is the forwarding writer installed on the child, flushed once the
	// child is gone: `os/exec` copies into an io.Writer and never closes it, so
	// a last line printed without its newline would otherwise be lost at exit.
	stderr *componentOutput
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

func (p *execProcess) Wait() error {
	err := p.cmd.Wait()
	if p.stderr != nil {
		_ = p.stderr.Close()
	}
	return err
}
