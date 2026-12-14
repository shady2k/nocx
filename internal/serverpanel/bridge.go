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
	bridgeVersion        = "davish-panel-v7"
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
	Op   string          `json:"op"`
	ID   uint32          `json:"id"`
	Args json.RawMessage `json:"args"`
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
	defer f.uploads.stop(0)
	defer l.dropPreparedDownload(f, 0)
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

	requests := bridgeRequests{pending: make(map[uint32]*pendingBridgeRequest)}
	send := func(reply any) bool {
		requests.write.Lock()
		defer requests.write.Unlock()
		if ctx.Err() != nil || bindingEnded(f.sessionDone, f.bridge.Done()) {
			return false
		}
		_ = conn.SetWriteDeadline(time.Now().Add(bridgeHandshakeBound))
		if writeFrame(writer, reply) != nil {
			cancel()
			return false
		}
		return true
	}
	for scan.Scan() {
		op, id, run, ok := l.decodeBridgeRequest(scan.Bytes(), f, send)
		if !ok || ctx.Err() != nil || bindingEnded(f.sessionDone, f.bridge.Done()) {
			return
		}
		switch op {
		case "exec.cancel":
			requests.cancel(id, bridgeOpExec)
		case "file.search.cancel":
			requests.cancel(id, "file.search")
		case "file.remove.cancel":
			requests.cancel(id, "file.remove")
		case "stream.cancel":
			requests.cancel(id, bridgeOpStream)
			f.uploads.stop(id)
			l.dropPreparedDownload(f, id)
		default:
			pending, requestCtx, atLimit := requests.start(ctx, id, op)
			if atLimit {
				var request streamOpen
				refusal := refuseBridgeRequest(op, id, FailureLimitExceeded)
				if op == bridgeOpStream && json.Unmarshal(scan.Bytes(), &request) == nil &&
					(request.Kind == "file.upload" || request.Kind == "file.download") {
					refusal = fileReply{Op: op, ID: id, Error: FailureLimitExceeded}
				}
				if !send(refusal) {
					return
				}
				continue
			}
			if pending == nil {
				return
			}
			go func() {
				defer pending.cancel()
				defer requests.remove(id)
				if ctx.Err() != nil || bindingEnded(f.sessionDone, f.bridge.Done()) {
					return
				}
				reply := run(requestCtx)
				requests.complete(pending)
				send(reply)
			}()
		}
	}
}

const (
	maxBridgeRequests = 16
	maxBridgeStreams  = 4
)

type pendingBridgeRequest struct {
	cancel context.CancelFunc
	op     string
	done   bool
}

type bridgeRequests struct {
	mu      sync.Mutex
	write   sync.Mutex
	pending map[uint32]*pendingBridgeRequest
}

func (r *bridgeRequests) start(ctx context.Context, id uint32, op string) (*pendingBridgeRequest, context.Context, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	limit := maxBridgeRequests
	stream := op == bridgeOpStream
	if stream {
		limit = maxBridgeStreams
	}
	active := 0
	for _, request := range r.pending {
		if (request.op == bridgeOpStream) == stream {
			active++
		}
	}
	if r.pending[id] != nil {
		return nil, nil, false
	}
	if active >= limit {
		return nil, nil, true
	}
	requestCtx, cancel := context.WithCancel(ctx)
	pending := &pendingBridgeRequest{cancel: cancel, op: op}
	r.pending[id] = pending
	return pending, requestCtx, false
}

func refuseBridgeRequest(op string, id uint32, failure Failure) any {
	switch op {
	case bridgeOpExec:
		return execError{Op: op, ID: id, Error: failure}
	case bridgeOpStream:
		return streamEnd{Op: "stream.end", ID: id, Error: failure}
	default:
		return fileReply{Op: op, ID: id, Error: failure}
	}
}

func (r *bridgeRequests) cancel(id uint32, op string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pending := r.pending[id]; pending != nil && pending.op == op && !pending.done {
		pending.cancel()
	}
}

func (r *bridgeRequests) complete(pending *pendingBridgeRequest) {
	r.mu.Lock()
	pending.done = true
	r.mu.Unlock()
}

func (r *bridgeRequests) remove(id uint32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, id)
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

