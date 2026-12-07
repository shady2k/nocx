package client

// Dial and the handshake: launch the helper over the pty-less exec lane,
// write one hello, wait for the sentinel line — a LINE, not a frame (D5) —
// then verify the hello-ok. Every failure is one of the sentinels in
// errors.go; the caller owns the lane and must close it when Dial fails.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
)

// Config is everything Dial needs to bring one helper up on one host.
type Config struct {
	Exec        HelperConn // the pty-less exec lane (internal/ssh)
	Command     string     // absolute path to the installed helper
	ExpectHash  string     // the content hash the installer wrote (D21)
	SentinelTTL time.Duration
	Log         *slog.Logger
	// Reverse is the closed set of ops this coordinator answers when the
	// HELPER asks (reverse.go). Nil is a real configuration and not a
	// missing one: a caller with nothing to offer answers every reverse
	// request with unknown_service, which is what a helper built against a
	// newer generation needs to hear rather than wait forever for.
	Reverse *ReverseRegistry
	// OnConnectionEvent receives an `ssh` connection's observations: the
	// states a pane is told, and the measurements they carry (design §5.6).
	// The SOURCE is the helper instance that produced them (its hello-ok
	// instance id): a connection id is a destination digest and survives a
	// helper replacement, while the sequence in each observation belongs to
	// one supervisor's lifetime. A consumer that keeps sequences must fence on
	// the source or a replacement's first observations look stale.
	//
	// Called synchronously on the client reader goroutine, which must not
	// wait. The callback may only enqueue O(1) work and cancel contexts;
	// it must not perform RPC, close clients, or wait for remote work.
	//
	// Nil is ordinary for a caller that opens no ssh pane and prefers no
	// parsing cost; the frame is decoded only when the callback exists.
	OnConnectionEvent func(sourceInstance string, ev proto.ConnectionStateEvent)
}

// DefaultSentinelTTL is the handshake budget when Config leaves SentinelTTL
// zero. The sentinel is the first bytes the helper writes after accepting
// the hello; a silent peer is refused after this budget, never waited on.
const DefaultSentinelTTL = 5 * time.Second

// Dial brings one helper up: it starts the lane, writes the hello with a
// freshly minted nonce, waits for the sentinel line within SentinelTTL, and
// verifies the hello-ok echo — the nonce it sent and the content hash it
// installed (D5, D21). On success the returned Client owns the connection
// and the read pump is running. On failure the lane is left for the caller
// to close (the app's provider closes it); Dial never leaves a goroutine
// that outlives the lane.
func Dial(ctx context.Context, cfg Config) (*Client, error) {
	return dial(ctx, cfg, proto.Version)
}

