package ghostty

/*
#cgo CFLAGS: -DGHOSTTY_STATIC

// The archive per target, chosen by build constraint — the layout cmd/vtfetch
// publishes (build/libghostty-vt/vendor/<target>), which is gitignored build
// output and is materialised by `make vt-archives` before anything links it.
//
// ONE TARGET HAS TWO ARCHIVES, selected by build constraint because the target
// a helper is FOR is not something a compiler can be asked: the shipped helper
// runs on a host nobody knows and is cross-compiled with the pinned Zig's musl
// triple by `make helpers`, while every ordinary build here — go test,
// golangci-lint, CI — is the host's glibc compiler. Each links the archive the
// manifest names for that target. The musl side is the OPT-IN, `vtmusl`, so the
// many untagged builds are the ones the native toolchain builds for, and the
// helper states the target it is being made for where it is made.
//
// Measured rather than assumed (2026-09-13, this tree): untagged and native
// links vendor/linux-amd64-gnu, and `make helpers` with -tags vtmusl links
// vendor/linux-amd64. The gnu archive does still link under the musl triple
// today, so the constraint is not a workaround for a link that fails — it is
// what keeps the helper on the bytes pinned for the host it will run on, and
// what gives the musl archives in the manifest a consumer at all.
#cgo linux,amd64,vtmusl CFLAGS: -I${SRCDIR}/../../../build/libghostty-vt/vendor/linux-amd64/include
#cgo linux,amd64,vtmusl LDFLAGS: ${SRCDIR}/../../../build/libghostty-vt/vendor/linux-amd64/libghostty-vt.a -lm -lpthread
#cgo linux,arm64,vtmusl CFLAGS: -I${SRCDIR}/../../../build/libghostty-vt/vendor/linux-arm64/include
#cgo linux,arm64,vtmusl LDFLAGS: ${SRCDIR}/../../../build/libghostty-vt/vendor/linux-arm64/libghostty-vt.a -lm -lpthread
#cgo linux,amd64,!vtmusl CFLAGS: -I${SRCDIR}/../../../build/libghostty-vt/vendor/linux-amd64-gnu/include
#cgo linux,amd64,!vtmusl LDFLAGS: ${SRCDIR}/../../../build/libghostty-vt/vendor/linux-amd64-gnu/libghostty-vt.a -lm -lpthread
#cgo linux,arm64,!vtmusl CFLAGS: -I${SRCDIR}/../../../build/libghostty-vt/vendor/linux-arm64-gnu/include
#cgo linux,arm64,!vtmusl LDFLAGS: ${SRCDIR}/../../../build/libghostty-vt/vendor/linux-arm64-gnu/libghostty-vt.a -lm -lpthread
#cgo darwin,amd64 CFLAGS: -I${SRCDIR}/../../../build/libghostty-vt/vendor/darwin-amd64/include
#cgo darwin,amd64 LDFLAGS: ${SRCDIR}/../../../build/libghostty-vt/vendor/darwin-amd64/libghostty-vt.a
#cgo darwin,arm64 CFLAGS: -I${SRCDIR}/../../../build/libghostty-vt/vendor/darwin-arm64/include
#cgo darwin,arm64 LDFLAGS: ${SRCDIR}/../../../build/libghostty-vt/vendor/darwin-arm64/libghostty-vt.a

#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
)

// maxGraphemeCodepoints bounds the stack buffer a grapheme cluster is read
// into. A cluster longer than this is read again into an exactly-sized buffer
// rather than truncated: a silently clipped cluster is a wrong screen, and the
// library reports the required size instead of hiding the overflow.
const maxGraphemeCodepoints = 16

// maxEncodedKey bounds the stack buffer one key event is encoded into. Escape
// sequences are short by construction; the library reports the required size
// when one is not, and the caller retries into an exactly-sized buffer.
const maxEncodedKey = 128

// maxEncodedPaste bounds the stack buffer one paste is encoded into. A paste is
// arbitrarily long, so this is a first attempt rather than a limit: the library
// reports the required size and the caller retries into an exactly-sized
// buffer. It is the size that covers a line or two of pasted text — the common
// case at a prompt — without a heap allocation.
const maxEncodedPaste = 256

// maxEncodedMouse bounds the stack buffer one mouse event is encoded into. A
// mouse sequence is a fixed prefix, two numbers and a terminator — the numbers
// cannot exceed the grid, which is at most five digits — so this is a bound
// rather than an estimate, and the retry exists only so that a library that one
// day encodes something longer is answered with bytes instead of a failure.
const maxEncodedMouse = 32

// maxEncodedFocus bounds the stack buffer one focus report is encoded into.
// CSI I and CSI O are three bytes; the bound is written with room to spare for
// the same reason as the mouse event's.
const maxEncodedFocus = 16

// The program's own DEC private modes this adapter asks about. They are named
// here rather than written at the call sites because the number IS the
// protocol, and a call site reading `t.mode(2004)` says nothing about what 2004
// is.
const (
	// modeFocusEvent is DEC private mode 1004: the program asks to be told when
	// the terminal's window gains and loses focus.
	modeFocusEvent = 1004
	// modeBracketedPaste is DEC private mode 2004: the program asks for pastes
	// to be wrapped in the bracketed-paste sequences.
	modeBracketedPaste = 2004
	// modeSynchronizedOutput is DEC private mode 2026: the program holds the
	// screen while it draws a complete frame, so nobody is shown the
	// half-drawn state between clearing the screen and painting it
	// (nocx-1ebrs.33).
	modeSynchronizedOutput = 2026
)

// The grid reference's coordinate spaces, named once because every call
// site reads better as the space it means than as the enum it passes. The
// numbers are the pinned ABI's (include/ghostty/vt/point.h): a tag is an
// enum value, not a guess.
const (
	pointActive  = C.GHOSTTY_POINT_TAG_ACTIVE
	pointHistory = C.GHOSTTY_POINT_TAG_HISTORY
	// pointScreen spans the history and the active area as one space, which
	// is the only one a tracked row can always be named in: a reflow or a
	// scroll may carry it from either into the other (rowTrack.Row).
	pointScreen = C.GHOSTTY_POINT_TAG_SCREEN
)

// terminal is one libghostty-vt terminal. It is the only implementation of
// emulator.Terminal in the tree, and it owns the upstream handle for its whole
// life: nothing outside this package can name, copy or free it.
//
// # Every field is guarded by mu, from the moment New returns
//
// CONSTRUCTION IS THE EXEMPTION, AND IT IS NOT A LOCK. New fills these fields,
// sizes the terminal and installs its callbacks before the value is handed to
// anybody, so no other goroutine can observe a half-built terminal and there is
// nothing for a mutex to exclude. (The registry entry is taken before the
// callbacks are installed, because the callbacks need the handle; a callback
// firing during construction would run on this same goroutine and append to
// t.replies or t.effects without a lock, which is why the ordering is written
// down here rather than left to be re-derived.)
//
// From then on, every field is under mu, and ADR-0065 point 3 requires exactly
// that. There are three reasons it is a mutex rather than a convention:
//
//   - The library is not reentrant. A grid reference dies at the next mutating
//     call, so a read that yielded to a write would read a cell that no longer
//     exists.
//   - A runtime reads a row while a reader goroutine ingests the program's
//     output, and neither should have to coordinate with the other.
//   - The effect callbacks run SYNCHRONOUSLY inside the call that is holding mu,
//     on the same goroutine. They therefore take no lock: taking mu inside them
//     would deadlock on the first reply, and writing t.replies without one is
//     safe precisely because the holder is the only writer.
type terminal struct {
	mu sync.Mutex
	// t is the upstream handle, and it is nil exactly when the terminal is
	// closed. Every method checks it under mu rather than holding a separate
	// closed flag, so there is no state in which one is true and the other is
	// not.
	t   C.GhosttyTerminal
	enc C.GhosttyKeyEncoder
	// menc is the mouse encoder. It is kept for the terminal's whole life
	// rather than allocated per event because an encoder holds the state the
	// port must NOT: the terminal's tracking mode and output format are
	// re-derived from the terminal before every event, so nothing the PROGRAM
	// did can go stale between two calls (EncodeKey's comment carries the same
	// argument for the key encoder).
	menc C.GhosttyMouseEncoder
	// id is this terminal's key in the registry the callbacks look it up by. A
	// C callback cannot carry a Go pointer, so it carries a number instead.
	id   uintptr
	geom emulator.Geometry
	// Row extraction reuses only its geometry-sized starting buffers under mu.
	// Retry buffers stay local, so an exceptional cluster cannot enlarge retained
	// scratch. No returned cell or string aliases either buffer.
	activeScratch rowScratch
	damage        frameDamage
	// replies holds what the program asked to be written back to the PTY. See
	// the struct doc: only the goroutine holding mu writes it, and the bytes in
	// it are already copied out of the library's borrowed memory.
	replies []byte
	// effects holds the non-visual effects the program's output produced, in
	// the order they arrived. It is written by the effect callbacks under the
	// same rule as replies — the goroutine holding mu is the only writer — and
	// is drained whole by Effects.
	effects []emulator.Effect
	// streamOffset counts every PTY output byte ever ingested by this terminal.
	// Prompt-boundary effects use it to name the exact byte position through B.
	streamOffset uint64
	// fenceIdx is the render fence scanner's position in the fence sequence:
	// how many bytes of it the stream has matched (0 is between sequences,
	// which is why the zero value needs no initialisation), and fenceNonce
	// holds the nonce bytes matched so far. The scanner is pure state — it
	// never holds a byte back from the library, and nothing is fed twice; see
	// fence.go for the shape it matches and why the match lives in this
	// adapter at all.
	fenceIdx                  int
	fenceNonce                [64]byte
	recoveryIdx               int
	recoveryNonce             [64]byte
	commandSnapshotIdx        int
	commandSnapshotCollecting bool
	commandSnapshotOverflow   bool
	commandSnapshotPayload    []byte
	commandSnapshotNonce      string
	commandSnapshotPending    []string
	// outputMarkIdx is the output-start mark scanner's own position
	// (output_mark.go), tracked alongside fenceIdx in the same pass over
	// the bytes (scanMarkers): the two sequences share a five-byte prefix
	// and diverge at the sixth, so both need to see every byte in order to
	// stay correct, regardless of which one (if either) a byte ends up
	// completing.
	outputMarkIdx int
	// promptBoundaryIdx scans the untrusted OSC 133 B prompt observation.
	promptBoundaryIdx int
	// eraseIdx is the clear-boundary scanner's own position (erase.go): ED3,
	// `ESC [ 3 J`. Its prefix (ESC `[`) does not overlap the fence's or the
	// output mark's (ESC `]`), so it needs no shared divergence point with
	// them — it is tracked in the same pass over the bytes purely because
	// scanMarkers is the one place bytes are scanned at all.
	eraseIdx int
	// eraseDisplayIdx scans for ED2 alone (erase.go, nocx-2v80t.7).
	eraseDisplayIdx int
	// altExit scans for the switch back from the alternate screen, a split
	// point for the departure measurement (altscreen.go, nocx-2v80t.6).
	altExit altExitScan
	// departed holds the rows that left the screen, captured at the instant
	// of their departure during Ingest and drained whole by DepartedRows. It
	// follows the replies/effects rule: the goroutine holding mu is the only
	// writer, and everything in it was already copied out of the library.
	departed []emulator.Row
	// departedFrontier is the port's monotonic count of rows copied into the
	// departed stream. Draining the stream does not move this frontier; a
	// history-erased callback uses it as the captured prefix, not the length of
	// the currently pending slice.
	departedFrontier uint64
	// historyCapture is the coordinate translation for one mutating library
	// call: history pages pruned earlier in that call shift later callback
	// spans left, while rows at or beyond baseRows first entered history in
	// this call. The callback must not confuse those fresh rows with history
	// already copied at an earlier boundary.
	historyCapture struct {
		active     bool
		baseRows   int
		owedRows   int
		prunedRows int
		frontier   uint64
		erased     bool
	}
	// departedErr is the first read failure a capture hit, handed to the
	// caller with the rows that were read: a report with a hole in it is the
	// caller's to judge, not this adapter's to pass off as whole.
	departedErr error
	// readScreen and readDepth are the two reads the departure capture takes,
	// held as fields rather than calls so a test can make one fail: the
	// torn-measurement path is otherwise unreachable (the library does not
	// fail a read on request) and a path that cannot be tested is how a silent
	// skip survives (nocx-2v80t.3.9). New sets both to the real reads, they
	// take no lock of their own (the capture already holds mu), and nothing
	// outside a test writes them.
	readScreen func() (emulator.Screen, error)
	readDepth  func() (int, error)
	// sb is the scrollback baseline of each buffer, indexed by
	// emulator.Screen: how many history rows that buffer had when last
	// measured, and whether it has been measured at all. Departures are the
	// growth of a buffer's own baseline, so an alternate-screen excursion
	// never mistakes the primary's restored history for new rows, and rows
	// that left during the excursion itself are reported at the buffer's
	// next measurement. New seeds the primary's baseline, because a fresh
	// terminal's zero history is a real measurement; the alternate screen's
	// stays invalid until first read.
	sb [2]sbBaseline
	// tracked is every tracked grid reference this terminal has handed out and
	// not yet had freed, keyed by its own handle. TrackRow adds to it,
	// (*rowTrack).Release removes from it, and release (Close's own) frees
	// whatever is left: a caller that forgets to release one, or one still
	// held when the session ends, must not outlive the terminal that made it
	// meaningless — ghostty_tracked_grid_ref_free is safe to call after the
	// terminal that created the reference is gone, but nothing else is safe
	// to call it TWICE, which is why release clears this map rather than
	// leaving it for a (*rowTrack).Release that may still arrive after: that
	// arrival finds t.t nil and does nothing (see (*rowTrack).Release).
	tracked map[C.GhosttyTrackedGridRef]struct{}
}

// sbBaseline is one buffer's scrollback at its last measurement. valid is
// false exactly when the count is not a measurement — before the first read,
// or after a reflow this adapter could not observe (a resize of the buffer
// the resize did not leave active, whose history it cannot read).
type sbBaseline struct {
	rows  int
	valid bool
	// torn is true when a measurement FAILED: the count left behind is not a
	// measurement, and the rows that left the screen in that feed are unread.
	// The next measurement must REPORT that span as a gap rather than
	// re-baseline over it in silence (noteDepartedLocked) — silence about rows
	// a consumer never received is indistinguishable from a feed that scrolled
	// nothing, and only one of the two is true.
	torn bool
	// owed is how many rows at the TOP of the screen a growing pane pulled
	// back out of the scrollback. Every row in the history was reported when
	// it got there — it scrolled off, or a shrink reflowed it off
	// (nocx-2v80t.3.41) — so when the screen scrolls one of these off again
	// the depth grows by the same row, which is the SAME leave and not a new
	// one: the debt is paid before any growth is reported, and a consumer's
	// absolute row space never sees a row twice. It is also what
	// ReportedRowsOnScreen answers, because a consumer reading the screen as
	// rows still to come must skip exactly these.
	owed int
	// screenRows is the screen height this baseline was measured at, and
	// hidden says a resize while the OTHER buffer was active left it
	// unmeasured (rebaselineLocked). Together they are what a shrink pushed
	// off this buffer's screen while nobody could measure it: a shrink by N
	// rows moves up to N of its top rows into its history, rows that left
	// the screen and are reported at its next measurement (nocx-2v80t.6).
	screenRows int
	hidden     bool
}

var (
	regMu sync.Mutex
	// reg maps a callback handle to the terminal that owns it. Handles are
	// minted from 1 so that a zero handle is obviously not one.
	reg            = map[uintptr]*terminal{}
	nextID uintptr = 1
)

// register takes a handle for t and records it. The handle is a number the C
// side passes back to the callbacks; it is never a Go pointer, because cgo
// forbids one crossing into C and the library stores it for the terminal's
// whole life.
func register(t *terminal) uintptr {
	regMu.Lock()
	defer regMu.Unlock()
	id := nextID
	nextID++
	reg[id] = t
	return id
}

func unregister(id uintptr) {
	regMu.Lock()
	defer regMu.Unlock()
	delete(reg, id)
}

func lookup(id uintptr) *terminal {
	regMu.Lock()
	defer regMu.Unlock()
	return reg[id]
}

// New creates a terminal of the given geometry.
//
// The returned value owns everything the call allocated: [emulator.Terminal]
// .Close releases the terminal, its two encoders and its registry entry, and
// there is no other way to reach them.
func New(g emulator.Geometry) (emulator.Terminal, error) {
	if !g.Valid() {
		return nil, fmt.Errorf("ghostty: %w: %dx%d cells, %dx%d px", emulator.ErrOutOfRange,
			g.Cols, g.Rows, g.CellWidthPx, g.CellHeightPx)
	}
	var handle C.GhosttyTerminal
	if r := C.ghostty_terminal_new(nil, &handle, C.uint16_t(g.Cols), C.uint16_t(g.Rows)); r != C.GHOSTTY_SUCCESS {
		return nil, resultError("terminal_new", r)
	}
	t := &terminal{t: handle, geom: g}
	// The departure capture's two reads, wired once: they are fields so a test
	// can make a read fail and pin the torn-measurement path, which the
	// library itself never fails on request (see the fields' own comment).
	t.readScreen, t.readDepth = t.screenLocked, t.scrollbackLocked
	// A fresh terminal is on the primary screen with no history, and both
	// facts are measured rather than assumed: seeding the baseline here is
	// what lets the FIRST feed report its departures instead of silently
	// becoming one.
	t.sb[0] = sbBaseline{valid: true}
	t.id = register(t)
	if err := t.install(g); err != nil {
		// release and not a hand-rolled free: install owns three handles by the
		// time it can fail (the terminal, the key encoder, the mouse encoder),
		// and the path that has to remember all three is the path that
		// eventually forgets one.
		t.release()
		return nil, err
	}
	return t, nil
}

// setScrollbackBudget applies the library's two retention limits: a byte
// limit for the scrollback's cell storage and a limit in physical lines.
// Neither is a Go value the library can be handed directly, and each is a
// POINTER because that is the library's shape — a NULL value removes that
// limit, which is how install() leaves a session's history whole — so a nil
// argument here means "no limit" and both options are named in this function
// and nowhere else.
//
// A budget is a caller's decision, not a default to be inherited (see
// install's own comment for what inheriting the library's cost), and a test
// about the boundary states the one it means through this.
func (t *terminal) setScrollbackBudget(maxBytes, maxLines *uint64) error {
	var bytes, lines C.size_t
	var bytesPtr, linesPtr unsafe.Pointer
	if maxBytes != nil {
		bytes = C.size_t(*maxBytes)
		bytesPtr = unsafe.Pointer(&bytes)
	}
	if maxLines != nil {
		lines = C.size_t(*maxLines)
		linesPtr = unsafe.Pointer(&lines)
	}
	if r := C.ghostty_terminal_set(t.t, C.GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_BYTES, bytesPtr); r != C.GHOSTTY_SUCCESS {
		return resultError("scrollback_max_bytes", r)
	}
	if r := C.ghostty_terminal_set(t.t, C.GHOSTTY_TERMINAL_OPT_SCROLLBACK_MAX_LINES, linesPtr); r != C.GHOSTTY_SUCCESS {
		return resultError("scrollback_max_lines", r)
	}
	return nil
}

// install sizes the terminal and wires its callbacks. It is separate from New
// so that every failure after the handle exists goes down one path that frees
// it — release — rather than four that must each remember what was allocated
// before them.
func (t *terminal) install(g emulator.Geometry) error {
	// The pixel size is part of the geometry a program can ask about (XTWINOPS,
	// and mode 2048's in-band reports), and ghostty_terminal_new takes only the
	// cell grid. A resize that does not change the grid still applies it — the
	// library documents that — so this is a resize rather than a second way to
	// construct a terminal.

	// THE SESSION'S HISTORY IS NOT THE LIBRARY'S TO DELETE (nocx-2v80t.3.9).
	//
	// DepartedRows reads the rows that left the screen out of the buffer's
	// scrollback depth, and the port's contract is one report per row, for as
	// long as the session lives. A retention budget destroys the history that
	// depth is measured against: the library prunes whole pages once the
	// budget is reached, the depth read after the feed is then below its
	// baseline, and the feed's own departures and the pruned pages land in one
	// count no scalar separates — so the feed is a hole to the consumer
	// (noteDepartedLocked's prune branch) and, when the prune is smaller than
	// the feed's growth, the count drifts and rows are skipped with no hole at
	// all (the residual hole emulator.Terminal.DepartedRows names).
	//
	// Nothing configured a budget before this: ghostty_terminal_new's nil
	// options left the library's own in force, and that default is small in
	// the terms that decide this. It saturates at about 80k cells, so the
	// DEPTH it retains depends on the pane's width — measured: 1073 rows at 80
	// columns, 873 at 100, 673 at 120, 573 at 148 — and a wide pane reaches it
	// after a few hundred lines. At the e2e transcript's pane the seventh
	// command of ten crossed it: one 2108-byte feed carrying a whole command's
	// output, depth 581 -> 329, and every row of that command was gone from
	// the transcript (nocx-2v80t.3.9).
	//
	// Both limits are therefore cleared: the history a session's departures
	// are read out of lives as long as the session does, which is what the
	// owner's decision already assumed when it made ghostty's scrollback the
	// only buffer the helper keeps. A budget stays expressible
	// (setScrollbackBudget) and the capture stays honest for one that prunes
	// anyway; what cannot stand is a budget nobody chose deleting history
	// behind the reader. Its memory is the library's to compress in place —
	// ghostty_terminal_compress changes storage, never contents.
	if err := t.setScrollbackBudget(nil, nil); err != nil {
		return err
	}
	if r := C.ghostty_terminal_resize(t.t, C.uint16_t(g.Cols), C.uint16_t(g.Rows),
		C.uint32_t(g.CellWidthPx), C.uint32_t(g.CellHeightPx)); r != C.GHOSTTY_SUCCESS {
		return resultError("terminal_resize", r)
	}
	if r := C.nocxInstall(t.t, C.uintptr_t(t.id)); r != C.GHOSTTY_SUCCESS {
		return resultError("terminal_set", r)
	}
	var enc C.GhosttyKeyEncoder
	if r := C.ghostty_key_encoder_new(nil, &enc); r != C.GHOSTTY_SUCCESS {
		return resultError("key_encoder_new", r)
	}
	t.enc = enc
	var menc C.GhosttyMouseEncoder
	if r := C.ghostty_mouse_encoder_new(nil, &menc); r != C.GHOSTTY_SUCCESS {
		return resultError("mouse_encoder_new", r)
	}
	t.menc = menc
	return nil
}

// nocxGoWritePty is the program's replies arriving from the library. It is
// called synchronously from inside Ingest or Resize, on the goroutine that
// holds the terminal's lock, and the bytes it is handed die when the parser
// that produced them returns — which is why they are copied here and nowhere
// else (ADR-0065 point 3).
//
//export nocxGoWritePty
func nocxGoWritePty(handle C.uintptr_t, data *C.uint8_t, n C.size_t) {
	t := lookup(uintptr(handle))
	if t == nil {
		return
	}
	t.replies = append(t.replies, copyBorrowed(data, n)...)
}

func (t *terminal) Geometry() (emulator.Geometry, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return emulator.Geometry{}, emulator.ErrClosed
	}
	return t.geom, nil
}

func (t *terminal) Resize(g emulator.Geometry) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	if !g.Valid() {
		return nil, fmt.Errorf("ghostty: %w: %dx%d cells, %dx%d px", emulator.ErrOutOfRange,
			g.Cols, g.Rows, g.CellWidthPx, g.CellHeightPx)
	}
	// Resize callbacks may extract rows at either geometry. Drop their scratch
	// on every exit so a wide former screen is not retained by a narrow one.
	defer func() {
		t.activeScratch = rowScratch{}
		t.damage.release()
	}()
	// The depth either side of the resize is the debt: a taller screen fills
	// itself out of history — the depth shrinks by the rows it took — and
	// those rows must not be reported as departures when they leave the
	// screen a second time. BOTH readings must be the same buffer's, and the
	// debt may only be what the refill could have put back.
	before, beforeErr := t.scrollbackLocked()
	beforeScreen, beforeScreenErr := t.screenLocked()
	beforeRows := t.geom.Rows
	oldGeometry := t.geom
	// Where the cursor stood, and how long the report was, before the
	// library moved anything: what a same-width shrink takes off the top of
	// the primary moves the cursor up by exactly as many rows (see below).
	beforeCursor, beforeCursorErr := t.cursorLocked()
	reportedBefore := len(t.departed)
	t.beginHistoryCaptureLocked()
	// A resize visits both page lists, but the effect does not identify the
	// list that owns its span. The HISTORY reader names the active list, so a
	// callback on an alternate-screen resize could otherwise copy primary
	// rows out of the alternate buffer. Resize's existing per-buffer ledger
	// handles the hidden primary; only install the copier when primary is
	// active and therefore matches the HISTORY read path.
	if beforeScreenErr != nil || beforeScreen != emulator.ScreenPrimary {
		t.historyCapture.active = false
	}
	t.geom = g // callbacks during resize read rows at the geometry being applied
	if r := C.ghostty_terminal_resize(t.t, C.uint16_t(g.Cols), C.uint16_t(g.Rows),
		C.uint32_t(g.CellWidthPx), C.uint32_t(g.CellHeightPx)); r != C.GHOSTTY_SUCCESS {
		// The geometry in force is the one the library refused to leave, so
		// nothing here changes: a refused resize leaves the previous size
		// standing on both sides of the port.
		t.historyCapture.active = false
		t.historyCapture.erased = false
		t.geom = oldGeometry
		return nil, resultError("terminal_resize", r)
	}
	t.historyCapture.active = false
	// A resize reflows, and reflow rewrites history's line breaks: the rows
	// it reshapes did not leave the screen, so the departure baseline is
	// taken again rather than let a reflowed count read as departures.
	t.rebaselineLocked(beforeRows)
	if after, aerr := t.scrollbackLocked(); aerr == nil {
		if screen, serr := t.screenLocked(); serr == nil {
			base := &t.sb[sbIndex(screen)]
			// A REFILL is the only thing that may owe departures: the screen
			// gained rows and took them out of history, and those rows were
			// reported when they first left. The difference of two buffers'
			// depths measures nothing, so a screen that is not the one the
			// reading was taken on owes nothing; and the debt is capped by
			// what the reflow could put back — the rows the screen gained.
			// A larger shrink of the depth is not a refill (a rewrap of
			// history's own line breaks, an erase, a switch), and charging it
			// would swallow a command's own departures: the frozen count that
			// hands one command's rows to the next block (nocx-2v80t.3.9).
			sameBuffer := beforeErr == nil && beforeScreenErr == nil && screen == beforeScreen
			// THE PRIMARY'S OWN PUSH, MEASURED BY ITS CURSOR (nocx-zg3k3.23).
			// A resize shrinks both buffers, and the alternate one has no
			// history: the rows a shrink takes off its top are erased through
			// the same history-erased callback a primary retention prune
			// uses, naming no buffer. Read as the primary's, they were the
			// newest history rows reported a second time. At an unchanged
			// width nothing re-wraps, so every row that leaves the primary's
			// top moves the cursor up one row, and nothing else does: that
			// shift bounds what this shrink may report, from the callback's
			// copy and from the depth alike. Unbounded (-1) when the width
			// changed or the cursor cannot be read.
			pushBound := -1
			if afterCursor, err := t.cursorLocked(); err == nil && beforeCursorErr == nil &&
				sameBuffer && screen == emulator.ScreenPrimary && g.Cols == oldGeometry.Cols && g.Rows < beforeRows {
				pushBound = max(beforeCursor.Y-afterCursor.Y, 0)
				if excess := len(t.departed) - reportedBefore - pushBound; excess > 0 {
					// The callback copied rows the primary never pushed: the
					// oldest of what it copied in this resize, ahead of any
					// genuinely pushed rows, which are the newest.
					t.departed = append(t.departed[:reportedBefore], t.departed[reportedBefore+excess:]...)
					t.departedFrontier -= uint64(excess)
				}
			}
			switch grew := g.Rows - beforeRows; {
			case !base.valid || !sameBuffer:
			case grew > 0 && before > after:
				_ = grew
				// The screen grew and took its new rows out of history: the
				// depth shrank by what the refill pulled back, and each of
				// those rows was reported when it first left. A refill can
				// only return the rows the screen gained — and only rows the
				// consumer has ALREADY BEEN HANDED may be owed. A row the
				// refill pulled back that is still in the pending report has
				// not been reported at all yet, so charging a debt for it
				// cancels a departure nobody received, and the debt then eats
				// the NEXT interval's own rows: the frozen departure count
				// that hands one command's rows to the next block
				// (nocx-2v80t.3.9). The pending report holds the newest
				// departures, and the refill takes the newest history rows,
				// so the overlap is the smaller of the two.
				refill := min(before-after, grew)
				// The refill takes the NEWEST history rows, and the pending
				// report holds the newest departures: a row the refill put
				// back on the screen is still in that report, where it no
				// longer belongs — it has not left the screen at all. Left
				// there it is handed over AND reported again when it leaves,
				// which shifts every later interval by the refill's size
				// (measured: one 26-row pane grown to 40 hands each command
				// the previous command's last 14 rows, nocx-2v80t.3.9).
				if back := min(refill, len(t.departed)); back > 0 {
					t.departed = t.departed[:len(t.departed)-back]
					refill -= back
				}
				// What is left was handed over when it went into history —
				// every row there was, whether it scrolled off or a shrink
				// reflowed it off (below) — so each owes the departure it
				// will not report again.
				base.owed += refill
			case grew < 0 && after+t.historyCapture.prunedRows > before:
				// The screen shrank and reflowed its top rows INTO history:
				// they have left the screen as surely as a scrolled row has,
				// and they are on no later screen either, so a consumer that
				// keeps what leaves is told now or never. Not reporting them
				// is how a block lost its row: measured on the
				// transcript-budget e2e, a pane going 28 -> 27 rows between a
				// command's output and its fence, and transcript-0151-074 was
				// neither streamed nor on the closing screen
				// (nocx-2v80t.3.41). The top rows are the oldest: the ones a
				// refill had pulled back were reported already and only pay
				// their debt back, the rest are the newest history rows now
				// and depart. Bounding the push by what the depth grew keeps
				// a rewrap of history's own line breaks out of it
				// (nocx-2v80t.3.9).
				pushed := min(-grew, after+t.historyCapture.prunedRows-before)
				if pushBound >= 0 {
					pushed = min(pushed, pushBound)
				}
				again := min(pushed, base.owed)
				base.owed -= again
				fresh := pushed - again
				callbackRows := int(t.departedFrontier - t.historyCapture.frontier)
				if callbackRows > fresh {
					t.failDeparted(fmt.Errorf("ghostty: history-erased callback captured %d rows beyond %d resize departures", callbackRows, fresh))
					fresh = 0
				} else {
					fresh -= callbackRows
				}
				if fresh > 0 {
					t.captureDepartedLocked(after-fresh, after)
				}
			}
			// A debt larger than the screen it sits on is not a refill at
			// all: at most the screen's own rows can be rows that were
			// already reported and are on it again.
			if base.owed > g.Rows {
				base.owed = g.Rows
			}
		}
	}
	t.historyCapture.erased = false
	return t.takeReplies(), nil
}

func (t *terminal) Ingest(b []byte) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	t.ingestLocked(b)
	return t.takeReplies(), nil
}

// ingestLocked feeds b to the library through the marker scanner. The
// invariant is the feed, not the scan: every byte reaches vt_write exactly
// once, in arrival order, whether or not a marker is in it. The only thing a
// marker changes is WHERE the feed splits — the bytes up to and including
// its terminating BEL go in, it is sighted against the screen as it stands
// at that instant, and only then do the bytes after it go in. A chunk with
// no marker costs exactly one vt_write, and a marker that straddles two
// chunks costs nothing at all: the scanner's state is a byte position, not a
// buffer of withheld input.
func (t *terminal) ingestLocked(b []byte) {
	for start := 0; start < len(b); {
		n, kind := t.scanMarkers(b[start:])
		if n > 0 {
			t.beginHistoryCaptureLocked()
			C.ghostty_terminal_vt_write(t.t, (*C.uint8_t)(unsafe.Pointer(&b[start])), C.size_t(n))
			t.historyCapture.active = false
			t.noteDepartedLocked()
			t.historyCapture.erased = false
		}
		switch kind {
		case markKindFence:
			t.sightFence()
		case markKindRecovery:
			t.sightRecovery()
		case markKindOutputMark:
			t.sightOutputMark()
		case markKindPromptBoundary:
			t.effects = append(t.effects, emulator.Effect{
				Kind:         emulator.EffectPromptBoundary,
				StreamOffset: t.streamOffset + uint64(start+n),
			})
		case markKindClearBoundary:
			t.sightEraseSavedLines()
		case markKindEraseDisplay:
			t.sightEraseDisplay()
		case markKindCommandSnapshot:
			// The bounded payload was validated by scanCommandSnapshotByte.
		}
		t.publishPendingCommandSnapshot()
		start += n
	}
	t.streamOffset += uint64(len(b))
}

// sightRecovery appends a private recovery-marker sighting. The raw nonce is
// consumed only by sessionruntime's private matcher and is never a renderer effect.
func (t *terminal) sightRecovery() {
	nonce := append([]byte(nil), t.recoveryNonce[:]...)
	t.effects = append(t.effects, emulator.Effect{Kind: emulator.EffectRecoverySighting, Body: nonce})
}

// markKind is which sighted marker scanMarkers found, if any.
type markKind int

const (
	markKindNone markKind = iota
	markKindFence
	markKindRecovery
	markKindOutputMark
	markKindPromptBoundary
	markKindClearBoundary
	// markKindAltExit needs nothing sighted: the split itself is the point,
	// since the chunk it ends is measured on its own (altscreen.go).
	markKindAltExit
	markKindEraseDisplay
	markKindCommandSnapshot
)

// scanMarkers advances the fence scanner (fence.go), the output-mark scanner
// (output_mark.go) and the clear-boundary scanner (erase.go) together, byte
// by byte, and answers how many bytes of b may be fed to the library before
// ANY of them completes — whichever comes first — and which one that was.
//
// The fence and the output mark share a five-byte prefix (ESC ] 1 3 3) and
// diverge at the sixth ('7' for the fence, ';' for the output mark); the
// clear boundary's prefix is ESC `[`, which shares only the leading ESC with
// the other two. All three are scanned in one pass rather than as
// independent scans of the same slice, for the reason the fence/output-mark
// pair already states: a second, independent scan would advance another
// candidate's position past bytes the caller only committed the FIRST
// candidate's length to vt_write, corrupting it for the next call. Scanning
// once, updating every candidate's state from the same byte, is what keeps
// each one's position exactly as far as this scan actually returns.
func (t *terminal) scanMarkers(b []byte) (n int, kind markKind) {
	for i, c := range b {
		commandSnapshotComplete := t.scanCommandSnapshotByte(c)
		if recoveryMatches(t.recoveryIdx, c) {
			if t.recoveryIdx == recoveryLen-1 {
				t.recoveryIdx = 0
				return i + 1, markKindRecovery
			}
			if t.recoveryIdx >= len(recoveryFixed) {
				t.recoveryNonce[t.recoveryIdx-len(recoveryFixed)] = c
			}
			t.recoveryIdx++
		} else if c == recoveryFixed[0] {
			t.recoveryIdx = 1
		} else {
			t.recoveryIdx = 0
		}
		if fenceMatches(t.fenceIdx, c) {
			if t.fenceIdx == fenceLen-1 {
				t.fenceIdx = 0
				return i + 1, markKindFence
			}
			if t.fenceIdx >= len(fenceFixed) {
				t.fenceNonce[t.fenceIdx-len(fenceFixed)] = c
			}
			t.fenceIdx++
		} else if c == fenceFixed[0] {
			// The candidate dies at this byte, and the byte itself may begin
			// the next one: an ESC in the stream is always a potential fence.
			t.fenceIdx = 1
		} else {
			t.fenceIdx = 0
		}

		if outputMarkMatches(t.outputMarkIdx, c) {
			if t.outputMarkIdx == len(outputMarkFixed)-1 {
				t.outputMarkIdx = 0
				return i + 1, markKindOutputMark
			}
			t.outputMarkIdx++
		} else if c == outputMarkFixed[0] {
			t.outputMarkIdx = 1
		} else {
			t.outputMarkIdx = 0
		}

		if promptBoundaryMatches(t.promptBoundaryIdx, c) {
			if t.promptBoundaryIdx == len(promptBoundaryFixed)-1 {
				t.promptBoundaryIdx = 0
				return i + 1, markKindPromptBoundary
			}
			t.promptBoundaryIdx++
		} else if c == promptBoundaryFixed[0] {
			t.promptBoundaryIdx = 1
		} else {
			t.promptBoundaryIdx = 0
		}

		if eraseSavedLinesMatches(t.eraseIdx, c) {
			if t.eraseIdx == len(eraseSavedLinesFixed)-1 {
				t.eraseIdx = 0
				return i + 1, markKindClearBoundary
			}
			t.eraseIdx++
		} else if c == eraseSavedLinesFixed[0] {
			t.eraseIdx = 1
		} else {
			t.eraseIdx = 0
		}

		if eraseDisplayMatches(t.eraseDisplayIdx, c) {
			if t.eraseDisplayIdx == len(eraseDisplayFixed)-1 {
				t.eraseDisplayIdx = 0
				return i + 1, markKindEraseDisplay
			}
			t.eraseDisplayIdx++
		} else if c == eraseDisplayFixed[0] {
			t.eraseDisplayIdx = 1
		} else {
			t.eraseDisplayIdx = 0
		}

		// Last, so every other scanner has already taken this byte.
		if t.altExit.step(c) {
			return i + 1, markKindAltExit
		}
		if commandSnapshotComplete {
			return i + 1, markKindCommandSnapshot
		}
	}
	return len(b), markKindNone
}

// The departure capture. Rows leave one at a time, off the top, and the
// library raises no event for it: what it does give is each buffer's
// scrollback depth, and the depth grows by exactly the rows that left while
// THAT buffer was active. So the depth is read after every feed and compared
// against the buffer's own baseline — per buffer, because the depth is
// answered for the active screen (zero while the alternate screen holds the
// pane), and a comparison across buffers would read the primary's restored
// history as a departure. This is also why the check rides the feed and
// nothing else: vt_write is the only call that scrolls, and a write that
// ends on the other buffer books its rows against the buffer that lost them,
// reporting them at that buffer's next measurement.

// scrollbackLocked reads the active screen's scrollback depth: how many
// history rows sit above the active area right now.
func (t *terminal) scrollbackLocked() (int, error) {
	var n C.size_t
	if r := C.ghostty_terminal_get(t.t, C.GHOSTTY_TERMINAL_DATA_SCROLLBACK_ROWS,
		unsafe.Pointer(&n)); r != C.GHOSTTY_SUCCESS {
		return 0, resultError("scrollback_rows", r)
	}
	return int(n), nil
}

// noteDepartedLocked runs after every vt_write. The rows that left in that
// feed are history rows [h-d, h) — the NEWEST history — and they are read
// now, before anything else can move. Capture at departure is load-bearing
// twice over: eviction cannot beat the report, because the rows eviction
// takes are always older than the ones being read; and a later reflow cannot
// rewrite a row that was reported, because the copy was made while the row
// was still the terminal's own.
// What capture at departure cannot survive is the library pruning retention
// inside a feed: the feed's own departures and the pruned pages land in one
// depth reading, and that interval is flagged incomplete rather than
// reported whole.
func (t *terminal) noteDepartedLocked() {
	screen, err := t.readScreen()
	h := 0
	if err == nil {
		h, err = t.readDepth()
	}
	base := &t.sb[sbIndex(screen)]
	if err != nil {
		// The buffer's depth is unknown, so no delta can be taken: mark the
		// gap in the report rather than guess, and let the next feed
		// re-baseline from a fresh measurement — which REPORTS the span it
		// could not read rather than measuring over it, below.
		base.valid = false
		base.torn = true
		t.failDeparted(fmt.Errorf("ghostty: departed rows unmeasured: %w", err))
		return
	}
	if base.torn {
		// The measurement that failed took no count, so the rows that left the
		// screen while it was failing are unread — and they cannot be separated
		// from this feed's own departures, because both are growth in a count
		// nobody could take across the two. A gap is the honest answer and
		// silence is not: re-baselining here with no report claims the span
		// held nothing, which is how a whole feed's departures disappeared
		// while every feed after it read clean (nocx-2v80t.3.9). The count
		// still re-baselines below, so the NEXT feed measures normally.
		t.failDeparted(fmt.Errorf(
			"ghostty: departed rows unmeasured across a torn measurement (depth %d -> %d): what left the screen while the depth was unreadable cannot be read",
			base.rows, h))
	}
	d := h - base.rows
	callbackRows := uint64(0)
	if t.historyCapture.erased && t.departedFrontier >= t.historyCapture.frontier {
		callbackRows = t.departedFrontier - t.historyCapture.frontier
		d += t.historyCapture.prunedRows
	}
	if base.valid {
		if d > 0 {
			// The growth a reflow's rows make when they leave a second time
			// is not a departure: they are already reported, and their debt
			// is paid first. Only what is left after it is new output
			// leaving, and those are the newest rows of the growth.
			fresh := d
			if fresh > base.owed {
				fresh -= base.owed
				base.owed = 0
			} else {
				base.owed -= fresh
				fresh = 0
			}
			if callbackRows > uint64(fresh) {
				t.failDeparted(fmt.Errorf("ghostty: history-erased callback captured %d rows beyond %d new departures", callbackRows, fresh))
				fresh = 0
			} else {
				fresh -= int(callbackRows)
			}
			if fresh > 0 {
				t.captureDepartedLocked(h-fresh, h)
			}
		} else if d < 0 && h > 0 {
			// The history shrank without a history-erased span. The depth
			// alone cannot separate a retention prune from departures, so
			// report a hole rather than claim an empty success.
			t.failDeparted(fmt.Errorf(
				"ghostty: scrollback retention pruned during one feed (depth %d -> %d): the rows that left in that feed cannot be read",
				base.rows, h))
		}
		// A zero depth after reset or ED3 is not itself a departure
		// signal. If this same write scrolled rows before destroying them,
		// the callback has already copied that fresh span; old history is
		// skipped by its captured frontier.
		//
		// ED3 ITSELF IS SIGHTED SEPARATELY, BY SCANNING (erase.go), NOT
		// FROM THIS DELTA. A depth transition can only report an erase
		// that had something to erase — and the common case this feature
		// exists for is a short session whose live rows never scrolled
		// into history at all (depth was already 0, so ED3 leaves it at
		// 0): measured on the e2e, nocx-2v80t.3.17, where a single `echo`
		// followed by `clear` never moved the depth and a depth-based
		// signal fired for zero of the runs that mattered. The scanner
		// below fires on the SEQUENCE, not on its effect on this counter.
	}
	if !base.valid && base.hidden {
		// Resized while the other buffer was active: its depth moved by the
		// reflow as well as by what the shrinks pushed off, and only the
		// push is a departure. Bounded by the rows the screen lost, as the
		// active buffer's own shrink is in Resize, so a rewrap of history's
		// line breaks is never read as rows leaving.
		pushed := min(max(base.screenRows-t.geom.Rows, 0), max(h-base.rows, 0))
		again := min(pushed, base.owed)
		base.owed -= again
		if fresh := pushed - again; fresh > 0 {
			t.captureDepartedLocked(h-fresh, h)
		}
		// And the inverse, as Resize books it for the active buffer: a
		// growth refilled the screen from the history, rows that were
		// reported when they first left, so each owes the departure it will
		// not report again. Bounded by the rows the screen gained.
		if refill := min(max(t.geom.Rows-base.screenRows, 0), max(base.rows-h, 0)); refill > 0 {
			base.owed = min(base.owed+refill, t.geom.Rows)
		}
	}
	base.rows, base.valid, base.torn = h, true, false
	base.screenRows, base.hidden = t.geom.Rows, false
}

// captureDepartedLocked copies history rows [from, to) — the rows that just
// left — out of the terminal, in order. A read failure stops the capture:
// rows after it are ordered after it, and reading past a hole would report
// the rest as though the hole were not there.
func (t *terminal) captureDepartedLocked(from, to int) {
	var scratch rowScratch
	for y := from; y < to; y++ {
		row, err := t.historyRow(y, &scratch)
		if err != nil {
			t.failDeparted(fmt.Errorf("ghostty: departed row %d of %d..%d: %w", y, from, to, err))
			return
		}
		t.departed = append(t.departed, row)
		t.departedFrontier++
	}
}

// beginHistoryCaptureLocked snapshots the active buffer's established history
// depth before a library mutation. The history-erased callback converts its
// current coordinates back to this pre-mutation space by adding prunedRows.
func (t *terminal) beginHistoryCaptureLocked() {
	screen, err := t.readScreen()
	if err != nil {
		t.historyCapture.active = false
		t.historyCapture.baseRows = 0
		t.historyCapture.owedRows = 0
		t.historyCapture.prunedRows = 0
		t.historyCapture.frontier = t.departedFrontier
		t.historyCapture.erased = false
		t.failDeparted(fmt.Errorf("ghostty: history-erased baseline screen: %w", err))
		return
	}
	base := t.sb[sbIndex(screen)]
	if !base.valid {
		base.rows = 0 // the alternate screen starts with empty history
	}
	t.historyCapture.active = true
	t.historyCapture.baseRows = base.rows
	t.historyCapture.owedRows = base.owed
	t.historyCapture.prunedRows = 0
	t.historyCapture.frontier = t.departedFrontier
	t.historyCapture.erased = false
}

// captureHistoryErasedLocked copies the still-live rows in an erased span.
// The original coordinate is first_row + prunedRows; rows before baseRows were
// already present at the mutation boundary. The departed frontier then skips
// any fresh prefix already copied by an earlier callback in this mutation.
// The callback runs synchronously before these pages are erased, with mu held.
// historyRow only reads that borrowed span; no terminal mutation or reentrant
// vt_write may occur until the row has been copied.
func (t *terminal) captureHistoryErasedLocked(firstRow, count int) {
	prunedBefore := t.historyCapture.prunedRows
	t.historyCapture.erased = true
	if count <= 0 {
		return
	}
	if firstRow < 0 || count > int(^uint32(0))-firstRow {
		t.failDeparted(fmt.Errorf("ghostty: invalid history-erased span %d+%d", firstRow, count))
		t.historyCapture.prunedRows += count
		return
	}
	endOriginal := firstRow + prunedBefore + count
	startOriginal := max(firstRow+prunedBefore, t.historyCapture.baseRows+t.historyCapture.owedRows)
	// Each appended row advances the stream frontier. Translate it back into
	// the original coordinates to deduplicate callback spans in this write.
	if t.departedFrontier >= t.historyCapture.frontier {
		streamRows := t.departedFrontier - t.historyCapture.frontier
		if streamRows <= uint64(^uint(0)>>1) {
			startOriginal = max(startOriginal, t.historyCapture.baseRows+t.historyCapture.owedRows+int(streamRows))
		}
	}
	from := startOriginal - prunedBefore
	to := endOriginal - prunedBefore
	if t.departedErr == nil {
		var scratch rowScratch
		for y := from; y < to; y++ {
			row, err := t.historyRow(y, &scratch)
			if err != nil {
				t.failDeparted(fmt.Errorf("ghostty: history-erased row %d of %d..%d: %w", y, firstRow, firstRow+count, err))
				break
			}
			t.departed = append(t.departed, row)
			t.departedFrontier++
		}
	}
	t.historyCapture.prunedRows += count
}

// failDeparted records the interval's first hole; the report is handed out
// with it.
func (t *terminal) failDeparted(err error) {
	if t.departedErr == nil {
		t.departedErr = err
	}
}

// rebaselineLocked takes fresh baselines after a mutation that reflows
// rather than scrolls. The active buffer is measured; the hidden one cannot
// be, so its next measurement starts a fresh baseline instead of a delta —
// which is also why the check rides the feed and nothing else.
func (t *terminal) rebaselineLocked(beforeRows int) {
	// Read through the same two injectable seams noteDepartedLocked does
	// (readScreen/readDepth): the library never fails either on request, so
	// a test that wants THIS function's own read-failure path — as opposed
	// to a resize's refusal, which is a different call entirely — has no
	// other way to reach it (nocx-2v80t.3.10; the two fields' own comment).
	screen, err := t.readScreen()
	if err != nil {
		t.invalidateBaselinesLocked()
		return
	}
	h, err := t.readDepth()
	if err != nil {
		t.invalidateBaselinesLocked()
		return
	}
	// The debt SURVIVES a re-baseline. It is a fact about rows that are on the
	// screen and have already been reported as departed; re-seeding the count
	// does not un-report them, and zeroing it here is how a row comes back
	// reported twice — the reflowed row's second leave reads as new output
	// because the next growth had no debt to pay (nocx-2v80t.3.9).
	//
	// That holds for BOTH buffers, not only the one this call measured
	// (nocx-2v80t.3.10). A resize taken while the ALTERNATE screen owns the
	// pane still reflows the PRIMARY's geometry underneath it — ghostty
	// carries a size per buffer — and the debt a primary refill owed before
	// that resize is exactly as unpaid after it: the rows it names have not
	// left the screen a second time merely because the pane the resize was
	// read on was the other one. Discarding it here, on every resize rather
	// than only the ones this buffer happens to be active for, was measured
	// reporting a refilled row twice the next time it left — a double count
	// this port exists to prevent, on the buffer this call never touches
	// only because it never has reason to invalidate what it never read.
	active := sbIndex(screen)
	t.sb[active].rows = h
	t.sb[active].valid = true
	t.sb[active].torn = false
	t.sb[active].screenRows = t.geom.Rows
	t.sb[active].hidden = false
	// The hidden buffer cannot be measured from here — this read is per
	// ACTIVE buffer, exactly as scrollbackLocked's own doc says — so its
	// depth is unmeasured rather than assumed; only that changes. Its last
	// measurement and the height it was taken at stay, from the FIRST resize
	// that hid it, so its next measurement can report what shrinks pushed
	// off its screen in between.
	if hb := &t.sb[1-active]; hb.valid {
		hb.hidden = true
		hb.screenRows = beforeRows
	}
	t.sb[1-active].valid = false
}

// invalidateBaselinesLocked marks both buffers unmeasured without discarding
// the debt either carries. A failed measurement does not destroy it
// (nocx-2v80t.3.10, the same finding as rebaselineLocked's own comment): the
// rows a debt names are exactly as real when a read fails as when it
// succeeds, and zeroing it here is the same double-count this function exists
// to prevent, just reached by a different door.
func (t *terminal) invalidateBaselinesLocked() {
	t.sb[0].valid = false
	t.sb[1].valid = false
}

// sbIndex maps a screen to its baseline slot.
func sbIndex(s emulator.Screen) int {
	if s == emulator.ScreenAlternate {
		return 1
	}
	return 0
}

// takeReplies hands the accumulated replies to the caller and starts a fresh
// buffer, so no reply is copied twice: each was copied once, out of the
// library's borrowed memory, on the way in.
func (t *terminal) takeReplies() []byte {
	if len(t.replies) == 0 {
		return nil
	}
	out := t.replies
	t.replies = nil
	return out
}

// DepartedRows hands the caller the rows that left the screen since its
// previous call and starts a fresh report, with the interval's error
// alongside: the rows that were read go out even when the interval had a
// hole, because the caller is the one that must decide what an unread
// interval is worth. The drain follows takeReplies exactly — one reader,
// one copy, emptied by being read.
func (t *terminal) DepartedRows() ([]emulator.Row, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	out := t.departed
	t.departed = nil
	err := t.departedErr
	t.departedErr = nil
	return out, err
}

// HistoryRows reads a range of the active buffer's scrollback by position:
// what exists of the range, with the retention total alongside. The bounds
// are the method's own, stated on the port; the lock spans the whole read,
// so the page's total and its rows describe one instant of the buffer even
// though the walk is per row.
func (t *terminal) HistoryRows(start, count int) (emulator.HistoryPage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return emulator.HistoryPage{}, emulator.ErrClosed
	}
	if start < 0 || count < 0 {
		return emulator.HistoryPage{}, fmt.Errorf("ghostty: history range start %d count %d: %w",
			start, count, emulator.ErrOutOfRange)
	}
	total, err := t.scrollbackLocked()
	if err != nil {
		return emulator.HistoryPage{}, err
	}
	end := total
	if count < total-start {
		end = start + count
	}
	rows := make([]emulator.Row, 0, max(end-start, 0))
	var scratch rowScratch
	for y := start; y < end; y++ {
		row, err := t.historyRow(y, &scratch)
		if err != nil {
			// The rows read so far go out with the failure, exactly as a
			// departure report does: what was read is ordered, and the
			// caller judges what the rest is worth.
			return emulator.HistoryPage{Start: start, Rows: rows, Total: total},
				fmt.Errorf("ghostty: history row %d of %d..%d: %w", y, start, end, err)
		}
		rows = append(rows, row)
	}
	return emulator.HistoryPage{Start: start, Rows: rows, Total: total}, nil
}

func (t *terminal) Screen() (emulator.Screen, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return emulator.ScreenPrimary, emulator.ErrClosed
	}
	return t.screenLocked()
}

// screenLocked is Screen's read without the lock: the departure capture runs
// where mu is already held and needs the same answer, taken the same way.
func (t *terminal) screenLocked() (emulator.Screen, error) {
	var screen C.GhosttyTerminalScreen
	if r := C.ghostty_terminal_get(t.t, C.GHOSTTY_TERMINAL_DATA_ACTIVE_SCREEN,
		unsafe.Pointer(&screen)); r != C.GHOSTTY_SUCCESS {
		return emulator.ScreenPrimary, resultError("active_screen", r)
	}
	switch screen {
	case C.GHOSTTY_TERMINAL_SCREEN_PRIMARY:
		return emulator.ScreenPrimary, nil
	case C.GHOSTTY_TERMINAL_SCREEN_ALTERNATE:
		return emulator.ScreenAlternate, nil
	default:
		// A buffer upstream did not name is not the primary one: a caller that
		// was told "primary" here would read the wrong screen and believe it.
		return emulator.ScreenPrimary, fmt.Errorf("ghostty: screen %d: %w", screen, emulator.ErrUnsupported)
	}
}

// Cursor reads the caret out of the terminal: its column, its row within the
// active area, and whether the program is showing it.
//
// Three reads and not one because the library reports three fields, and they
// are taken under this adapter's own lock — the same lock every mutating call
// holds — so the three describe one moment. A caller reading the position and
// the visibility from two separate calls could otherwise be handed a caret
// that never existed, which is the same defect the port's Cursor type exists to
// prevent between a position and a visibility.
//
// No bridge shim is needed for any of them: all three are plain scalars, which
// cgo can address directly, exactly as Screen's active buffer is read. The
// shims in bridge.c are for the calls a cgo call cannot express — a callback, a
// struct with a field to initialise, a union to flatten.
func (t *terminal) Cursor() (emulator.Cursor, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return emulator.Cursor{}, emulator.ErrClosed
	}
	return t.cursorLocked()
}

// cursorLocked is Cursor's read without the lock: the caller holds mu, which
// is what makes the three reads one moment. The fence sighting uses it to
// read the caret from inside Ingest, where mu is already held.
func (t *terminal) cursorLocked() (emulator.Cursor, error) {
	var x, y C.uint16_t
	if r := C.ghostty_terminal_get(t.t, C.GHOSTTY_TERMINAL_DATA_CURSOR_X,
		unsafe.Pointer(&x)); r != C.GHOSTTY_SUCCESS {
		return emulator.Cursor{}, resultError("cursor_x", r)
	}
	if r := C.ghostty_terminal_get(t.t, C.GHOSTTY_TERMINAL_DATA_CURSOR_Y,
		unsafe.Pointer(&y)); r != C.GHOSTTY_SUCCESS {
		return emulator.Cursor{}, resultError("cursor_y", r)
	}
	var visible C.bool
	if r := C.ghostty_terminal_get(t.t, C.GHOSTTY_TERMINAL_DATA_CURSOR_VISIBLE,
		unsafe.Pointer(&visible)); r != C.GHOSTTY_SUCCESS {
		return emulator.Cursor{}, resultError("cursor_visible", r)
	}
	return emulator.Cursor{X: int(x), Y: int(y), Visible: bool(visible)}, nil
}

// ReportedRowsOnScreen answers the active buffer's debt: the rows at the top
// of the screen a growing pane pulled back out of history, each reported
// already (sbBaseline.owed). The alternate screen has no history, so it owes
// nothing; a debt larger than the screen cannot be on it.
func (t *terminal) ReportedRowsOnScreen() (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return 0, emulator.ErrClosed
	}
	screen, err := t.screenLocked()
	if err != nil {
		return 0, err
	}
	if screen != emulator.ScreenPrimary {
		return 0, nil
	}
	return min(t.sb[sbIndex(screen)].owed, t.geom.Rows), nil
}

// TrackRow builds a TRACKED grid reference at column 0 of active row y and
// wraps it in a [rowTrack]. The library's own bookkeeping keeps it pointed at
// the same physical row as the terminal mutates (grid_ref_tracked.h); nothing
// on this side re-derives that, which is the whole reason to use it rather
// than an index or a serial this adapter would have to keep in step itself.
func (t *terminal) TrackRow(y int) (emulator.RowTrack, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	if y < 0 || y >= t.geom.Rows {
		return nil, fmt.Errorf("ghostty: row %d of %d: %w", y, t.geom.Rows, emulator.ErrOutOfRange)
	}
	var ref C.GhosttyTrackedGridRef
	if r := C.nocxTrackRowAt(t.t, pointActive, C.uint32_t(y), &ref); r != C.GHOSTTY_SUCCESS {
		return nil, resultError("grid_ref_track", r)
	}
	if t.tracked == nil {
		t.tracked = make(map[C.GhosttyTrackedGridRef]struct{})
	}
	t.tracked[ref] = struct{}{}
	return &rowTrack{term: t, ref: ref}, nil
}

// rowTrack is the [emulator.RowTrack] this port hands out: the terminal that
// made the reference, and the reference itself. Every method takes the
// terminal's own lock, exactly as every other read and mutation here does —
// the library is not reentrant, and a tracked reference is no exception.
type rowTrack struct {
	term *terminal
	ref  C.GhosttyTrackedGridRef
	// released is set the instant THIS handle's own Release runs, which is
	// what makes Alive answer false rather than ask the library about a
	// reference this same call already freed. The terminal's own release()
	// (Close's) may ALSO free ref, on a DIFFERENT rowTrack's behalf never on
	// this field — see its own comment for why checking t.t is what guards
	// that side.
	released bool
}

// Alive reports whether the row this handle names can still be named at all.
// A closed terminal, or a handle Release has already run on, answers false
// without touching ref: both mean the library has already freed it — Close's
// own sweep frees whatever a caller left outstanding — and asking the library
// about a freed handle is the one thing that is never safe to do.
func (rt *rowTrack) Alive() bool {
	rt.term.mu.Lock()
	defer rt.term.mu.Unlock()
	if rt.term.t == nil || rt.released {
		return false
	}
	return bool(C.ghostty_tracked_grid_ref_has_value(rt.ref))
}

// Row reads the tracked row as it stands now. The library resolves the
// reference to wherever its bookkeeping has since carried it — the reflow and
// scroll it follows, nothing re-derived here — in the screen space, which
// covers both the active area and the history, and the row is read there the
// way every other row of this port is (rowAt).
//
// The reference is resolved against the page list that owns it, and a read
// through a coordinate resolves against the screen that is ACTIVE: while the
// alternate screen holds the pane the two are different buffers, so the read
// is refused rather than answered from the wrong one.
func (rt *rowTrack) Row() (emulator.Row, error) {
	rt.term.mu.Lock()
	defer rt.term.mu.Unlock()
	t := rt.term
	if t.t == nil {
		return emulator.Row{}, emulator.ErrClosed
	}
	if rt.released {
		return emulator.Row{}, fmt.Errorf("ghostty: tracked row released: %w", emulator.ErrOutOfRange)
	}
	screen, err := t.screenLocked()
	if err != nil {
		return emulator.Row{}, err
	}
	if screen != emulator.ScreenPrimary {
		return emulator.Row{}, fmt.Errorf("ghostty: tracked row read while the alternate screen is active: %w", emulator.ErrUnsupported)
	}
	var pt C.GhosttyPointCoordinate
	switch r := C.ghostty_tracked_grid_ref_point(rt.ref, pointScreen, &pt); r {
	case C.GHOSTTY_SUCCESS:
	case C.GHOSTTY_NO_VALUE:
		return emulator.Row{}, fmt.Errorf("ghostty: tracked row no longer named: %w", emulator.ErrOutOfRange)
	default:
		return emulator.Row{}, resultError("tracked_grid_ref_point", r)
	}
	return t.rowAt(pointScreen, int(pt.y), rowReadPolicy{op: "row"})
}

// ActiveRow resolves the reference in the ACTIVE area, where the library
// answers no value for a row the active area does not hold — one in the
// history as much as one that ceased — so both are ErrOutOfRange here and
// Alive is how a caller tells them apart.
func (rt *rowTrack) ActiveRow() (int, error) {
	rt.term.mu.Lock()
	defer rt.term.mu.Unlock()
	t := rt.term
	if t.t == nil {
		return 0, emulator.ErrClosed
	}
	if rt.released {
		return 0, fmt.Errorf("ghostty: tracked row released: %w", emulator.ErrOutOfRange)
	}
	screen, err := t.screenLocked()
	if err != nil {
		return 0, err
	}
	if screen != emulator.ScreenPrimary {
		return 0, fmt.Errorf("ghostty: tracked row located while the alternate screen is active: %w", emulator.ErrUnsupported)
	}
	var pt C.GhosttyPointCoordinate
	switch r := C.ghostty_tracked_grid_ref_point(rt.ref, pointActive, &pt); r {
	case C.GHOSTTY_SUCCESS:
		return int(pt.y), nil
	case C.GHOSTTY_NO_VALUE:
		return 0, fmt.Errorf("ghostty: tracked row is not on the active area: %w", emulator.ErrOutOfRange)
	default:
		return 0, resultError("tracked_grid_ref_point", r)
	}
}

// Release frees the handle and forgets it, so the terminal's own close does
// not try to free it a second time. Idempotent — a second call finds
// released already true and does nothing — and safe after the terminal has
// already closed and swept it, for the same reason Alive is.
func (rt *rowTrack) Release() {
	rt.term.mu.Lock()
	defer rt.term.mu.Unlock()
	if rt.term.t == nil || rt.released {
		return
	}
	rt.released = true
	delete(rt.term.tracked, rt.ref)
	C.ghostty_tracked_grid_ref_free(rt.ref)
}

func (t *terminal) Row(y int) (emulator.Row, error) {
	return t.RowInto(y, nil)
}

// RowInto overwrites caller-owned cells when they fit. Only the returned
// row owns them after a successful read; no scratch escapes the terminal.
func (t *terminal) RowInto(y int, dst []emulator.Cell) (emulator.Row, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return emulator.Row{}, emulator.ErrClosed
	}
	if y < 0 || y >= t.geom.Rows {
		return emulator.Row{}, fmt.Errorf("ghostty: row %d of %d: %w", y, t.geom.Rows, emulator.ErrOutOfRange)
	}
	return t.rowAt(pointActive, y, rowReadPolicy{op: "row", dst: dst})
}

func (t *terminal) Cell(x, y int) (emulator.Cell, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return emulator.Cell{}, emulator.ErrClosed
	}
	if x < 0 || x >= t.geom.Cols || y < 0 || y >= t.geom.Rows {
		return emulator.Cell{}, fmt.Errorf("ghostty: cell %d,%d of %dx%d: %w",
			x, y, t.geom.Cols, t.geom.Rows, emulator.ErrOutOfRange)
	}
	return t.readCell(pointActive, x, y)
}

// rowFlags reads a line's soft-wrap state. The row is read through a
// reference at column 0 because the wrap flags live on the line and not on a
// cell, and any cell of the line yields the same line. Tag names the
// coordinate space — the active area for the port's Row, the scrollback
// history for a departed row — and the flags are the line's own either way:
// carried by the terminal across the wrap, never re-measured from widths.
func (t *terminal) rowFlags(tag C.GhosttyPointTag, y int) (wrapped, continuation bool, err error) {
	var ref C.GhosttyGridRef
	if r := C.nocxGridRefAt(t.t, tag, 0, C.uint32_t(y), &ref); r != C.GHOSTTY_SUCCESS {
		return false, false, resultError("grid_ref", r)
	}
	var row C.GhosttyRow
	if r := C.ghostty_grid_ref_row(&ref, &row); r != C.GHOSTTY_SUCCESS {
		return false, false, resultError("grid_ref_row", r)
	}
	var wrap C.bool
	if r := C.ghostty_row_get(row, C.GHOSTTY_ROW_DATA_WRAP, unsafe.Pointer(&wrap)); r != C.GHOSTTY_SUCCESS {
		return false, false, resultError("row_wrap", r)
	}
	var cont C.bool
	if r := C.ghostty_row_get(row, C.GHOSTTY_ROW_DATA_WRAP_CONTINUATION, unsafe.Pointer(&cont)); r != C.GHOSTTY_SUCCESS {
		return false, false, resultError("row_wrap_continuation", r)
	}
	return bool(wrap), bool(cont), nil
}

// readCell reads one position. It assumes the caller holds mu: the reference it
// takes is only valid until the next mutating call, so it is used here and
// never returned.
//
// Each position costs its own grid reference, cell fields, style and (for text)
// grapheme read. Keep this scalar path independent of bulk row extraction.
// Tag names the coordinate space.
func (t *terminal) readCell(tag C.GhosttyPointTag, x, y int) (emulator.Cell, error) {
	var ref C.GhosttyGridRef
	if r := C.nocxGridRefAt(t.t, tag, C.uint32_t(x), C.uint32_t(y), &ref); r != C.GHOSTTY_SUCCESS {
		return emulator.Cell{}, resultError("grid_ref", r)
	}
	var cell C.GhosttyCell
	if r := C.ghostty_grid_ref_cell(&ref, &cell); r != C.GHOSTTY_SUCCESS {
		return emulator.Cell{}, resultError("grid_ref_cell", r)
	}
	var hasText C.bool
	if r := C.ghostty_cell_get(cell, C.GHOSTTY_CELL_DATA_HAS_TEXT, unsafe.Pointer(&hasText)); r != C.GHOSTTY_SUCCESS {
		return emulator.Cell{}, resultError("cell_has_text", r)
	}
	var wide C.GhosttyCellWide
	if r := C.ghostty_cell_get(cell, C.GHOSTTY_CELL_DATA_WIDE, unsafe.Pointer(&wide)); r != C.GHOSTTY_SUCCESS {
		return emulator.Cell{}, resultError("cell_wide", r)
	}
	var facts C.nocxStyleFacts
	if r := C.nocxStyleAt(&ref, &facts); r != C.GHOSTTY_SUCCESS {
		return emulator.Cell{}, resultError("grid_ref_style", r)
	}
	style, err := styleOf(facts)
	if err != nil {
		return emulator.Cell{}, err
	}
	out := emulator.Cell{
		Width:   cellWidth(wide),
		HasText: bool(hasText),
		Style:   style,
	}
	if out.HasText {
		grapheme, err := t.readGrapheme(&ref)
		if err != nil {
			return emulator.Cell{}, err
		}
		out.Grapheme = grapheme
	}
	return out, nil
}

// readGrapheme reads the whole cluster at a reference: the base codepoint and
// every combining codepoint the terminal assembled into the same cell. This is
// the property ADR-0065 chose libghostty-vt for, and it is only visible from
// here because the cluster is read whole rather than one rune at a time.
func (t *terminal) readGrapheme(ref *C.GhosttyGridRef) (string, error) {
	buf := make([]C.uint32_t, maxGraphemeCodepoints)
	n := C.size_t(len(buf))
	r := C.ghostty_grid_ref_graphemes(ref, &buf[0], C.size_t(len(buf)), &n)
	if r == C.GHOSTTY_OUT_OF_SPACE {
		// The library reports the required size rather than truncating, so a
		// cluster longer than the stack buffer costs one allocation and no
		// loss.
		//
		// A required size of zero is a contradiction — out of space with
		// nothing to write — and it is reported as one rather than answered
		// with an empty cluster, which would be a cell whose text silently
		// disappeared.
		if n == 0 {
			return "", fmt.Errorf("ghostty: graphemes: %w: out of space with nothing required", emulator.ErrFailure)
		}
		buf = make([]C.uint32_t, n)
		r = C.ghostty_grid_ref_graphemes(ref, &buf[0], C.size_t(len(buf)), &n)
	}
	if r != C.GHOSTTY_SUCCESS {
		return "", resultError("grid_ref_graphemes", r)
	}
	var sb strings.Builder
	for _, cp := range buf[:int(n)] {
		sb.WriteRune(rune(cp))
	}
	return sb.String(), nil
}

// A history batch owns its scratch, including any growth for long clusters.
// Active and tracked reads share only the terminal's initial allocation.
type rowScratch struct {
	cells     []C.nocxRowCellFacts
	graphemes []byte
}

func (t *terminal) historyRow(y int, scratch *rowScratch) (emulator.Row, error) {
	return t.rowAt(pointHistory, y, rowReadPolicy{
		op:              "history_row",
		batch:           scratch,
		maxClusterBytes: 1<<16 - 1,
		maxRowBytes:     t.geom.Cols * maxGraphemeCodepoints * 64,
	})
}

// rowReadPolicy belongs to the consumer, independently of coordinate space.
// Zero limits request complete clusters and rows. A bounded consumer retries
// only when the required size fits its row budget.
type rowReadPolicy struct {
	dst             []emulator.Cell
	batch           *rowScratch
	op              string
	maxClusterBytes int
	maxRowBytes     int
}

// rowAt reads a complete owned row from ACTIVE, SCREEN, or HISTORY while the
// caller holds mu. Bounds belong to the caller. The bridge resolves column
// zero once per attempt, then traverses that same row for cells and wrap flags.
// The caller supplies extraction limits independently of the coordinate tag.
func (t *terminal) rowAt(tag C.GhosttyPointTag, y int, policy rowReadPolicy) (emulator.Row, error) {
	cols := t.geom.Cols
	var wrap, cont, clusterLimited C.bool
	var used C.size_t
	initialBytes := cols * maxGraphemeCodepoints * 4
	if policy.maxRowBytes > 0 {
		initialBytes = min(initialBytes, policy.maxRowBytes)
	}
	scratch := policy.batch
	if scratch == nil {
		scratch = &t.activeScratch
	}
	if len(scratch.cells) != cols {
		scratch.cells = make([]C.nocxRowCellFacts, cols)
	}
	if len(scratch.graphemes) < initialBytes {
		scratch.graphemes = make([]byte, initialBytes)
	}
	cells, graphemes := scratch.cells, scratch.graphemes
	if policy.maxRowBytes > 0 {
		graphemes = graphemes[:min(len(graphemes), policy.maxRowBytes)]
	}
	for {
		r := C.nocxReadRow(t.t, tag, C.uint32_t(y), C.uint16_t(cols), &cells[0],
			(*C.uint8_t)(unsafe.Pointer(&graphemes[0])), C.size_t(len(graphemes)), C.size_t(policy.maxClusterBytes),
			&used, &clusterLimited, &wrap, &cont)
		if r == C.GHOSTTY_OUT_OF_SPACE {
			if clusterLimited {
				return emulator.Row{}, fmt.Errorf("ghostty: %s row %d cluster budget %d: %w",
					policy.op, y, policy.maxClusterBytes, emulator.ErrExhausted)
			}
			if used <= C.size_t(len(graphemes)) {
				return emulator.Row{}, fmt.Errorf("ghostty: %s row %d utf8 required %d: %w",
					policy.op, y, used, emulator.ErrFailure)
			}
			if policy.maxRowBytes > 0 && used > C.size_t(policy.maxRowBytes) {
				return emulator.Row{}, fmt.Errorf("ghostty: %s row %d utf8 budget %d: %w",
					policy.op, y, policy.maxRowBytes, emulator.ErrExhausted)
			}
			if used > C.size_t(int(^uint(0)>>1)) {
				return emulator.Row{}, fmt.Errorf("ghostty: %s row %d utf8 required %d: %w",
					policy.op, y, used, emulator.ErrExhausted)
			}
			graphemes = make([]byte, int(used))
			if policy.batch != nil {
				scratch.graphemes = graphemes
			}
			continue
		}
		if r != C.GHOSTTY_SUCCESS {
			return emulator.Row{}, resultError(policy.op, r)
		}
		break
	}
	// One Go-owned immutable string backs every cluster in this result. It
	// cannot alias the scratch bytes or any storage a later terminal call edits.
	text := string(graphemes[:int(used)])
	out := policy.dst
	if len(out) != cols {
		out = make([]emulator.Cell, cols)
	}
	for x := range cols {
		f := &cells[x]
		cell := emulator.Cell{
			Width:   cellWidth(f.wide),
			HasText: bool(f.has_text),
		}
		// A cell the terminal carries unstyled reads as the default style —
		// the value a full style read produces for it — so the style is
		// materialised only for the cells that have one.
		if f.styled {
			style, err := styleOf(f.style)
			if err != nil {
				return emulator.Row{}, err
			}
			cell.Style = style
		}
		if cell.HasText {
			off, n := int(f.grapheme_off), int(f.grapheme_len)
			cell.Grapheme = text[off : off+n]
		}
		out[x] = cell
	}
	return emulator.Row{Cells: out, Wrap: bool(wrap), Continuation: bool(cont)}, nil
}

func (t *terminal) EncodeKey(ev emulator.KeyEvent) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	key, ok := cKey(ev.Key)
	if !ok {
		return nil, fmt.Errorf("ghostty: key %d: %w", ev.Key, emulator.ErrUnsupported)
	}
	mods := cMods(ev.Mods)
	action, ok := cAction(ev.Action)
	if !ok {
		return nil, fmt.Errorf("ghostty: key action %d: %w", ev.Action, emulator.ErrUnsupported)
	}
	// The encoder is re-derived from the terminal before every event rather
	// than configured once at construction: application cursor keys, the
	// keypad, modifyOtherKeys and the Kitty flags belong to the PROGRAM, and it
	// changes them whenever it likes (ADR-0065 reason 3 — the gate this bead
	// exists to discharge).
	C.ghostty_key_encoder_setopt_from_terminal(t.enc, t.t)

	var text *C.char
	if len(ev.Text) > 0 {
		text = (*C.char)(unsafe.Pointer(unsafe.StringData(ev.Text)))
	}
	unshifted := C.uint32_t(unshiftedCodepoint(ev.Text))
	var buf [maxEncodedKey]C.char
	var n C.size_t
	r := C.nocxKeyEncode(t.enc, key, mods, action, text, C.size_t(len(ev.Text)),
		unshifted, &buf[0], C.size_t(len(buf)), &n)
	if r == C.GHOSTTY_OUT_OF_SPACE {
		// As in readGrapheme: out of space with nothing required is a
		// contradiction, and it is reported rather than answered with no bytes.
		if n == 0 {
			return nil, fmt.Errorf("ghostty: key_encode: %w: out of space with nothing required", emulator.ErrFailure)
		}
		grown := make([]C.char, n)
		r = C.nocxKeyEncode(t.enc, key, mods, action, text, C.size_t(len(ev.Text)),
			unshifted, &grown[0], C.size_t(len(grown)), &n)
		if r != C.GHOSTTY_SUCCESS {
			return nil, resultError("key_encode", r)
		}
		return goBytes(grown[:int(n)]), nil
	}
	if r != C.GHOSTTY_SUCCESS {
		return nil, resultError("key_encode", r)
	}
	return goBytes(buf[:int(n)]), nil
}

// unshiftedCodepoint is the codepoint the Kitty keyboard protocol names a key
// by: the key's own character without Shift. The text a key event carries is
// the layout's unmodified character, upper-cased for a shifted letter
// (sessionruntime.keyEvent), so its lower case is the key's; a key with no
// single-character text (an arrow, Enter) has none and answers 0, which leaves
// the encoder to its functional-key table.
func unshiftedCodepoint(text string) rune {
	r, size := utf8.DecodeRuneInString(text)
	if r == utf8.RuneError || size != len(text) {
		return 0
	}
	return unicode.ToLower(r)
}

// goBytes copies an encoded sequence out of the C buffer it was written into.
// It is a copy rather than a reinterpretation because []C.char is not []byte
// and because the buffer it may come from is a stack local.
func goBytes(in []C.char) []byte {
	out := make([]byte, len(in))
	for i, c := range in {
		out[i] = byte(c)
	}
	return out
}

// Paste hands the terminal a paste of text and returns the bytes the program is
// to be sent, framed per the terminal's own state.
//
// # Why the library encodes the paste and not this adapter
//
// The framing IS mode 2004, and mode 2004 is the program's: a shell that turned
// bracketed paste on must receive the text wrapped in the bracketed-paste
// sequences, and one that did not must receive it bare, and nothing in the
// caller's request says which. ghostty_paste_encode applies that rule from the
// mode this adapter reads out of the terminal, strips the bytes that cannot
// travel through a paste (NUL, ESC and DEL are replaced with spaces), and on
// the unbracketed path turns newlines into carriage returns — every one of
// which is the terminal's own rule rather than a caller's.
//
// The paste-event path (Kitty's OSC 5522, in which a paste becomes an event the
// program then reads through the clipboard) is NOT taken, because upstream
// enables it only when a clipboard_read callback is installed and this adapter
// installs none: nocx's clipboard is the runtime's to mediate (design §6.2),
// and an adapter that answered reads with an empty clipboard would be making
// that decision here.
//
// # Why the bytes come back instead of being written
//
// The caller owns the single ordered write path to the PTY (see the port's
// Paste). Upstream streams a paste through the write_pty callback in chunks,
// which is the right shape for an embedder that writes as it goes and the wrong
// one here: the chunks would land in the reply buffer and be indistinguishable
// from a cursor report the program is waiting for.
func (t *terminal) Paste(text []byte) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	bracketed, err := t.mode(modeBracketedPaste)
	if err != nil {
		return nil, err
	}
	return t.paste(text, bracketed)
}

// PasteBare encodes a paste with the bracketing OFF, whatever the program set
// (nocx-evj4b.1.2). The bytes are the library's bare-path bytes — the same
// stripping, the same newline-to-carriage-return — and nothing here reads a
// mode: the caller has said the framing is not the program's to decide.
func (t *terminal) PasteBare(text []byte) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	return t.paste(text, false)
}

// paste is the one encoder both entry points share, so "bare" cannot drift
// from the unbracketed path Paste already had.
func (t *terminal) paste(text []byte, bracketed bool) ([]byte, error) {
	if len(text) == 0 {
		// AN EMPTY PASTE IS NOTHING TO SAY — UNLESS THE PROGRAM ASKED TO BE
		// TOLD (nocx-1ebrs.14). Bracketed paste exists so a program can tell a
		// paste from typing; inside it an empty body is a complete statement,
		// and it is the only way a client can report a paste it could not turn
		// into text (an image on the clipboard, which the program fetches for
		// itself). Outside the mode there is no encoding for "nothing": the
		// bytes would be no bytes, so nothing is sent and the caller is not
		// told it failed — an empty clipboard is a real thing.
		if !bracketed {
			return nil, nil
		}
		return []byte("\x1b[200~\x1b[201~"), nil
	}
	// ghostty_paste_encode REWRITES ITS INPUT: the byte stripping happens in
	// the buffer it is given. The buffer it is given is therefore a copy, so a
	// caller's slice cannot change under it — and the copy is taken per attempt
	// because a second pass would be encoding bytes the first pass already
	// rewrote.
	encode := func(out *C.char, outLen C.size_t) (C.GhosttyResult, C.size_t) {
		scratch := make([]byte, len(text))
		copy(scratch, text)
		var n C.size_t
		r := C.ghostty_paste_encode((*C.char)(unsafe.Pointer(&scratch[0])), C.size_t(len(scratch)),
			C.bool(bracketed), out, outLen, &n)
		return r, n
	}
	var buf [maxEncodedPaste]C.char
	r, n := encode(&buf[0], C.size_t(len(buf)))
	if r == C.GHOSTTY_OUT_OF_SPACE {
		// As in readGrapheme: out of space with nothing required is a
		// contradiction, and it is reported rather than answered with no bytes.
		if n == 0 {
			return nil, fmt.Errorf("ghostty: paste_encode: %w: out of space with nothing required", emulator.ErrFailure)
		}
		grown := make([]C.char, n)
		r, n = encode(&grown[0], C.size_t(len(grown)))
		if r != C.GHOSTTY_SUCCESS {
			return nil, resultError("paste_encode", r)
		}
		return goBytes(grown[:int(n)]), nil
	}
	if r != C.GHOSTTY_SUCCESS {
		return nil, resultError("paste_encode", r)
	}
	return goBytes(buf[:int(n)]), nil
}

// Mouse hands the terminal one mouse event and returns the bytes the program is
// to be sent, in the tracking mode and output format the program set.
//
// # The mode is re-derived, and the coordinates are the port's
//
// ghostty_mouse_encoder_setopt_from_terminal reads the tracking mode (X10,
// normal, button, any-event) and the output format (X10, UTF-8, SGR, URXVT,
// SGR-pixels) out of the terminal, because the same click is a different
// sequence under each and the program chose. It is done before EVERY event
// rather than once at construction: a program that turns tracking on, changes
// format or turns it off again between two clicks would otherwise be sent the
// previous program's encoding.
//
// The size context is what makes the port's cell coordinates mean anything to
// the library, which thinks in surface pixels: one pixel per column and one per
// row makes a position of (x, y) mean cell (x, y), and the screen is exactly
// the grid because a position outside the grid is outside the terminal.
//
// Two encoder options are set from the event rather than read from the
// terminal, and both are about this port's shape rather than about the library.
// Motion deduplication is turned OFF so that the same event twice is the same
// bytes twice: a library that answered the second one with nothing would make
// this method's answer depend on the call before it. And "any button pressed"
// is set from the event's own button, because that is all the caller has told
// this port about the mouse: a motion that names a button is a motion with that
// button held — which is the whole of what DECSET 1002 exists to report — and
// without the flag the encoder declines to encode it at all.
func (t *terminal) Mouse(ev emulator.MouseEvent) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	action, ok := cMouseAction(ev.Action)
	if !ok {
		return nil, fmt.Errorf("ghostty: mouse action %d: %w", ev.Action, emulator.ErrUnsupported)
	}
	button, ok := cMouseButton(ev.Button)
	if !ok {
		return nil, fmt.Errorf("ghostty: mouse button %d: %w", ev.Button, emulator.ErrUnsupported)
	}
	hasButton := ev.Button != emulator.MouseNone
	size := C.GhosttyMouseEncoderSize{
		size:          C.size_t(unsafe.Sizeof(C.GhosttyMouseEncoderSize{})),
		screen_width:  C.uint32_t(t.geom.Cols),
		screen_height: C.uint32_t(t.geom.Rows),
		cell_width:    1,
		cell_height:   1,
	}
	C.ghostty_mouse_encoder_setopt(t.menc, C.GHOSTTY_MOUSE_ENCODER_OPT_SIZE,
		unsafe.Pointer(&size))
	off := C.bool(false)
	C.ghostty_mouse_encoder_setopt(t.menc, C.GHOSTTY_MOUSE_ENCODER_OPT_TRACK_LAST_CELL,
		unsafe.Pointer(&off))
	held := C.bool(hasButton)
	C.ghostty_mouse_encoder_setopt(t.menc, C.GHOSTTY_MOUSE_ENCODER_OPT_ANY_BUTTON_PRESSED,
		unsafe.Pointer(&held))
	C.ghostty_mouse_encoder_setopt_from_terminal(t.menc, t.t)

	encode := func(out *C.char, outLen C.size_t) (C.GhosttyResult, C.size_t) {
		var n C.size_t
		r := C.nocxMouseEncode(t.menc, action, button, C.bool(hasButton), cMods(ev.Mods),
			C.float(ev.X), C.float(ev.Y), out, outLen, &n)
		return r, n
	}
	var buf [maxEncodedMouse]C.char
	r, n := encode(&buf[0], C.size_t(len(buf)))
	if r == C.GHOSTTY_OUT_OF_SPACE {
		// As in readGrapheme: out of space with nothing required is a
		// contradiction, and it is reported rather than answered with no bytes.
		if n == 0 {
			return nil, fmt.Errorf("ghostty: mouse_encode: %w: out of space with nothing required", emulator.ErrFailure)
		}
		grown := make([]C.char, n)
		r, n = encode(&grown[0], C.size_t(len(grown)))
		if r != C.GHOSTTY_SUCCESS {
			return nil, resultError("mouse_encode", r)
		}
		return goBytes(grown[:int(n)]), nil
	}
	if r != C.GHOSTTY_SUCCESS {
		return nil, resultError("mouse_encode", r)
	}
	if n == 0 {
		// No bytes is the program not being interested: either no tracking mode
		// is enabled at all, or the event is one the mode it chose does not
		// report (a motion under normal tracking, a button the encoder has no
		// identity for). All of them are [ErrUnsupported] rather than an empty
		// success, because the port's answer to "what does this event put in
		// the program's input stream" is "nothing does", and a caller that
		// could not tell that from "the bytes are empty" would write nothing
		// and believe it had written something.
		return nil, fmt.Errorf("ghostty: mouse action %d button %d: %w",
			ev.Action, ev.Button, emulator.ErrUnsupported)
	}
	return goBytes(buf[:int(n)]), nil
}

// Focus hands the terminal one focus report and returns the bytes the program
// is to be sent when it asked for focus reporting.
//
// The mode IS the method: DEC private mode 1004 is the program saying it wants
// to be told, and a terminal that sent the report anyway would be writing into
// a program's input stream because a window moved. The report itself is the
// library's encoding (CSI I and CSI O), for the same reason every other
// sequence here is: the bytes are the protocol's, not this adapter's.
func (t *terminal) Focus(gained bool) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return nil, emulator.ErrClosed
	}
	on, err := t.mode(modeFocusEvent)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, fmt.Errorf("ghostty: mode %d: %w", modeFocusEvent, emulator.ErrUnsupported)
	}
	var event C.GhosttyFocusEvent = C.GHOSTTY_FOCUS_LOST
	if gained {
		event = C.GHOSTTY_FOCUS_GAINED
	}
	var buf [maxEncodedFocus]C.char
	var n C.size_t
	r := C.ghostty_focus_encode(event, &buf[0], C.size_t(len(buf)), &n)
	if r == C.GHOSTTY_OUT_OF_SPACE {
		grown := make([]C.char, n)
		r = C.ghostty_focus_encode(event, &grown[0], C.size_t(len(grown)), &n)
		if r != C.GHOSTTY_SUCCESS {
			return nil, resultError("focus_encode", r)
		}
		return goBytes(grown[:int(n)]), nil
	}
	if r != C.GHOSTTY_SUCCESS {
		return nil, resultError("focus_encode", r)
	}
	return goBytes(buf[:int(n)]), nil
}

// mode reads one of the program's own DEC private modes. The read is a query of
// the terminal rather than a field this adapter keeps: a mode the program set
// is the library's state, and a copy of it here would be a second answer to the
// same question.
//
// Mode 2026 is one of those queries and the library does track it: ghostty ends
// a hold itself on a reset or a resize, so a caller that asked the terminal
// rather than keeping the bit learns that without being told (nocx-1ebrs.33).
func (t *terminal) Modes() (emulator.Modes, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return emulator.Modes{}, emulator.ErrClosed
	}
	bracketed, err := t.mode(modeBracketedPaste)
	if err != nil {
		return emulator.Modes{}, err
	}
	tracking := false
	for _, mode := range []int{1000, 1002, 1003} {
		active, modeErr := t.mode(mode)
		if modeErr != nil {
			return emulator.Modes{}, modeErr
		}
		tracking = tracking || active
	}
	held, err := t.mode(modeSynchronizedOutput)
	if err != nil {
		return emulator.Modes{}, err
	}
	pointer, err := t.pointerShape()
	if err != nil {
		return emulator.Modes{}, err
	}
	return emulator.Modes{
		BracketedPaste:     bracketed,
		MouseTracking:      tracking,
		PointerShape:       pointer,
		SynchronizedOutput: held,
	}, nil
}

// pointerShape is the shape a program asked the pointer to take with OSC 22
// (nocx-1ebrs.24). Like the modes above it is a query of the library's own
// state rather than a copy kept beside it, and like them it is spelled for the
// reader that consumes it — the wire's W3C cursor names, not the enum.
func (t *terminal) pointerShape() (string, error) {
	var shape C.GhosttyMouseShape
	if r := C.nocxMouseShape(t.t, &shape); r != C.GHOSTTY_SUCCESS {
		return "", resultError("terminal_mouse_shape", r)
	}
	return mouseShapeName(shape), nil
}

func (t *terminal) mode(value int) (bool, error) {
	var on C.bool
	if r := C.nocxModeValue(t.t, C.uint16_t(value), &on); r != C.GHOSTTY_SUCCESS {
		return false, resultError("terminal_mode", r)
	}
	return bool(on), nil
}

func (t *terminal) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.t == nil {
		return
	}
	t.release()
}

// release frees everything the terminal owns and leaves it closed: every field
// that names an upstream handle is cleared, so t.t is nil afterwards exactly as
// it is after Close and before New returned — the two paths out of this value
// are one path.
//
// It is safe to call with nothing allocated, which is what makes it usable from
// a construction that failed half way through. The caller holds mu, or is
// construction holding the only reference.
func (t *terminal) release() {
	// The registry entry goes first: a callback in flight would look the
	// terminal up and find nothing rather than a handle being freed. None can
	// be, because every call that can produce one holds mu — but the order
	// costs nothing and does not depend on that reasoning staying true.
	unregister(t.id)
	if t.enc != nil {
		C.ghostty_key_encoder_free(t.enc)
		t.enc = nil
	}
	if t.menc != nil {
		C.ghostty_mouse_encoder_free(t.menc)
		t.menc = nil
	}
	// Every tracked reference a caller left outstanding is freed here rather
	// than left to leak: a caller that forgot to release one, or one still
	// held for a window in force when the session ends, must not outlive the
	// terminal it names. t.t is set nil below BEFORE this map is cleared in
	// the caller's eyes — (*rowTrack).Alive and .Release both check t.t first
	// and touch ref only when it is still set, so a release arriving after
	// this point finds nothing to double free.
	for ref := range t.tracked {
		C.ghostty_tracked_grid_ref_free(ref)
	}
	t.tracked = nil
	t.damage.release()
	C.ghostty_terminal_free(t.t)
	t.t = nil
	t.replies = nil
	t.effects = nil
	t.activeScratch = rowScratch{}
}