func (l *Launcher) decodeBridgeRequest(raw []byte, f *frame, send func(any) bool) (string, uint32, func(context.Context) any, bool) {
	var head struct {
		Op string `json:"op"`
		ID uint32 `json:"id"`
	}
	if json.Unmarshal(raw, &head) != nil || head.ID == 0 {
		return "", 0, nil, false
	}
	switch head.Op {
	case bridgeOpExec:
		var req execFrame
		if !decodeFrame(raw, &req, "op", "id", "args") {
			return "", 0, nil, false
		}
		return head.Op, head.ID, func(ctx context.Context) any {
			return replyFor(req.ID, runBridgeCommand(ctx, f.bridge, req))
		}, true
	case bridgeOpStream:
		var req streamOpen
		if !decodeFrame(raw, &req, "op", "id", "kind", "args") {
			return "", 0, nil, false
		}
		return head.Op, head.ID, func(ctx context.Context) any {
			switch req.Kind {
			case "file.upload":
				return f.openUpload(ctx, req)
			case "file.download":
				return l.openDownload(ctx, f, req)
			}
			return runStream(ctx, f.bridge, req, send)
		}, true
	case "stream.write", "stream.finish":
		var req fileCall
		if !decodeFrame(raw, &req, "op", "id", "args") {
			return "", 0, nil, false
		}
		return head.Op, head.ID, func(ctx context.Context) any {
			return f.uploadRequest(ctx, req)
		}, true
	case "exec.cancel", "stream.cancel", "file.search.cancel", "file.remove.cancel":
		return head.Op, head.ID, nil, decodeFrame(raw, &head, "op", "id")
	default:
		return decodeFileRequest(raw, f)
	}
}

const (
	maxExecCommand = 64 << 10
	maxExecInput   = 1 << 20
)

func decodeExec(raw json.RawMessage) (ExecRequest, bool) {
	var shape map[string]json.RawMessage
	if json.Unmarshal(raw, &shape) != nil {
		return ExecRequest{}, false
	}
	_, argv := shape["argv"]
	_, line := shape["line"]
	if argv == line {
		return ExecRequest{}, false
	}
	keys := []string{"line"}
	if argv {
		keys[0] = "argv"
	}
	if _, stdin := shape["stdin"]; stdin {
		keys = append(keys, "stdin")
	}
	_, privileged := shape["privilege"]
	if privileged {
		if !argv {
			return ExecRequest{}, false
		}
		keys = append(keys, "privilege")
	}
	var args struct {
		Argv      []*string                `json:"argv"`
		Line      string                   `json:"line"`
		Stdin     []byte                   `json:"stdin"`
		Privilege proto.PanelExecPrivilege `json:"privilege"`
	}
	if !decodeFrame(raw, &args, keys...) || len(args.Stdin) > maxExecInput {
		return ExecRequest{}, false
	}
	request := ExecRequest{Line: args.Line, Stdin: args.Stdin, Privilege: args.Privilege}
	if line {
		return request, len(args.Line) > 0 && len(args.Line) <= maxExecCommand && !strings.ContainsRune(args.Line, 0)
	}
	if len(args.Argv) == 0 || args.Argv[0] == nil || *args.Argv[0] == "" {
		return ExecRequest{}, false
	}
	size := 0
	for _, arg := range args.Argv {
		if arg == nil || strings.ContainsRune(*arg, 0) {
			return ExecRequest{}, false
		}
		size += len(*arg) + 1
		if size > maxExecCommand {
			return ExecRequest{}, false
		}
		request.Argv = append(request.Argv, *arg)
	}
	return request, !privileged || proto.ValidPanelSudoExec(request.Privilege, request.Argv, request.Stdin)
}

func runBridgeCommand(ctx context.Context, bridge Bridge, frame execFrame) BridgeAnswer {
	req, valid := decodeExec(frame.Args)
	if !valid {
		return BridgeAnswer{Failure: FailureUnsupported}
	}
	if ctx.Err() != nil {
		return BridgeAnswer{Failure: FailureCancelled}
	}
	req.RequestID = frame.ID
	return bridge.Exec(ctx, req)
}

func operationFailure(failure Failure) Failure {
	switch failure {
	case "", FailureCancelled, FailureDisconnected, FailureDenied, FailureUnsupported,
		FailureTruncated, FailureFailed, FailureUtilityUnavailable, FailureHelperUnavailable,
		FailureVersionConflict, FailureNotFound, FailureLimitExceeded:
		return failure
	default:
		return FailureFailed
	}
}

func replyFor(id uint32, answer BridgeAnswer) any {
	if failure := operationFailure(answer.Failure); failure != "" {
		return execError{Op: bridgeOpExec, ID: id, Error: failure}
	}
	if answer.Exit < 0 || answer.Exit > 255 {
		return execError{Op: bridgeOpExec, ID: id, Error: FailureFailed}
	}
	return execResult{Op: bridgeOpExec, ID: id, Exit: answer.Exit, Stdout: append([]byte{}, answer.Stdout...), Stderr: append([]byte{}, answer.Stderr...)}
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
		switch result := frame.(type) {
		case execResult:
			payload, err = json.Marshal(execError{Op: bridgeOpExec, ID: result.ID, Error: FailureTruncated})
		case fileReply:
			payload, err = json.Marshal(fileReply{Op: result.Op, ID: result.ID, Error: FailureTruncated})
		default:
			return errors.New("serverpanel: frame exceeds the socket limit")
		}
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
