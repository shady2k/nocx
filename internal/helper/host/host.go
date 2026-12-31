// Package host is the remote-helper's serving half: it reads one TypeHello
// over the wire, and on a version match writes the sentinel line and a
// TypeHelloOK echo, then serves requests until stdin reaches EOF. It hosts
// a closed set of named operations grouped into services (D2); registering
// a service is the whole extension point.
//
// stdout is the wire and nothing else (D22). Every diagnostic goes to the
// logger the host was constructed with — the caller builds it over stderr —
// so one stray write to stdout corrupts a frame and surfaces far away.
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
)

// ExitVersionMismatch is the exit code a helper LAUNCHED DIRECTLY over the
// exec lane takes on a hello carrying the wrong protocol version, having
// written nothing to stdout first (D5). It is the value the coordinator's
// client classifies, and it is stated here because it is a wire constant.
//
// No shipped path takes it any more, and that is not an oversight: a helper
// serving its endpoint holds somebody's running shell, so one caller speaking
// the wrong version at it ends that CONNECTION and nothing else. The version
// cannot arrive unnoticed either way — the endpoint's socket is named for the
// protocol version, so a coordinator only ever dials a helper that speaks its
// own (internal/helper/endpoint).
const ExitVersionMismatch = 42

// ErrVersionMismatch reports a hello whose Version disagrees with
// proto.Version. The connection ends on it; the helper does not.
var ErrVersionMismatch = errors.New("host: helper version mismatch")

// Host serves one helper connection: hello, sentinel, then requests until
// the input stream ends. It is safe for use by one goroutine per request,
// plus the goroutine running Serve.
type Host struct {
	in          io.Reader
	out         io.Writer
	contentHash string
	instanceID  string
	log         *slog.Logger

	// mu guards out, services, requests, streamSeq, and the reverse-request
	// table below. One mutex is enough: the critical sections are tiny, and
	// the writer mutex is what keeps concurrent responses from interleaving
	// mid-frame.
	mu            sync.Mutex
	screenScratch []byte // exclusive to the writer under mu
	services      []Service
	requests      map[uint64]*pendingRequest

	// reverse holds the answers this host is waiting for: the requests IT sent
	// to the coordinator (Ask, reverse.go), keyed by the ids it minted. It is
	// the mirror of requests, which holds the cancels the CALLER may send for
	// the requests this host is serving.
	reverse       map[uint64]chan proto.Response
	reverseSeq    uint64
	reverseClosed bool

	// panelWorked records that this connection has asked for work no spawn
	// explains — a `git` or `fs` request, which is what a pane's panel does on
	// the connection its tab holds. It is the connection's own answer to the
	// daemon's connected-idle bound (nocx-oalo1.12.5), read at its release.
	panelWorked bool

	// streamSeq mints the stream ids chunked responses are keyed by (D14):
	// the sentinel and its chunks may interleave with other responses, and
	// the stream id is what routes them.
	streamSeq uint64

	// inflight counts the request goroutines `frame` dispatched. D13 opens
	// the interval — a handler runs while the read loop moves on — and this
	// is what closes it: Serve does not return while one is still running.
	// Not guarded by mu: Add happens on the read loop before the goroutine
	// starts, which is the ordering sync.WaitGroup requires.
	inflight sync.WaitGroup
}

// pendingRequest is the per-request state a TypeCancel reaches: the
// request's own stop function plus the service and op it is serving, which
// is what lets a cancel decide whether the operation refuses cancellation
// (D11) — and the arbitration of the one question the answer's fate turns on.
//
// THE ANSWER'S FATE IS ONE DECISION (nocx-ouru5.1.5, review round 2). The
// request's goroutine writes the answer, the read loop applies a TypeCancel,
// and both run at once: "the caller withdrew" and "an answer went out" must not
// be able to disagree, or a service ends what somebody else was just given. So
// they are decided under this mutex, at the instant before the frame is
// written: a withdrawal that arrives first wins and the answer is reported as
// one nobody was waiting for; a withdrawal that arrives after the answer is
// underway has lost, because the caller may be holding what it carries.
//
// A pointer, not a value: the two arbiters are different goroutines and the
// map is copied out from under them.
type pendingRequest struct {
	stop    context.CancelFunc
	service string
	op      string

	mu        sync.Mutex
	answered  bool
	withdrawn bool
}

// withdraw records that the caller gave up, and answers whether it was still
// time to. false means the answer was already being written: the caller may
// hold what it carries, so the request must not be treated as abandoned.
func (r *pendingRequest) withdraw() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answered {
		return false
	}
	r.withdrawn = true
	return true
}

// answerWriting closes the interval: from here an answer is on its way out, so
// no withdrawal can still win. It answers what the delivery was, for the hook
// that runs after the write.
func (r *pendingRequest) answerWriting() AnswerDelivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	delivery := AnswerDelivery{Withdrawn: r.withdrawn}
	r.answered = true
	return delivery
}

