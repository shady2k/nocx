package serverpanel

// The bridge: one connection from the child, the handshake, and the two fixed
// commands the child may ask for.
//
// THE SOCKET IS A NARROW LANE, not a remote shell. A child that sends anything
// but `hello` v2 with the token this launcher minted, or asks for an operation
// outside `services.list`, gets its connection closed: the vocabulary is the
// two `BridgeCommand` values in launcher.go, and nothing from the socket can
// name a program, an argument, a host or an elevation.

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"time"
)

// The wire's own spellings, from davish's docs/panel-bridge.schema.json.
const (
	bridgeOpHello        = "hello"
	bridgeOpList         = "services.list"
	bridgeHelloVersion   = 2
	bridgeStatusOK       = "ok"
	bridgeStatusUnavail  = "unavailable"
	bridgeHandshakeBound = 10 * time.Second
)

type helloRequest struct {
	Op      string `json:"op"`
	Version int    `json:"version"`
	Token   string `json:"token"`
}

type helloReply struct {
	Op      string `json:"op"`
	Version int    `json:"version"`
}

type listRequest struct {
	Op     string `json:"op"`
	Format string `json:"format"`
}

type listReply struct {
	Op     string `json:"op"`
	Status string `json:"status"`
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
}

// serveBridge accepts the ONE connection a frame's child makes.
func (l *Launcher) serveBridge(ctx context.Context, f *frame) {
	conn, err := acceptWithCancel(ctx, f.socket)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()

	reader := bufio.NewReaderSize(io.LimitReader(conn, bridgeFrameCap), 64<<10)
	writer := bufio.NewWriter(conn)

	// The handshake is bounded on its own: a child that connects and says
	// nothing must not hold this goroutine for the life of the panel.
	_ = conn.SetReadDeadline(time.Now().Add(bridgeHandshakeBound))
	var hello helloRequest
	if err := readFrame(reader, &hello); err != nil {
		return
	}
	if hello.Op != bridgeOpHello || hello.Version != bridgeHelloVersion {
		return
	}
	if !f.consumeToken(hello.Token) {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	if err := writeFrame(writer, helloReply{Op: bridgeOpHello, Version: bridgeHelloVersion}); err != nil {
		return
	}

	for {
		if ctx.Err() != nil {
			return
		}
		var req listRequest
		if err := readFrame(reader, &req); err != nil {
			return
		}
		if req.Op != bridgeOpList {
			return
		}
		cmd, ok := commandFor(req.Format)
		if !ok {
			return
		}
		answer := l.runBridgeCommand(ctx, cmd, f)
		if err := writeFrame(writer, replyFor(answer)); err != nil {
			return
		}
	}
}

// commandFor maps the socket's format spelling onto THIS side's fixed command.
// An unknown format closes the connection: the child has asked for something
// this launcher does not have a command for.
func commandFor(format string) (BridgeCommand, bool) {
	switch ListFormat(format) {
	case FormatJSON:
		return commandJSON, true
	case FormatPlain:
		return commandPlain, true
	default:
		return BridgeCommand{}, false
	}
}

// runBridgeCommand executes one fixed command through the session's connection,
// under its own bound. A bridge that cannot answer says `unavailable`, which is
// the child's cue to show its own reason rather than an empty list.
func (l *Launcher) runBridgeCommand(ctx context.Context, cmd BridgeCommand, f *frame) BridgeAnswer {
	opCtx, cancel := context.WithTimeout(ctx, bridgeOpTimeout)
	defer cancel()
	answer, err := f.bridge.Run(opCtx, cmd)
	if err != nil || opCtx.Err() != nil {
		return BridgeAnswer{Unavailable: true}
	}
	return answer
}

func replyFor(answer BridgeAnswer) listReply {
	if answer.Unavailable {
		return listReply{Op: bridgeOpList, Status: bridgeStatusUnavail, Exit: 0, Stdout: ""}
	}
	return listReply{Op: bridgeOpList, Status: bridgeStatusOK, Exit: answer.Exit, Stdout: answer.Stdout}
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

func acceptWithCancel(ctx context.Context, ln net.Listener) (net.Conn, error) {
	type accepted struct {
		conn net.Conn
		err  error
	}
	done := make(chan accepted, 1)
	go func() {
		conn, err := ln.Accept()
		done <- accepted{conn: conn, err: err}
	}()
	select {
	case <-ctx.Done():
		_ = ln.Close()
		return nil, ctx.Err()
	case got := <-done:
		return got.conn, got.err
	}
}

func readFrame(reader *bufio.Reader, into any) error {
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return err
	}
	if len(line) > bridgeFrameCap {
		return errors.New("serverpanel: the bridge frame is over its bound")
	}
	return json.Unmarshal(line, into)
}

func writeFrame(writer *bufio.Writer, frame any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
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
