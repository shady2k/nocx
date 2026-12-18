package app

// The coordinator's half of the pane screen: which helper holds a pane, and how
// a frame is asked for.
//
// The composition root owns this because it is the only place that holds both
// halves: the session registry (which knows what kind of session a pane is) and
// the two helper routes (this machine's daemon, and one process per remote
// generation).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/shady2k/nocx/internal/operation/catalog"

	"github.com/shady2k/nocx/internal/agentcapture"
	"github.com/shady2k/nocx/internal/assistant"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/paneview"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/sessionruntime"
)

// paneScreenTimeout bounds ONE frame read.
//
// It is a REQUEST bound and not a policy, exactly as the helper client's signal
// seam states it: the callers are a one-second observer sweep and a write gate
// is mid-decision, and neither has a lifetime to thread, so the call that
// reaches another process bounds itself. Without it a helper that stopped
// answering would park the sweep for as long as the socket lives, and every
// other pane's observation behind it.
const paneScreenTimeout = 5 * time.Second

// errNoPaneRuntime is the refusal a pane gets when no helper holds its terminal.
//
// It is a sentence rather than a code because a person reads it: the enrolment
// this refuses is one a shell asked for, and the answer reaches that shell's own
// pane (D4 — "no enrolment, no orchestration, and the pane says so").
//
// WHAT RAISES IT NOW (nocx-50w7p.5). The predicate is owner() below, and it
// raises this for a session that is neither this machine's opener's nor a
// remote registry's — a pane no helper holds, which is exactly what the
// sentence says. Before this bead the same predicate also caught a pane whose
// terminal WAS held: an ssh pane opened by this machine's helper has a remote
// destination, and an owner that routed by kind sent it looking for a far
// helper's registry entry it could never have. The doc's old claim — that
// nocx-ygxjv.13 would make this unreachable by moving every PTY under a helper
// — was right about the direction and wrong about the trigger: the panes became
// the helper's in 08e90002, and the refusal stayed reachable because the
// predicate was still asking the wrong question. It asks the opener now, so
// what is left here is the honest case, and this error is genuinely "no helper
// holds it" and nothing else.
var errNoPaneRuntime = errors.New(
	"nocx cannot watch this pane: no helper is holding its terminal, so there is no screen to read",
)

// paneScreen is the ONE implementation of paneview.Source.
//
// There is deliberately no second, in-process one. The owner's decision is that
// every session's PTY or channel is held by a helper, so a coordinator-side
// runtime does not exist to read — and a second implementation written "for
// later" would be the second emulator ADR-0066 refuses, arriving by the front
// door.
type paneScreen struct {
	log      *slog.Logger
	registry *session.Reg
	local    *localHelperOpener
	remote   *helperRegistry
}

var _ paneview.Source = (*paneScreen)(nil)

func newPaneScreen(lg *slog.Logger, registry *session.Reg, local *localHelperOpener, remote *helperRegistry) *paneScreen {
	return &paneScreen{log: lg, registry: registry, local: local, remote: remote}
}

// Available reports whether a pane's screen can be read at all.
//
// It asks the generation for the frame and DROPS it, which is one round trip
// and one frame's bytes at enrolment rather than at every sweep. That is the
// honest probe: the question "can this peer report a screen at all" is answered
// by the peer, and a generation older than the runtime is exactly the case this
// must catch before a watch exists over a pane nothing can answer about.
func (p *paneScreen) Available(paneID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), paneScreenTimeout)
	defer cancel()
	c, id, err := p.owner(ctx, paneID)
	if err != nil {
		return err
	}
	if _, err := c.Screen(ctx, id); err != nil {
		return err
	}
	return nil
}

// Screen reads what a pane's runtime holds now.
func (p *paneScreen) Screen(paneID string) (paneview.Frame, error) {
	ctx, cancel := context.WithTimeout(context.Background(), paneScreenTimeout)
	defer cancel()
	scope := catalog.BeginInternal(ctx, catalog.OpInternalPaneScreenRead)
	defer scope.Complete()
	c, id, err := p.owner(ctx, paneID)
	if err != nil {
		return paneview.Frame{}, err
	}
	return c.Screen(ctx, id)
}