func dial(ctx context.Context, cfg Config, protocol string) (*Client, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.SentinelTTL <= 0 {
		cfg.SentinelTTL = DefaultSentinelTTL
	}

	if err := cfg.Exec.Start(cfg.Command); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrExecForbidden, err)
	}

	nonce, err := randomID()
	if err != nil {
		_ = cfg.Exec.Close()
		return nil, fmt.Errorf("helper: nonce: %w", err)
	}

	c := &Client{
		conn:        cfg.Exec,
		cfg:         cfg,
		log:         cfg.Log,
		nonce:       nonce,
		protocol:    protocol,
		pending:     make(map[uint64]chan proto.Response),
		streams:     make(map[uint64]*chunkStream),
		attachments: make(map[[16]byte]*AttachedSession),
		// The screen plane's reassembly state is the connection's, keyed by
		// session and subscriber inside: one connection, one bound, and the
		// bounds' own comments say why per connection is the honest unit.
		screenAssembler: proto.NewScreenAssembler(),
		channels:        make(map[proto.ChannelID]*ChannelStream),
		parkedChannels:  make(map[proto.ChannelID][][]byte),
		parkedEnds:      make(map[proto.ChannelID]parkedEnd),
		forwards:        make(map[proto.ForwardID]*Forward),
		fsWatches:       make(map[string]fsHandler),
		parkedForwards:  make(map[proto.ForwardID][]proto.ForwardedTCPIPEvent),
		done:            make(chan struct{}),
		closed:          make(chan struct{}),
		hsCh:            make(chan error, 1),
	}
	// The reverse handlers' lifetime (reverse.go): the CONNECTION's, not the
	// handshake's. Dial's own ctx governs bringing the helper up and is
	// deliberately not the parent — the client outlives it by design.
	base := nocxlog.WithLogger(context.Background(), nocxlog.NewSlogAdapter(cfg.Log))
	c.reverseCtx, c.cancelReverse = context.WithCancel(base)

	hello := proto.Hello{Version: protocol, Nonce: nonce, Corr: randomCorr()}
	raw, err := json.Marshal(hello)
	if err != nil {
		_ = cfg.Exec.Close()
		return nil, fmt.Errorf("helper: hello: %w", err)
	}
	frame := proto.EncodeFrame(proto.TypeHello, 0, 0, raw)

	// The hello write sits inside the handshake budget: a peer that accepts
	// the exec but never reads stdin must time out, not hang Dial. The write
	// goroutine unblocks when the caller closes the lane on failure.
	writeCh := make(chan error, 1)
	go func() {
		_, err := c.conn.Stdin().Write(frame)
		writeCh <- err
	}()

	c.decoder = proto.NewDecoder(func(ty proto.FrameType, seq, ack uint32, payload []byte) {
		c.onFrame(ty, payload)
	}, func(n int) {
		c.log.Warn("decoder resync", "garbage", n)
	})

	// The exit-status watcher feeds the pump's classification of a peer
	// that ended before the sentinel (D5's exit 42 is the one pre-sentinel
	// exit our helper ever takes).
	c.waitCh = make(chan waitResult, 1)
	go func() {
		code, err := c.conn.Wait()
		c.waitCh <- waitResult{code: code, err: err}
	}()

	// The transport-loss watcher: the lane's connection died under us. This
	// is the deterministic answer when a handshake failure races the loss.
	//
	// IT ALSO ENDS WHEN THIS SIDE ENDS THE CLIENT, and that arm is not
	// tidiness: conn.Done reports a loss that is not ours and never fires for
	// our own Close (SocketConn's Done says so in as many words), so a watcher
	// that watched only the lane stayed parked after every client the
	// coordinator closed — one goroutine per pane close, per helper retirement,
	// per shutdown, for the life of the process.
	go func() {
		select {
		case <-c.conn.Done():
			c.lose(c.conn.LostErr())
		case <-c.closed:
		}
	}()

	// The pump scans for the sentinel, then feeds the decoder. It delivers
	// the handshake outcome on hsCh exactly once, and otherwise runs until
	// the stream ends.
	go c.pump()

	// A Dial that fails leaves the lane to its caller, so the loss watcher
	// above must not outlive it either: the caller closes the lane, and a
	// SocketConn's Done does not fire for that, which is the same reason the
	// watcher watches this side's Close.
	dialled := false
	defer func() {
		if !dialled {
			c.stopLossWatch()
		}
	}()

	deadline := time.NewTimer(cfg.SentinelTTL)
	defer deadline.Stop()
	select {
	case <-c.conn.Done():
		<-c.done
		return nil, fmt.Errorf("%w: %v", ErrLost, c.lostErr)
	case err := <-writeCh:
		if err != nil {
			return nil, fmt.Errorf("helper: write hello: %w", err)
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-deadline.C:
		return nil, ErrSentinelTimeout
	}

	select {
	case <-c.conn.Done():
		<-c.done
		return nil, fmt.Errorf("%w: %v", ErrLost, c.lostErr)
	case err := <-c.hsCh:
		if err != nil {
			return nil, err
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-deadline.C:
		return nil, ErrSentinelTimeout
	}
	dialled = true
	return c, nil
}

// sentinel is the line the helper writes to stdout only after accepting the
// hello (D5): "nocx-helper <version> ready". Its appearance is the claim
// "our helper started", and nothing else claims it. It is a line, not a
// frame, so the handshake scans bytes for it before any framing begins.
func (c *Client) sentinel() string {
	return "nocx-helper " + c.protocol + " ready\n"
}

// waitResult is the lane's exit status: the process's own code, or the
// error Wait returned when the process did not exit cleanly.
type waitResult struct {
	code int
	err  error
}

// pump reads the wire until the stream ends. Before the sentinel is seen it
// scans for the sentinel line and buffers everything (a peer that dies
// without it is classified by what it printed and its exit status); after
// the sentinel it hands every byte to the decoder, including the bytes that
// arrived in the same read as the sentinel — the leftover-bytes trap — so a
// hello-ok that arrived early is never lost.
func (c *Client) pump() {
	scan := &bytes.Buffer{}
	handshaken := false
	buf := make([]byte, 32*1024)
	for {
		n, err := c.conn.Stdout().Read(buf)
		if n > 0 {
			if !handshaken {
				scan.Write(buf[:n])
				idx := bytes.Index(scan.Bytes(), []byte(c.sentinel()))
				if idx >= 0 {
					handshaken = true
					leftover := append([]byte(nil), scan.Bytes()[idx+len(c.sentinel()):]...)
					scan.Reset()
					if ferr := c.decoder.Feed(leftover); ferr != nil {
						c.handshakeDone(fmt.Errorf("helper: handshake feed: %w", ferr))
						return
					}
				}
				continue
			}
			if ferr := c.decoder.Feed(buf[:n]); ferr != nil {
				c.lose(fmt.Errorf("helper: feed: %w", ferr))
				return
			}
		}
		if err != nil {
			if !handshaken {
				// The peer ended before the sentinel: classify by its exit
				// status. EOF implies the process ended, and the channel
				// close that ended our read is what unblocks Wait.
				r := <-c.waitCh
				if r.err != nil {
					// The lane ended with no exit status at all: nothing said
					// how it ended, which is what a transport that went looks
					// like. Classified as loss rather than as "not our helper"
					// — and it is the SAME answer the other producer reaches
					// (the lane's Done, which the select above watches), so a
					// caller cannot get one of two sentences depending on
					// which of them fired first.
					c.handshakeDone(fmt.Errorf("%w: %v", ErrLost, r.err))
					return
				}
				if r.code == exitVersionMismatch {
					c.handshakeDone(ErrVersionMismatch)
					return
				}
				if r.code == exitNoEndpoint {
					// The bridge ran, reached the host and found no helper
					// serving that generation. It is a fact about the HOST,
					// not about the binary or the protocol, so it must not be
					// reported as "not our helper": the recovery is a helper
					// starting, and nothing about the install is wrong.
					c.handshakeDone(ErrHelperNotServing)
					return
				}
				msg := ""
				if seen := scan.Bytes(); len(seen) > 0 {
					msg = fmt.Sprintf(": saw %q", truncate(string(seen)))
				}
				c.handshakeDone(fmt.Errorf("%w%s", ErrNotOurHelper, msg))
				return
			}
			// After the handshake, a stream that ends is the helper going
			// away: everything in flight is lost, never refused.
			c.lose(fmt.Errorf("helper: stream ended"))
			return
		}
	}
}

// handshakeDone delivers the handshake outcome once; the pump and the
// hello-ok verifier both report through it, and neither may block on it.
func (c *Client) handshakeDone(err error) {
	select {
	case c.hsCh <- err:
	default:
	}
}

// verifyHelloOK checks the hello-ok echo: the nonce we sent (D5) and the
// content hash we installed (D21). The instance id is recorded and unused
// (D15 reserves it for a later reattach).
func (c *Client) verifyHelloOK(payload []byte) {
	var ok proto.HelloOK
	if err := json.Unmarshal(payload, &ok); err != nil {
		c.handshakeDone(fmt.Errorf("%w: malformed hello-ok: %v", ErrNotOurHelper, err))
		return
	}
	if ok.Nonce != c.nonce {
		c.handshakeDone(fmt.Errorf("%w: nonce mismatch", ErrNotOurHelper))
		return
	}
	if ok.Version != c.protocol {
		c.handshakeDone(ErrVersionMismatch)
		return
	}
	if ok.ContentHash != c.cfg.ExpectHash {
		c.handshakeDone(fmt.Errorf("%w: content hash %q, want %q", ErrHashMismatch, ok.ContentHash, c.cfg.ExpectHash))
		return
	}
	c.instanceID = ok.InstanceID
	c.handshakeDone(nil)
}

// truncate bounds a refusal's "what was seen" to something a log line can
// carry; the full prefix of what a hostile peer printed is not a document.
func truncate(s string) string {
	const max = 512
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func randomCorr() string {
	id, err := randomID()
	if err != nil {
		return ""
	}
	return id
}
