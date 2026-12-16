package client

// The screen reads, coordinator side: what a session's runtime holds, and the
// PTY-less replay a capture is read through.
//
// The two exist because the emulator is the helper's (ADR-0066) and the
// coordinator may not hold one: cmd/nocx-server is built CGO_ENABLED=0, and an
// emulator fed the bytes this process receives would be fed a stream whose
// middle the helper's bounded window reclaimed.

import (
	"context"
	"errors"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/paneview"
	"github.com/shady2k/nocx/internal/sessionruntime"
)

// ErrScreenUnsupported is a helper generation that does not answer OpScreen.
//
// It is a fact about the GENERATION and not about the pane: two generations are
// resident at once by design, and one of them predates the runtime this read
// asks about. A caller that could not tell it from "the session is gone" would
// report a live pane as missing.
var ErrScreenUnsupported = errors.New("helper: this generation does not report a session's screen")

// Screen reads the frame a session's runtime holds now, with the runtime's
// revision and what it claims about the stream it holds.
//
// Three answers, and they are three different situations:
//
//	(frame, nil)               the screen as the runtime holds it
//	(nil, ErrScreenUnsupported) this generation has no runtime to ask
//	(nil, ErrNoSuchSession…)    the generation does not hold that session
//
// The second is why the error is typed: an older generation answering
// unknown_op means a pane that cannot be READ at all, and a coordinator that
// treated it as a transient failure would retry a question nothing will ever
// answer.
func (c *Client) Screen(ctx context.Context, id HostSessionID) (paneview.Frame, error) {
	var result proto.ScreenResult
	err := c.Call(ctx, proto.ServiceSession, proto.OpScreen, proto.ScreenParams{
		Session: proto.HostSessionID{
			Generation: proto.GenerationID(id.Generation),
			Session:    id.Session,
		},
	}, &result)
	if err != nil {
		var refusal *RefusalError
		if errors.As(err, &refusal) && refusal.Code == proto.ErrCodeUnknownOp {
			return paneview.Frame{}, ErrScreenUnsupported
		}
		return paneview.Frame{}, err
	}
	frame := frameFromWire(result.Frame)
	frame.Revision = sessionruntime.Revision(result.Revision)
	frame.Completeness = completenessFromWire(result.Completeness)
	return frame, nil
}

// ScreenCapture reads an absolute row range and its identity from one runtime
// lock acquisition. Unlike Screen, it includes retained history so a caller can
// preserve the exact [start,end) window it asked for.
func (c *Client) ScreenCapture(ctx context.Context, id HostSessionID, region *proto.ScreenCaptureRange) (paneview.ScreenCapture, error) {
	var result proto.ScreenCaptureResult
	if err := c.Call(ctx, proto.ServiceSession, proto.OpScreenCapture, proto.ScreenCaptureParams{
		Session: proto.HostSessionID{
			Generation: proto.GenerationID(id.Generation),
			Session:    id.Session,
		},
		Range: region,
	}, &result); err != nil {
		return paneview.ScreenCapture{}, err
	}
	rows := make([][]paneview.Cell, len(result.Rows))
	for y, row := range result.Rows {
		cells := make([]paneview.Cell, len(row))
		for x, cell := range row {
			cells[x] = paneview.Cell{Text: cell.Text, Width: cell.Width, Faint: cell.Faint}
		}
		rows[y] = cells
	}
	return paneview.ScreenCapture{
		Floor: result.Floor, Start: result.Start, End: result.End, Total: result.Total,
		Rows: rows, CursorX: result.CursorX, CursorY: result.CursorY,
		CursorVisible: result.CursorVisible,
		Identity: paneview.ScreenCaptureIdentity{
			Kind: result.Identity.Kind, Instance: result.Identity.Instance,
			Cols: result.Identity.Cols, Rows: result.Identity.Rows,
			Generation: result.Identity.Generation,
		},
		Revision:     sessionruntime.Revision(result.Revision),
		Completeness: completenessFromWire(result.Completeness),
	}, nil
}

// SetScreenVisible addresses the same generation and session as ResendScreen.
func (c *Client) SetScreenVisible(ctx context.Context, id HostSessionID, visible bool, revision uint64) error {
	var attachment proto.AttachmentID
	var epoch proto.LeaseEpoch
	for _, candidate := range c.attachedTo(id.Session, "") {
		candidate.mu.Lock()
		if candidate.generation == proto.GenerationID(id.Generation) && candidate.epoch > epoch {
			epoch, attachment = candidate.epoch, candidate.attachment
		}
		candidate.mu.Unlock()
	}
	if attachment == "" {
		return errors.New("helper: no writable attachment for screen visibility")
	}
	var result proto.ScreenVisibilityResult
	err := c.Call(ctx, proto.ServiceSession, proto.OpScreenVisibility, proto.ScreenVisibilityParams{
		Session:    proto.HostSessionID{Generation: proto.GenerationID(id.Generation), Session: id.Session},
		Attachment: attachment, Revision: revision, Visible: visible,
	}, &result)
	if err == nil && !result.Applied {
		return errors.New("helper: screen visibility report is stale")
	}
	return err
}