// CaptureScreen implements transport.ScreenCaptureSource. The owning helper
// reads the requested absolute rows, buffer identity and cursor under one
// session-runtime lock; separately reading Screen and HistoryPage is not a
// coherent capture.
func (p *paneScreen) CaptureScreen(ctx context.Context, sessionID string, region *assistant.FrameRegion) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, paneScreenTimeout)
	defer cancel()
	client, id, err := p.owner(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var requested *proto.ScreenCaptureRange
	if region != nil {
		if region.Start < 0 || region.End < region.Start {
			return nil, fmt.Errorf("app: invalid absolute screen range [%d,%d)", region.Start, region.End)
		}
		start, conversionErr := screenRowOffsetFromInt(region.Start)
		if conversionErr != nil {
			return nil, conversionErr
		}
		end, conversionErr := screenRowOffsetFromInt(region.End)
		if conversionErr != nil {
			return nil, conversionErr
		}
		requested = &proto.ScreenCaptureRange{Start: start, End: end}
	}
	capture, err := client.ScreenCapture(ctx, id, requested)
	if err != nil {
		return nil, err
	}
	for name, value := range map[string]uint64{
		"floor": capture.Floor, "total": capture.Total, "cursor row": capture.CursorY,
		"buffer instance": capture.Identity.Instance, "generation": capture.Identity.Generation,
		"range start": capture.Start, "range end": capture.End,
	} {
		if value > sessionruntime.MaxScreenRowOffset {
			return nil, fmt.Errorf("app: helper screen capture %s %d exceeds JSON safe-integer ceiling %d", name, value, sessionruntime.MaxScreenRowOffset)
		}
	}
	frame := paneview.Frame{Cols: capture.Identity.Cols, Rows: len(capture.Rows), Lines: capture.Rows}
	rows := make([]assistantScreenCaptureRow, len(capture.Rows))
	for y := range capture.Rows {
		rows[y] = assistantScreenCaptureRow{Kind: "text", Text: frame.Text(y)}
	}
	kind := "normal"
	if capture.Identity.Kind == "alternate" {
		kind = "alternate"
	}
	body := assistantScreenCaptureBody{
		Floor: capture.Floor, Total: capture.Total, Rows: rows,
		Cursor: &assistantScreenCaptureCursor{Line: capture.CursorY, Col: capture.CursorX},
		Identity: &assistantScreenCaptureIdentity{
			Buffer: assistantScreenCaptureBuffer{Kind: kind, Instance: capture.Identity.Instance},
			Cols:   capture.Identity.Cols, Rows: capture.Identity.Rows, Generation: capture.Identity.Generation,
		},
		Range: &assistantScreenCaptureRange{Start: capture.Start, End: capture.End},
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("app: marshal backend screen capture: %w", err)
	}
	return encoded, nil
}

type assistantScreenCaptureBody struct {
	Floor    uint64                          `json:"floor"`
	Total    uint64                          `json:"total"`
	Rows     []assistantScreenCaptureRow     `json:"rows"`
	Cursor   *assistantScreenCaptureCursor   `json:"cursor"`
	Identity *assistantScreenCaptureIdentity `json:"identity"`
	Range    *assistantScreenCaptureRange    `json:"range"`
}

type assistantScreenCaptureRow struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type assistantScreenCaptureCursor struct {
	Line uint64 `json:"line"`
	Col  int    `json:"col"`
}

type assistantScreenCaptureBuffer struct {
	Kind     string `json:"kind"`
	Instance uint64 `json:"instance"`
}

type assistantScreenCaptureIdentity struct {
	Buffer     assistantScreenCaptureBuffer `json:"buffer"`
	Cols       int                          `json:"cols"`
	Rows       int                          `json:"rows"`
	Generation uint64                       `json:"generation"`
}