// New builds a host over in and out. out is the wire: sentinel line, then
// frames, nothing else. The logger is the only place diagnostics go.
func New(in io.Reader, out io.Writer, contentHash, instanceID string, log *slog.Logger) *Host {
	return &Host{
		in:          in,
		out:         out,
		contentHash: contentHash,
		instanceID:  instanceID,
		requests:    make(map[uint64]*pendingRequest),
		log:         log,
	}
}

// Register adds a service to the host. D3 is enforced here, not just audited:
// every op of the service must declare its params type, and an op whose params
// carry a free-form string list is refused at registration — a rule the
// registration path cannot get past is stronger than a rule a test must
// remember to check.
//
// The name `session` was RESERVED here until nocx-k6p18.3 and this call
// panicked on it (D15). That reservation is now cashed in by
// internal/helper/session, and what survives it is the reason it existed: one
// owner per name. A duplicate registration is refused, whatever the name,
// because serviceByName answers with the first match — so a second service
// under one name is not a conflict anybody would see, it is a service that
// silently never runs.
func (h *Host) Register(s Service) {
	for _, existing := range h.Services() {
		if existing.Name() == s.Name() {
			panic(fmt.Sprintf("host: a service named %q is already registered", s.Name()))
		}
	}
	for _, op := range s.Ops() {
		schema := s.ParamsSchema(op)
		if schema == nil {
			panic(fmt.Sprintf("host: %s.%s declares no params schema", s.Name(), op))
		}
		for _, field := range schema.Fields() {
			// ADR-9k5c1863 grants exactly this operation's argv field.
			if field.IsFreeFormStringList() &&
				!(s.Name() == proto.ServicePanel && op == proto.OpPanelExec && field.Name == "Argv") {
				panic(fmt.Sprintf("host: %s.%s takes %q: no operation may accept argv (D3)", s.Name(), op, field.Name))
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.services = append(h.services, s)
}

// Services returns the registered services. The dispatcher finds a service
// by name through this accessor — there is no second lookup table beside
// it — and the D3 audit walks the same list.
func (h *Host) Services() []Service {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Service(nil), h.services...)
}

// Serve runs the connection: it reads one TypeHello, refuses a version
// mismatch without writing a byte, otherwise writes the sentinel line and a
// TypeHelloOK echo, then serves frames until the input reaches EOF, at which
// point it returns nil.
func (h *Host) Serve(ctx context.Context) error {
	// A returning Serve means the connection is over, and cmd/nocx-helper's
	// main exits on it — so it must also mean no handler is still working.
	// Otherwise a transport that dies mid-mutation takes the process down
	// with the git it spawned still writing into .git, which is the
	// half-written repository D12 exists to prevent (nocx-t76b9). A mutation
	// is never cancelled (D11), so this waits for it rather than bounding it.
	//
	// Waiting for EVERYTHING would be the wrong end of the same stick: a read
	// still in flight when the transport dies has nobody left to answer, and
	// would hold the process open for as long as it felt like running. So the
	// cancellable half is abandoned first and only the refusing half is
	// waited for. Deferred in this order because defers run last-first.
	defer h.notifyConnectionClosed()
	defer h.inflight.Wait()
	defer h.abandonCancellable()

	var helloErr error
	helloDone := false
	dec := proto.NewDecoder(func(ty proto.FrameType, seq, ack uint32, payload []byte) {
		if !helloDone {
			helloDone = true
			helloErr = h.hello(ty, payload)
			return
		}
		h.frame(ctx, ty, payload)
	}, func(n int) {
		h.log.Warn("decoder resync", "garbage", n)
	})

	buf := make([]byte, 32*1024)
	for {
		n, err := h.in.Read(buf)
		if n > 0 {
			if ferr := dec.Feed(buf[:n]); ferr != nil {
				return ferr
			}
			if helloErr != nil {
				return helloErr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// PanelWorked answers whether this connection has asked for panel work: a
// request that named the git, fs or ports service. The session service asks
// this when the connection is released, so the connection's own errand decides
// whether the connected-idle bound is armed again (nocx-oalo1.12.5).
func (h *Host) PanelWorked() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.panelWorked
}

// notePanelWork records the first panel request on this connection and tells
// every registered service that asked to hear it. It is called from the read
// loop's per-request goroutine, before the service is resolved, because the
// fact is about the client's ERRAND and not about this build's composition: a
// generation put together without `git` must not retire the panel client that
// came to use it as though it had asked for nothing.
//
// `ports` is on the list beside `git` and `fs` (nocx-oalo1.13.2): a Ports panel
// on an ssh tab asks it for the host the connection is already serving, which
// is exactly the panel errand the bound exists to wait for — a client that
// samples ports and then opens its panels would otherwise be retired between
// the two. It is a member of the closed set of PANEL service names, not a
// prefix rule: a service that is not a panel surface must not silently inherit
// the exemption.
func (h *Host) notePanelWork(service string) {
	if service != proto.ServiceGit && service != proto.ServiceFS && service != proto.ServicePorts {
		return
	}
	h.mu.Lock()
	first := !h.panelWorked
	h.panelWorked = true
	var observers []PanelWork
	if first {
		for _, s := range h.services {
			if observer, ok := s.(PanelWork); ok {
				observers = append(observers, observer)
			}
		}
	}
	h.mu.Unlock()
	for _, observer := range observers {
		observer.ConnectionPanelWork(h)
	}
}

func (h *Host) notifyConnectionClosed() {
	h.mu.Lock()
	services := append([]Service(nil), h.services...)
	h.mu.Unlock()
	for _, service := range services {
		if observer, ok := service.(ConnectionObserver); ok {
			observer.ConnectionClosed(h)
		}
	}
}

// hello handles the first frame of the connection. A mismatch must write
// nothing to stdout (D5): the sentinel is only written after the version
// check passes.
func (h *Host) hello(ty proto.FrameType, payload []byte) error {
	if ty != proto.TypeHello {
		return fmt.Errorf("host: first frame is type %d, want %d", ty, proto.TypeHello)
	}
	var hello proto.Hello
	if err := json.Unmarshal(payload, &hello); err != nil {
		return fmt.Errorf("host: malformed hello: %w", err)
	}
	if hello.Version != proto.Version {
		return fmt.Errorf("host: version %q, want %q: %w", hello.Version, proto.Version, ErrVersionMismatch)
	}
	h.mu.Lock()
	_, err := fmt.Fprintf(h.out, "nocx-helper %s ready\n", proto.Version)
	h.mu.Unlock()
	if err != nil {
		return fmt.Errorf("host: sentinel: %w", err)
	}
	ok := proto.HelloOK{Version: proto.Version, Nonce: hello.Nonce, ContentHash: h.contentHash, InstanceID: h.instanceID}
	raw, err := json.Marshal(ok)
	if err != nil {
		return fmt.Errorf("host: helloOK: %w", err)
	}
	_ = h.writeFrame(proto.TypeHelloOK, raw)
	return nil
}

// frame handles every frame after the hello.
func (h *Host) frame(ctx context.Context, ty proto.FrameType, payload []byte) {
	switch ty {
	case proto.TypeRequest:
		var req proto.Request
		if err := json.Unmarshal(payload, &req); err != nil {
			h.log.Warn("malformed request", "err", err)
			return
		}
		// The per-request context is registered HERE, on the read loop,
		// before the goroutine exists (nocx-2v80t.3.31): frames are read in
		// order, so a TypeCancel that follows this request always finds it,
		// however late the scheduler runs the handler. Registered inside the
		// goroutine, a cancel read first found nothing, and the handler ran
		// later with a live context after its caller had given up.
		reqCtx, stop := context.WithCancel(WithConnection(ctx, h))
		entry := &pendingRequest{stop: stop, service: req.Service, op: req.Op}
		h.mu.Lock()
		h.requests[req.ID] = entry
		h.mu.Unlock()
		h.inflight.Add(1)
		go func() {
			defer h.inflight.Done()
			h.request(reqCtx, entry, req)
		}()
	case proto.TypeResponse:
		// An answer to a request THIS helper sent (Ask, reverse.go). Until the
		// ssh service there was no such request, so this frame had no handler
		// and fell to the default branch — logged as unexpected and dropped,
		// which for a reverse request would have been a hang.
		h.reverseResponse(payload)
	case proto.TypeCancel:
		h.cancel(payload)
	case proto.TypeSessionData:
		h.sessionData(ctx, payload)
	case proto.TypeLifecycleData:
		h.lifecycleData(ctx, payload)
	case proto.TypeChannelData:
		h.channelData(ctx, payload)
	case proto.TypeScreenFrame:
		h.screenData(ctx, payload)
	case proto.TypeSessionEffect:
		h.effectData(payload)
	case proto.TypeOutputRows:
		h.rowsData(ctx, payload)
	case proto.TypeIntervalEnd:
		h.intervalEndData(ctx, payload)
	case proto.TypeClearBoundary:
		h.clearBoundaryData(ctx, payload)
	default:
		h.log.Warn("unexpected frame", "type", ty)
	}
}

// sessionData handles an inbound data-plane frame: it is routed to the session
// service when this generation has one, and DROPPED when it does not.
//
// The drop path is not a leftover. Generations are immutable and coexist for
// months, and a build serving only the git service — which is every build
// before nocx-k6p18.3, and any later one composed without the session service
// — will still be sent these frames by a newer coordinator. An unknown type
// byte is garbage to the decoder, which then resyncs forward one byte at a
// time through whatever follows: a live PTY stream, in the case that matters.
// Recognising the frame turns that into one dropped write. This is AD-1's own
// move for its reserved metadata msg-type: logged and dropped, never a spawn
// and never a torn-down connection.
//
// The bytes are counted here, never read: the helper moves PTY bytes and does
// not interpret them (AD-6).
func (h *Host) sessionData(ctx context.Context, payload []byte) {
	f, err := proto.DecodeSessionFrame(payload)
	if err != nil {
		h.log.Warn("malformed session data frame", "err", err, "bytes", len(payload))
		return
	}
	if svc := h.serviceByName(proto.ServiceSession); svc != nil {
		if plane, ok := svc.(DataPlane); ok {
			plane.SessionData(WithConnection(ctx, h), f)
			return
		}
	}
	h.log.Warn("session data frame dropped: no session service in this generation",
		"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
		"epoch", uint64(f.Epoch), "bytes", len(f.Payload))
}

func (h *Host) lifecycleData(ctx context.Context, payload []byte) {
	f, err := proto.DecodeSessionFrame(payload)
	if err != nil {
		h.log.Warn("malformed lifecycle data frame", "err", err, "bytes", len(payload))
		return
	}
	if svc := h.serviceByName(proto.ServiceSession); svc != nil {
		if plane, ok := svc.(LifecycleDataPlane); ok {
			plane.LifecycleData(WithConnection(ctx, h), f)
			return
		}
	}
	h.log.Warn("lifecycle data frame dropped: no session service in this generation",
		"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
		"bytes", len(f.Payload))
}

// SendSessionData writes one data-plane frame to the wire: the helper's own
// output, on its way to one subscriber. It is the outbound half of DataPlane
// and the reason this method is on the host rather than in the service — the
// wire and its writer mutex are the host's, and a second writer would
// interleave mid-frame.
//
// The error is returned rather than only logged, because its caller acts on
// it: a per-subscriber pump whose wire has died drops its attachment, and the
// session, the window and the process survive it.
func (h *Host) SendSessionData(f proto.SessionFrame) error {
	return h.write(proto.TypeSessionData, proto.EncodeSessionFrame(f))
}

// screenData handles an inbound screen frame. Screens flow HELPER to
// coordinator and nothing on this side consumes one; a host receives them
// only from a confused peer, and recognising the type — rather than letting
// the decoder resync through a byte at a time — turns what would be garbage
// scanning into one dropped, logged frame. The drop is not a loss anyone is
// owed a report for: the sender of a screen frame to a helper has already
// violated the wire's direction.
func (h *Host) screenData(ctx context.Context, payload []byte) {
	f, err := proto.DecodeScreenDataFrame(payload)
	if err != nil {
		h.log.Warn("malformed screen frame", "err", err, "bytes", len(payload))
		return
	}
	h.log.Warn("screen frame dropped: the helper does not consume screens",
		"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
		"revision", f.Revision, "bytes", len(f.Payload))
}

const maxScreenWriteScratch = 64 << 10

// SendScreenFrame writes one screen-plane frame to the wire: one part of one
// full snapshot the session's runtime published, for the subscriber the frame
// names. It lives on the host for the reason SendSessionData does — the wire
// and its writer mutex are the host's, and a second writer would interleave
// mid-frame.
func (h *Host) SendScreenFrame(f proto.ScreenDataFrame) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	// A writer may not retain its input past Write. Keep one ordinary
	// screen per connection, never a megabyte-sized multipart outlier.
	frame := proto.EncodeScreenWireFrame(h.screenScratch, f)
	if cap(frame) <= maxScreenWriteScratch {
		h.screenScratch = frame[:0]
	}
	return h.writeLocked(frame)
}

// SendEffectFrame writes one runtime effect to the coordinator on its own
// identity-bearing plane, never on the full-screen snapshot carrier.
func (h *Host) SendEffectFrame(f proto.EffectFrame) error {
	payload, err := proto.EncodeEffectFrame(f)
	if err != nil {
		return fmt.Errorf("encode session effect frame: %w", err)
	}
	return h.write(proto.TypeSessionEffect, payload)
}

// effectData refuses the reverse direction: only the helper's runtime may
// produce session effects.
func (h *Host) effectData(payload []byte) {
	f, err := proto.DecodeEffectFrame(payload)
	if err != nil {
		h.log.Warn("malformed session effect frame", "err", err, "bytes", len(payload))
		return
	}
	h.log.Warn("session effect dropped: coordinator-originated effects are refused",
		"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
		"effect_id", f.EffectID, "kind", f.Kind)
}

// SendOutputRows writes one rows-plane frame: one batch of the rows the
// session's runtime handed over as they left the screen (nocx-2v80t.3.6),
// for the subscriber the frame names. The wire and its writer mutex are the
// host's, so the frame's own encoding happens here — a second writer would
// interleave mid-frame.
func (h *Host) SendOutputRows(f proto.OutputRowsFrame) error {
	raw, err := proto.EncodeOutputRowsFrame(f)
	if err != nil {
		return err
	}
	return h.write(proto.TypeOutputRows, raw)
}

// SendIntervalEnd writes one end marker: one interval's boundary, after
// every row that belongs to it, on the same ordered carrier as the rows.
func (h *Host) SendIntervalEnd(f proto.IntervalEndFrame) error {
	raw, err := proto.EncodeIntervalEndFrame(f)
	if err != nil {
		return err
	}
	return h.write(proto.TypeIntervalEnd, raw)
}

// rowsData handles an inbound rows-plane frame. Rows flow HELPER to
// coordinator and nothing on this side consumes one; a host receives them
// only from a confused peer, and recognising the type — for the reason
// screenData spells out — turns what would be garbage scanning into one
// dropped, logged frame.
func (h *Host) rowsData(ctx context.Context, payload []byte) {
	f, err := proto.DecodeOutputRowsFrame(payload)
	if err != nil {
		h.log.Warn("malformed rows frame", "err", err, "bytes", len(payload))
		return
	}
	h.log.Warn("rows frame dropped: the helper does not consume rows",
		"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
		"fromRow", f.FromRow, "bytes", len(f.Payload))
}

// intervalEndData handles an inbound end marker, for the reason rowsData
// does: the wire's direction runs the other way.
func (h *Host) intervalEndData(ctx context.Context, payload []byte) {
	f, err := proto.DecodeIntervalEndFrame(payload)
	if err != nil {
		h.log.Warn("malformed interval end frame", "err", err, "bytes", len(payload))
		return
	}
	h.log.Warn("interval end dropped: the helper does not consume end markers",
		"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber),
		"endRow", f.EndRow, "bytes", len(f.Payload))
}

// SendClearBoundary writes one clear-boundary frame: one sighted
// erase-saved-lines (nocx-2v80t.3.17), on the same ordered carrier as the
// rows and the end markers. The wire and its writer mutex are the host's,
// for the same reason SendOutputRows lives here.
func (h *Host) SendClearBoundary(f proto.ClearBoundaryFrame) error {
	raw, err := proto.EncodeClearBoundaryFrame(f)
	if err != nil {
		return err
	}
	return h.write(proto.TypeClearBoundary, raw)
}

// SendOutputStartRow writes one ordered command-output position mark.
func (h *Host) SendOutputStartRow(f proto.OutputStartRowFrame) error {
	raw, err := proto.EncodeOutputStartRowFrame(f)
	if err != nil {
		return err
	}
	return h.write(proto.TypeOutputStartRow, raw)
}

// clearBoundaryData handles an inbound clear-boundary frame, for the reason
// rowsData does: the wire's direction runs the other way.
func (h *Host) clearBoundaryData(ctx context.Context, payload []byte) {
	f, err := proto.DecodeClearBoundaryFrame(payload)
	if err != nil {
		h.log.Warn("malformed clear boundary frame", "err", err, "bytes", len(payload))
		return
	}
	h.log.Warn("clear boundary dropped: the helper does not consume clear boundaries",
		"session", fmt.Sprintf("%x", f.Session), "subscriber", fmt.Sprintf("%x", f.Subscriber))
}

// SendLifecycleData writes raw lifecycle bytes on their dedicated carrier tag.
// The helper never decodes the payload; the coordinator's lifecycle adapter
// remains the sole semantic owner.
func (h *Host) SendLifecycleData(f proto.SessionFrame) error {
	return h.write(proto.TypeLifecycleData, proto.EncodeSessionFrame(f))
}

// channelData handles an inbound proxied-channel frame: it is routed to the
// ssh service — the one service that can hold such a channel — and DROPPED
// when this generation has none.
//
// The drop path is the same one the session plane has, and for the same
// reason: a generation built without the ssh service (every deployed artifact,
// by build tag) can still be sent these frames by a coordinator, and an
// unknown type byte is garbage the decoder resyncs through — one byte at a
// time, through whatever follows, which for a proxied channel is a live sftp
// stream. Recognising the frame turns that into one dropped write.
func (h *Host) channelData(ctx context.Context, payload []byte) {
	f, err := proto.DecodeChannelFrame(payload)
	if err != nil {
		h.log.Warn("malformed channel data frame", "err", err, "bytes", len(payload))
		return
	}
	if svc := h.serviceByName(proto.ServiceSSH); svc != nil {
		if plane, ok := svc.(ChannelDataPlane); ok {
			plane.ChannelData(WithConnection(ctx, h), f)
			return
		}
	}
	h.log.Warn("channel data frame dropped: no ssh service in this generation",
		"channel", f.Channel.String(), "bytes", len(f.Payload))
}

// SendChannelData writes one proxied-channel frame to the wire: the helper's
// own read of a channel, on its way to the coordinator that opened it. It is
// the outbound half of ChannelDataPlane and lives on the host for the reason
// SendSessionData does — the wire and its writer mutex are the host's, and a
// second writer would interleave mid-frame.
func (h *Host) SendChannelData(f proto.ChannelFrame) error {
	return h.write(proto.TypeChannelData, proto.EncodeChannelFrame(f))
}

// SendNotification writes one unsolicited fact: a live reset, an exit. It
// rides as a TypeNotify frame on the same wire as the data frames, so it is
// ORDERED with respect to them — which is what lets a reader see exactly which
// bytes a hole sits between.
func (h *Host) SendNotification(n proto.Notification) error {
	raw, err := json.Marshal(n)
	if err != nil {
		return fmt.Errorf("host: marshal notification: %w", err)
	}
	return h.write(proto.TypeNotify, raw)
}

// request serves one request on its own goroutine, so a blocking handler
// never stalls the read loop or another request (D13). reqCtx is the
// per-request context the read loop already stored by id, so a TypeCancel
// can reach it; stop releases it when the request is done.
func (h *Host) request(reqCtx context.Context, entry *pendingRequest, req proto.Request) {
	// A panel's work on this connection, recorded before anything else: the
	// client's errand is not a spawn, and the question the daemon's
	// connected-idle bound asks has been answered for it (nocx-oalo1.12.5).
	// Done here rather than inside the services because the dispatcher is the
	// one place that knows which service a request named — `git` and `fs` are
	// registered by different packages, and neither owns the other's name.
	h.notePanelWork(req.Service)
	defer func() {
		h.mu.Lock()
		delete(h.requests, req.ID)
		h.mu.Unlock()
		entry.stop()
	}()

	// The exchange the CALLER is in becomes this request's parent, so the
	// helper's lines join what the backend was doing when it asked
	// (nocx-n14oo.2). A caller that sent no header is served under a trace of
	// its own; the daemon serves several coordinators and refusing one for
	// want of telemetry would be the observability costing more than what it
	// observes.
	reqCtx = nocxlog.ContinueTrace(reqCtx, req.Traceparent)
	reqCtx, _ = nocxlog.StartSpan(reqCtx)
	reqCtx = nocxlog.WithLogger(reqCtx, nocxlog.NewSlogAdapter(h.log))
	lg := nocxlog.From(reqCtx).
		With("id", req.ID, "corr", req.Corr, "op", req.Service+"."+req.Op)
	// The session's hot path records routine input and acknowledgments when
	// debug logging is enabled. D26 keeps correlation on entries and refusals.
	writeEntry := lg.Info
	if req.Service == proto.ServiceSession && (req.Op == proto.OpAck || req.Op == proto.OpIntent) {
		writeEntry = lg.Debug
	}
	writeEntry("request", "service", req.Service)
	started := time.Now()
	end := func(err error) {
		ms := time.Since(started).Milliseconds()
		if err != nil {
			lg.Warn("request failed", "duration_ms", ms, "error", err)
			return
		}
		lg.Debug("request ok", "duration_ms", ms)
	}

	// EVERY REFUSAL SAYS SO. All four below used to answer the caller and
	// write nothing, so a helper that refused a request left the backend
	// holding an error whose origin was a guess — the same shape as the
	// unclassified dispatch failure of nocx-1w3my, one process over.
	resp := proto.Response{ID: req.ID}
	fail := func(code, message string, details json.RawMessage) {
		lg.Warn("helper refused the request", "code", code, "message", message)
		resp.Error = &proto.Error{Code: code, Message: message, Details: details}
		end(errors.New(code))
		// A refusal is an answer: from here a withdrawal is too late.
		entry.answerWriting()
		_ = h.respond(resp)
	}

	svc := h.serviceByName(req.Service)
	if svc == nil {
		fail(proto.ErrCodeUnknownService, "no service named "+req.Service, nil)
		return
	}
	schema := svc.ParamsSchema(req.Op)
	if schema == nil {
		fail(proto.ErrCodeUnknownOp, "no op "+req.Op+" on service "+req.Service, nil)
		return
	}
	if _, err := schema.Decode(req.Params); err != nil {
		fail(proto.ErrCodeBadParams, err.Error(), nil)
		return
	}
	result, err := svc.Call(reqCtx, req.Op, req.Params)
	if err != nil {
		code, details := refusal(svc, err)
		fail(code, err.Error(), details)
		if observer, ok := svc.(RefusalObserver); ok {
			observer.RefusalWritten(reqCtx, req.Op, err)
		}
		return
	}
	raw, err := json.Marshal(result)
	if err != nil {
		fail(proto.ErrCodeInternal, "result: "+err.Error(), nil)
		return
	}
	resp.Result = raw
	end(nil)
	// THE ANSWER'S FATE, DECIDED ONCE, WHERE THE ANSWER IS WRITTEN
	// (nocx-ouru5.1.5, review round 2). This is the instant the withdrawal stops
	// being able to win: a TypeCancel read before now has already marked the
	// request withdrawn and is reported below as one nobody was waiting for; one
	// read after now lost, because this frame is going out and its caller may
	// hold what it carries. Deciding it anywhere else — in the handler, before
	// returning — is deciding before the answer exists, and the gap between
	// those two is exactly the window a session was leaked in.
	delivery := entry.answerWriting()
	// A withdrawn spawn never hands its session to the caller. Send a
	// terminal error so a caller settling cancellation can distinguish it
	// from a successful handover that won the race.
	if delivery.Withdrawn && req.Service == proto.ServiceSession &&
		(req.Op == proto.OpSpawn || req.Op == proto.OpSpawnSSH) {
		resp.Result = nil
		resp.Error = &proto.Error{Code: proto.ErrCodeInternal, Message: context.Canceled.Error()}
	}
	// THE WRITE ITSELF IS THE LAST WORD (nocx-ouru5.1.9). The arbitration above
	// decided what the CALLER had done; this decides whether the frame carrying
	// the answer reached the wire at all. A transport that died between the two
	// lines, or a frame the writer refused, means the answer reached NOBODY —
	// and a service that made something the answer carries must hear that, not
	// the optimistic verdict. It is the same report a withdrawn request gets,
	// because it is the same fact: nobody was told.
	if !h.respond(resp) {
		// Logged through the request's own context, like every other line about
		// a request (nocx-n14oo.9): the corr and the trace are what pair this
		// with the caller's side of a delivery that failed.
		nocxlog.From(reqCtx).Warn("helper: an answer could not be written; its caller was told nothing",
			"op", req.Service+"."+req.Op, "id", req.ID, "corr", req.Corr)
		delivery.Withdrawn = true
	}
	// AFTER the write, and that is the whole of this hook's contract
	// (ResponseObserver): a service whose handler deferred a pump gets to
	// start it knowing the caller's answer is already on the wire, so the
	// caller has a chance to register what the pump will write about — and a
	// service that made something the answer carries learns here whether
	// anybody was still waiting for it.
	if observer, ok := svc.(ResponseObserver); ok {
		observer.ResponseWritten(reqCtx, req.Op, result, delivery)
	}
}

// connKey carries the connection a request arrived on into the request's
// context.
type connKey struct{}

// WithConnection stamps a request's context with the connection it arrived
// on. A host serves ONE connection, so this is constant per host — but a
// helper daemon runs several hosts at once (internal/helper/endpoint's accept
// loop), and a service that answered "the current connection" would then
// answer the wrong one: a reader attached by coordinator A would have its
// frames written down coordinator B's socket, because B bound later. The
// connection is a property of the REQUEST, so it travels with the request.
func WithConnection(ctx context.Context, conn any) context.Context {
	return context.WithValue(ctx, connKey{}, conn)
}

// ConnectionFrom returns the connection a request arrived on, or nil outside a
// request. A service casts it to whatever it needs from a connection — the
// session service wants a sink to write data frames and notifications down.
func ConnectionFrom(ctx context.Context) any { return ctx.Value(connKey{}) }

// abandonCancellable cancels every in-flight request whose service allows
// cancellation, which is what a dead transport means for a read: the answer
// has nowhere to go. A mutation whose service refuses cancellation (D11) is
// left alone and runs to completion — that is what Serve then waits for.
func (h *Host) abandonCancellable() {
	h.mu.Lock()
	h.reverseClosed = true
	pending := make([]*pendingRequest, 0, len(h.requests))
	for _, entry := range h.requests {
		pending = append(pending, entry)
	}
	h.mu.Unlock()
	for _, entry := range pending {
		if svc := h.serviceByName(entry.service); svc != nil {
			if policy, ok := svc.(CancelPolicy); ok && policy.RefusesCancel(entry.op) {
				continue
			}
		}
		// A DEAD TRANSPORT IS A WITHDRAWAL, on the same terms as a TypeCancel:
		// the answer has nowhere to go, so it is reported as delivered to
		// nobody. An answer already being written keeps its fate — the frame
		// may still have reached the peer before the transport died.
		if entry.withdraw() {
			entry.stop()
		}
	}
}

// refusal codes a service error for the wire: the service's own
// machine-readable code and structured details when it declares them
// (RefusalCoder), internal otherwise. One call for both halves, so a
// coder cannot produce a code and details that disagree.
func refusal(svc Service, err error) (string, json.RawMessage) {
	coder, ok := svc.(RefusalCoder)
	if !ok {
		return proto.ErrCodeInternal, nil
	}
	code, details := coder.Refusal(err)
	if code == "" {
		return proto.ErrCodeInternal, nil
	}
	return code, details
}

// cancel reaches the per-request context of the named request. Whether the
// cancellation is honoured is the handler's decision; mutations are never
// cancelled (D11), which the git service enforces when it lands: a cancel
// naming an operation the service declares refuses cancellation is
// answered with ErrCodeCancelRefused — a refusal is a fact the caller can
// act on, a no-op looks like success — and the operation runs to
// completion. Everything else is cancelled.
func (h *Host) cancel(payload []byte) {
	var c proto.Cancel
	if err := json.Unmarshal(payload, &c); err != nil {
		h.log.Warn("malformed cancel", "err", err)
		return
	}
	h.mu.Lock()
	entry, ok := h.requests[c.ID]
	h.mu.Unlock()
	if !ok {
		return
	}
	if svc := h.serviceByName(entry.service); svc != nil {
		if policy, ok := svc.(CancelPolicy); ok && policy.RefusesCancel(entry.op) {
			_ = h.respond(proto.Response{ID: c.ID, Error: &proto.Error{
				Code:    proto.ErrCodeCancelRefused,
				Message: "operation refuses cancellation",
			}})
			return
		}
	}
	// THE WITHDRAWAL AND THE ANSWER RACE, AND THIS IS WHERE THEY ARE DECIDED
	// (nocx-ouru5.1.5, review round 2). A cancel that lost to the answer is not
	// applied at all: the caller may be holding what the frame carries, and
	// telling the handler it was abandoned would end something it was just
	// given.
	if entry.withdraw() {
		entry.stop()
	}
}

// serviceByName finds a service by name through Services(), the same
// accessor the D3 audit reads — the lookup and the audit cannot drift.
func (h *Host) serviceByName(name string) Service {
	for _, s := range h.Services() {
		if s.Name() == name {
			return s
		}
	}
	return nil
}

// respond sends one response and answers whether it reached the wire. A
// response whose frame would exceed the payload bound is chunked (D14): a
// ChunkedResult sentinel followed by TypeChunk frames, which the receiver
// reassembles by concatenation.
//
// THE BOOLEAN IS THE ANSWER'S DELIVERY, and it is returned rather than logged
// because the request's own claim on what it made depends on it
// (nocx-ouru5.1.9): a marshal failure, a chunk that could not be written, or a
// wire that died between the arbitration and this write all mean the frame
// reached NOBODY, whatever the caller intended.
func (h *Host) respond(resp proto.Response) bool {
	raw, err := json.Marshal(resp)
	if err != nil {
		h.log.Error("marshal response", "err", err)
		return false
	}
	if len(raw) > proto.MaxFrameBytes && resp.Error == nil {
		return h.respondChunked(resp.ID, resp.Result)
	}
	return h.writeFrame(proto.TypeResponse, raw) == nil
}

// respondChunked sends one response as a ChunkedResult sentinel followed by
// TypeChunk frames: the result bytes, split into pieces that each fit
// proto.MaxFrameBytes once wrapped in a Chunk envelope. The receiver
// concatenates the pieces in stream-id order to recover the original
// result. The
// sentinel and its chunks may interleave with other responses on the wire —
// the stream id routes them, which is what keeps chunking compatible with
// one goroutine per request (D13).
func (h *Host) respondChunked(id uint64, result json.RawMessage) bool {
	h.mu.Lock()
	h.streamSeq++
	streamID := h.streamSeq
	h.mu.Unlock()

	chunkSize := chunkPayloadCapacity(proto.MaxFrameBytes)
	if chunkSize < 1 {
		chunkSize = 1
	}
	chunks := splitChunks(result, chunkSize)
	sentinelResult, err := json.Marshal(proto.ChunkedResult{
		ChunkedStreamID: streamID,
		TotalBytes:      len(result),
		ChunkCount:      len(chunks),
	})
	if err != nil {
		h.log.Error("marshal chunked sentinel", "err", err)
		return false
	}
	sentinel := proto.Response{ID: id, Result: sentinelResult}
	raw, err := json.Marshal(sentinel)
	if err != nil {
		h.log.Error("marshal chunked response", "err", err)
		return false
	}
	if werr := h.writeFrame(proto.TypeResponse, raw); werr != nil {
		return false
	}
	for _, piece := range chunks {
		raw, err = json.Marshal(proto.Chunk{ChunkedStreamID: streamID, Bytes: piece})
		if err != nil {
			h.log.Error("marshal chunk", "err", err)
			return false
		}
		if werr := h.writeFrame(proto.TypeChunk, raw); werr != nil {
			// A PARTIAL ANSWER IS NOT AN ANSWER: the receiver reassembles by
			// stream id, and a chunk missing leaves it with nothing.
			return false
		}
	}
	return true
}

// chunkPayloadCapacity is the largest raw result piece whose Chunk envelope
// — the stream id and the base64 bytes, in JSON — still fits within the
// given payload bound. The 64 bytes cover the envelope's fixed overhead,
// and 3/4 is base64's expansion; both are deliberately conservative.
func chunkPayloadCapacity(maxPayload int) int {
	return (maxPayload - 64) * 3 / 4
}

// splitChunks divides b into pieces of at most size bytes, preserving order.
func splitChunks(b []byte, size int) [][]byte {
	if len(b) == 0 {
		return nil
	}
	var out [][]byte
	for len(b) > size {
		out = append(out, b[:size])
		b = b[size:]
	}
	out = append(out, b)
	return out
}

// writeFrame writes one frame and logs a failure. Most callers have nothing
// else to do with the error: the frame is a notification or a hello, and the
// request it belongs to is already over. The RESPONSE path is the exception and
// keeps it — respond returns it, because "the answer reached the wire" is a fact
// a service acts on (AnswerDelivery, nocx-ouru5.1.9).
func (h *Host) writeFrame(ty proto.FrameType, raw []byte) error {
	err := h.write(ty, raw)
	if err != nil {
		h.log.Error("write frame", "type", ty, "err", err)
	}
	return err
}

// write puts one frame on the wire under the writer mutex, so concurrent
// writers cannot interleave mid-frame, and RETURNS the failure. The session
// service's pumps act on it — a dead wire drops an attachment — which is why
// this half exists beside writeFrame rather than instead of it.
func (h *Host) write(ty proto.FrameType, raw []byte) error {
	frame := proto.EncodeFrame(ty, 0, 0, raw)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writeLocked(frame)
}

// writeLocked sends an already encoded frame. The caller holds h.mu until
// the writer returns, including when frame aliases screenScratch.
func (h *Host) writeLocked(frame []byte) error {
	n, err := h.out.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}