// ResendScreen asks a session's runtime to re-offer its latest frame. The
// frame is not this call's answer: it arrives on the screen carrier, at the
// observer OnScreenFrame registered, in order with every other frame
// (proto.OpScreenResend). A generation that predates the op answers
// ErrScreenUnsupported, for the reason Screen's own refusal is typed.
func (c *Client) ResendScreen(ctx context.Context, id HostSessionID) error {
	err := c.Call(ctx, proto.ServiceSession, proto.OpScreenResend, proto.ScreenResendParams{
		Session: proto.HostSessionID{
			Generation: proto.GenerationID(id.Generation),
			Session:    id.Session,
		},
	}, nil)
	if err != nil {
		var refusal *RefusalError
		if errors.As(err, &refusal) && refusal.Code == proto.ErrCodeUnknownOp {
			return ErrScreenUnsupported
		}
		return err
	}
	return nil
}

// Replay feeds a capture's bytes to the helper's PTY-less emulator and answers
// the screen after each mark.
//
// `through` is how many chunks have been consumed at each mark, computed by the
// caller that owns the capture format (internal/agentcapture.ChunksThrough):
// the arithmetic is not repeated here, because two derivations of "which chunk
// belongs to this mark" agree until one of them moves.
//
// The chunks travel as RAW BYTES and are base64 on the wire (proto.ReplayParams
// says why): a PTY stream is not UTF-8, and a JSON string would replace every
// byte that is not with U+FFFD before the emulator ever saw it.
func (c *Client) Replay(ctx context.Context, cols, rows int, chunks [][]byte, through []int) ([]paneview.Frame, error) {
	var result proto.ReplayResult
	err := c.Call(ctx, proto.ServiceSession, proto.OpReplay, proto.ReplayParams{
		Cols:    cols,
		Rows:    rows,
		Through: through,
		Chunks:  chunks,
	}, &result)
	if err != nil {
		var refusal *RefusalError
		if errors.As(err, &refusal) && refusal.Code == proto.ErrCodeUnknownOp {
			return nil, ErrScreenUnsupported
		}
		return nil, err
	}
	out := make([]paneview.Frame, 0, len(result.Frames))
	for _, f := range result.Frames {
		frame := frameFromWire(f)
		// A replay is complete by construction: every byte the caller asked to
		// be shown reached the terminal it was fed to, and there was no window
		// between them. It is the same statement paneview.Replay makes where
		// the emulator is local.
		frame.Completeness = sessionruntime.CompletenessComplete
		out = append(out, frame)
	}
	return out, nil
}

// frameFromWire renders the wire shape into the frame callers act on.
//
// It is the coordinator's ONE conversion in this direction, and it does not
// invent what the wire does not carry: completeness and revision are the
// runtime's and are set by the two readers that know them. What it DOES carry
// whole is each cell's rendering — a cell that arrived faint reaches the rule
// that reads the frame faint, because the coordinator holds no emulator to
// derive it from (ADR-0066, nocx-xn63t.6.56).
func frameFromWire(w proto.ScreenFrame) paneview.Frame {
	f := paneview.Frame{
		Cols:          w.Cols,
		Rows:          w.Rows,
		CursorX:       w.CursorX,
		CursorY:       w.CursorY,
		CursorVisible: w.CursorVisible,
		AltScreen:     w.AltScreen,
		Lines:         make([][]paneview.Cell, len(w.Lines)),
	}
	for y, line := range w.Lines {
		cells := make([]paneview.Cell, len(line))
		for x, c := range line {
			cells[x] = paneview.Cell{Text: c.Text, Width: c.Width, Faint: c.Faint}
		}
		f.Lines[y] = cells
	}
	return f
}

// FrameFromSnapshot renders a session.snapshot result's wire frame into the
// frame the agent rule classifies (paneview.Frame), with the completeness
// and revision that belong to the snapshot rather than to any later read —
// the frame session.read's PaneReader classifies and mints a target from
// must be the one THIS snapshot named (design §6.1), never a fresh Screen
// read taken a moment later. It reuses frameFromWire and
// completenessFromWire, Screen's own conversions, rather than a second
// rendering of the same wire shape.
func FrameFromSnapshot(r proto.SnapshotResult) paneview.Frame {
	frame := frameFromWire(r.Frame)
	frame.Revision = sessionruntime.Revision(r.Revision)
	frame.Completeness = completenessFromWire(r.Completeness)
	return frame
}

// completenessFromWire spells the wire's claim as the contract's, and THIS
// function is what makes an unrecognised spelling UNKNOWN — the state a write
// gate refuses in. It cannot be left to the decode: a named string type keeps
// whatever string it was handed, so a peer's invented claim would arrive at a
// caller looking like something the caller recognises. A claim nobody
// understands must never look stronger than it is.
func completenessFromWire(c proto.Completeness) sessionruntime.Completeness {
	switch c {
	case proto.CompletenessComplete:
		return sessionruntime.CompletenessComplete
	case proto.CompletenessLostIngest:
		return sessionruntime.CompletenessLostIngest
	case proto.CompletenessNoFence:
		return sessionruntime.CompletenessNoFence
	case proto.CompletenessEvicted:
		return sessionruntime.CompletenessEvicted
	case proto.CompletenessUnknown:
		return sessionruntime.CompletenessUnknown
	default:
		return sessionruntime.CompletenessUnknown
	}
}