type assistantScreenCaptureRange struct {
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
}

// ResendScreen implements transport.ScreenResender: the helper that holds the
// pane is asked to re-offer the frame its runtime last published, and that
// frame reaches the transport through the pane's own screen drain — the same
// publish every frame takes (nocx-zg3k3.2.15). Which helper holds it is
// owner's answer, the one every screen read already asks. Bounded like one
// frame read, for the same reason paneScreenTimeout states.
func (p *paneScreen) ResendScreen(ctx context.Context, sessionID string) error {
	ctx, cancel := context.WithTimeout(ctx, paneScreenTimeout)
	defer cancel()
	c, id, err := p.owner(ctx, sessionID)
	if err != nil {
		return err
	}
	return c.ResendScreen(ctx, id)
}

func (p *paneScreen) SetScreenVisible(ctx context.Context, sessionID string, visible bool, revision uint64) error {
	ctx, cancel := context.WithTimeout(ctx, paneScreenTimeout)
	defer cancel()
	c, id, err := p.owner(ctx, sessionID)
	if err != nil {
		return err
	}
	return c.SetScreenVisible(ctx, id, visible, revision)
}

// owner finds the helper that holds a pane's terminal, and the handle that
// helper knows it by.
//
// THE QUESTION IS "WHICH HELPER HOLDS IT", AND THE OPENER THAT OPENED IT IS
// WHERE THAT FACT LIVES (nocx-50w7p.5). It is NOT the session's kind: kind says
// where the DESTINATION is, and since this machine's daemon opens ssh panes the
// two stopped coinciding — an ssh pane has a remote destination and the local
// carrier, so a kind-led owner sent it to the far-helper registry, which knows
// only panes IT opened, and then refused a pane whose terminal is very much
// being held. The backend answers every session; that one it could not answer
// at all.
//
// ASKING THE OPENER FIRST IS NOT A PREFERENCE, it is the same order the
// composition root already uses to OPEN a pane: this machine's opener claims
// what is its own, and the remote registry answers for a helper that is not
// here. A session is in exactly one of the two, which is what keeps ADR-0057's
// no-fallback property: the local route cannot answer for a far helper's id
// space any more than that helper can answer for this daemon's.
//
// THE SESSION'S KIND IS NOT CONSULTED AT ALL, and that absence is the fix.
// Kind says where the destination is; this question is about the carrier, and
// the two stopped coinciding the moment this machine's daemon could open an ssh
// pane. Keeping kind as a second, fallback answer — "local if the kind says
// local" — would be two derivations of one fact (AD-8), and the one that
// disagrees would be the one that runs. A local pane is covered without it:
// this opener notes every session it opens or re-adopts, and a local pane is
// one of those.
func (p *paneScreen) owner(ctx context.Context, paneID string) (*helperclient.Client, helperclient.HostSessionID, error) {
	sid := session.ID(paneID)
	if _, err := p.registry.Get(sid); err != nil {
		// The session is gone. It is the same refusal as "no helper holds it",
		// because the answer a caller acts on is the same: there is no screen
		// to read, and there will not be one.
		return nil, helperclient.HostSessionID{}, fmt.Errorf("%w: %s", errNoPaneRuntime, paneID)
	}
	if p.local != nil && p.local.holds(sid) {
		return p.local.screenClient(ctx, paneID)
	}
	if h, ok := p.remote.hostFor(sid); ok {
		return h.screenClient(ctx, paneID)
	}
	return nil, helperclient.HostSessionID{}, fmt.Errorf("%w: %s", errNoPaneRuntime, paneID)
}

// HelperFor implements paneHelperLookup (pane_access.go): the same question
// owner answers for a screen read, wrapped for the ops revocation and
// session.read both need (AccessBump, Snapshot, Target) — never a second
// derivation of "which helper holds this pane's terminal". ok is false for
// exactly the same reason owner returns errNoPaneRuntime: a session nothing
// holds any more has no helper to ask.
func (p *paneScreen) HelperFor(ctx context.Context, sessionID string) (paneHelpers, bool) {
	c, id, err := p.owner(ctx, sessionID)
	if err != nil {
		return nil, false
	}
	return helperPaneClient{client: c, id: id}, true
}

// helperPaneClient adapts a helper's wire client to paneHelpers for ONE
// session's HostSessionID, resolved once by HelperFor above. The sessionID
// parameter each method still takes is part of the paneHelpers contract
// (a single implementation could in principle serve several sessions); this
// adapter is bound to one and ignores it.
type helperPaneClient struct {
	client *helperclient.Client
	id     helperclient.HostSessionID
}

// incompatibleHelperArtifacts contains distributed helper binaries whose
// incompatibility is established by a verified build manifest and source run.
var incompatibleHelperArtifacts = []struct {
	sha256   string
	platform string
	variant  string
	runURL   string
}{{
	sha256:   "cbdb9f8d6d84429374fa03d6924eb8677a3bec59be2e51610fc229bee4ca02a8",
	platform: "linux/amd64",
	variant:  "deploy",
	runURL:   "https://github.com/shady2k/nocx/actions/runs/50098836695",
}, {
	sha256: "9499fc811f3003b872fd89de89fae67e9f481f52777ab1e936150405ce6c198b", platform: "linux/arm64", variant: "deploy", runURL: "https://github.com/shady2k/nocx/actions/runs/50098836695",
}, {
	sha256: "dbf87e5c3101d9c565dd7a7238d80148f2675c06e6abd9436dc9921a169131d6", platform: "darwin/amd64", variant: "deploy", runURL: "https://github.com/shady2k/nocx/actions/runs/50098836695",
}, {
	sha256: "03efa57727c86df8a97a4bec13ba231332d5bc9a369ec162a3f67ac9698fd15b", platform: "darwin/arm64", variant: "deploy", runURL: "https://github.com/shady2k/nocx/actions/runs/50098836695",
}, {
	sha256: "e5b3faf4be939434f5841a3e31795e323f63feef004f9254cd2f7194d1fddfd2", platform: "linux/amd64", variant: "local", runURL: "https://github.com/shady2k/nocx/actions/runs/50098836695",
}, {
	sha256: "253afb1eb6a5114f646ec9a1e687958d54ad9456bd012b6f2c3e743cae7bf656", platform: "darwin/amd64", variant: "local", runURL: "https://github.com/shady2k/nocx/actions/runs/50098836695",
}, {
	sha256: "9a70e6d6b45b6931a5bd36ab4d595ada71196b7776d029129ec4101b85073130", platform: "darwin/arm64", variant: "local", runURL: "https://github.com/shady2k/nocx/actions/runs/50098836695",
}}

func knownIncompatibleHelper(hash string, artifacts []struct {
	sha256   string
	platform string
	variant  string
	runURL   string
},
) bool {
	if hash == "" {
		return false
	}
	for _, artifact := range artifacts {
		if hash == artifact.sha256 {
			return true
		}
	}
	return false
}

func (h helperPaneClient) tokenizedInputUnsupported() bool {
	return knownIncompatibleHelper(h.client.BuildHash(), incompatibleHelperArtifacts)
}

func (h helperPaneClient) AccessBump(ctx context.Context, _ string, above uint64) (uint64, error) {
	result, err := h.client.AccessBump(ctx, h.id, above)
	if err != nil {
		return 0, err
	}
	return result.Epoch, nil
}

func (h helperPaneClient) Snapshot(ctx context.Context, _ string) (proto.SnapshotResult, error) {
	return h.client.Snapshot(ctx, h.id)
}

func (h helperPaneClient) Target(ctx context.Context, _ string, p proto.TargetParams) (proto.TargetResult, error) {
	p.Session = proto.HostSessionID{Generation: proto.GenerationID(h.id.Generation), Session: h.id.Session}
	return h.client.Target(ctx, p)
}

func (h helperPaneClient) Intent(ctx context.Context, _ string, p proto.IntentParams) (proto.IntentResult, error) {
	p.Session = proto.HostSessionID{Generation: proto.GenerationID(h.id.Generation), Session: h.id.Session}
	return h.client.Intent(ctx, p)
}

func (h helperPaneClient) IntentStatus(ctx context.Context, _ string, tokenID string) (proto.IntentStatusResult, error) {
	return h.client.IntentStatus(ctx, h.id, tokenID)
}

// AccessEpoch answers the epoch the pane's controller must present with its
// next intent (nocx-zg3k3.3.1), read from the helper that holds the pane.
//
// IT IS A SNAPSHOT AND NOT A GUESS. session.snapshot is the op that reports the
// epoch (spec §6.1, snapshots.go's own AccessEpoch), and it is the only one:
// nothing on the coordinator side may derive the number, because the session
// and its epoch live in the helper and the coordinator would then hold a second
// opinion about a value it cannot see. The cost is one helper round trip at
// open, paid once per pane, which is what makes a renderer able to type at all.
func (p *paneScreen) AccessEpoch(ctx context.Context, sessionID string) (uint64, error) {
	c, id, err := p.owner(ctx, sessionID)
	if err != nil {
		return 0, err
	}
	snap, err := c.Snapshot(ctx, id)
	if err != nil {
		return 0, err
	}
	return snap.AccessEpoch, nil
}

// Intent sends structured input to the helper that owns the pane. The helper's
// session.intent owner applies the access epoch and encodes against the
// program's current terminal modes; this coordinator never produces PTY bytes.
func (p *paneScreen) Intent(ctx context.Context, sessionID string, params proto.IntentParams) (proto.IntentResult, error) {
	c, id, err := p.owner(ctx, sessionID)
	if err != nil {
		return proto.IntentResult{}, err
	}
	params.Session = proto.HostSessionID{Generation: proto.GenerationID(id.Generation), Session: id.Session}
	params.Interactive = true
	return c.Intent(ctx, params)
}

// paneReplay is the calibration replay, over the LOCAL helper.
//
// It is the local daemon and not the pane's own helper — a stored set belongs
// to no session, and the owner's decision is that this machine's helper is what
// answers (the alternative would be asking a remote host to replay a file it
// does not have).
type paneReplay struct {
	local *localHelperOpener
}

var _ agentcapture.Replay = paneReplay{}

// Replay feeds a capture's bytes to the helper's PTY-less emulator.
//
// The context is the caller's: the two callers are the calibration RPC handlers
// and a settings poll, both of which can be abandoned, and the helper supports
// cancelling an operation it is in the middle of.
func (p paneReplay) Replay(ctx context.Context, header agentcapture.Header, chunks []agentcapture.Chunk, through []int) ([]paneview.Frame, error) {
	c, _, err := p.local.connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("replay a capture on this machine's helper: %w", err)
	}
	data := make([][]byte, len(chunks))
	for i, ch := range chunks {
		data[i] = ch.Data
	}
	frames, err := c.Replay(ctx, header.Cols, header.Rows, data, through)
	if err != nil {
		// The reader's sentence, not the wire's: a capture too large to send
		// in one request is a fact about the FILE, and saying so is the
		// difference between a person knowing to trim it and a person
		// watching a refusal they cannot act on.
		if errors.Is(err, helperclient.ErrRequestTooLarge) {
			return nil, fmt.Errorf("this capture is larger than one replay request can carry: %w", err)
		}
		return nil, err
	}
	return frames, nil
}

func screenRowOffsetFromInt(value int) (uint64, error) {
	if value < 0 {
		return 0, fmt.Errorf("app: screen row offset is negative: %d", value)
	}
	return uint64(value), nil
}
